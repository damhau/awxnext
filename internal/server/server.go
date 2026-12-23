// Package server assembles the application: database, migrations, resources and routes.
package server

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"runtime"
	"sync"

	"github.com/damhau/awxnext/internal/agent"
	"github.com/damhau/awxnext/internal/api"
	"github.com/damhau/awxnext/internal/auth"
	"github.com/damhau/awxnext/internal/config"
	"github.com/damhau/awxnext/internal/crypto"
	"github.com/damhau/awxnext/internal/db"
	"github.com/damhau/awxnext/internal/gitops"
	"github.com/damhau/awxnext/internal/jobs"
	"github.com/damhau/awxnext/internal/kms"
	"github.com/damhau/awxnext/internal/logship"
	"github.com/damhau/awxnext/internal/mcpserver"
	"github.com/damhau/awxnext/internal/metrics"
	"github.com/damhau/awxnext/internal/resources"
	"github.com/damhau/awxnext/internal/runners/ansible"
	"github.com/damhau/awxnext/internal/runners/gitsync"
	"github.com/damhau/awxnext/internal/runners/system"
	"github.com/damhau/awxnext/internal/settings"
	"github.com/damhau/awxnext/internal/tracing"
	"github.com/damhau/awxnext/internal/ws"
	"github.com/jackc/pgx/v5/pgxpool"
)

const devSecretKey = "awxnext-insecure-development-key"

// Setup connects to the database, applies migrations and bootstraps the app.
func Setup(ctx context.Context, cfg *config.Config) (*api.App, error) {
	if cfg.SecretKey == "" && (os.Getenv("AWXNEXT_KMS") == "" || os.Getenv("AWXNEXT_KMS") == "local") {
		if !cfg.DevMode {
			return nil, errors.New("AWXNEXT_SECRET_KEY (or AWXNEXT_KMS) is required (set AWXNEXT_DEV=1 for an insecure development key)")
		}
		slog.Warn("using insecure development secret key")
		cfg.SecretKey = devSecretKey
	}
	if cfg.DevMode {
		if err := db.EnsureDatabase(ctx, cfg.DatabaseURL); err != nil {
			return nil, fmt.Errorf("ensure database: %w", err)
		}
	}
	pool, err := db.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		return nil, err
	}
	if err := db.Migrate(ctx, pool); err != nil {
		return nil, err
	}
	kek, err := kms.FromEnv("AWXNEXT_", cfg.SecretKey)
	if err != nil {
		return nil, err
	}
	box, err := crypto.Open(ctx, pool, kek)
	if err != nil {
		return nil, fmt.Errorf("keyring: %w", err)
	}
	app := &api.App{DB: pool, Cfg: cfg, Crypto: box, Settings: settings.NewStore(pool, box)}
	if err := resources.Bootstrap(ctx, app); err != nil {
		return nil, fmt.Errorf("bootstrap: %w", err)
	}
	return app, nil
}

var processMetrics sync.Once

// registerProcessMetrics exposes Go runtime and database pool gauges.
func registerProcessMetrics(app *api.App) {
	processMetrics.Do(func() {
		reg := metrics.Default
		reg.NewGaugeFunc("awxnext_goroutines", "Number of goroutines.", func() float64 { return float64(runtime.NumGoroutine()) })
		reg.NewGaugeFunc("awxnext_heap_alloc_bytes", "Bytes of allocated heap objects.", func() float64 {
			var ms runtime.MemStats
			runtime.ReadMemStats(&ms)
			return float64(ms.HeapAlloc)
		})
		reg.NewGaugeFunc("awxnext_db_pool_acquired_connections", "Database connections in use.", func() float64 { return float64(app.DB.Stat().AcquiredConns()) })
		reg.NewGaugeFunc("awxnext_db_pool_idle_connections", "Idle database connections.", func() float64 { return float64(app.DB.Stat().IdleConns()) })
		reg.NewGaugeFunc("awxnext_db_pool_max_connections", "Maximum database connections.", func() float64 { return float64(app.DB.Stat().MaxConns()) })
		reg.NewGaugeFunc("awxnext_db_pool_wait_seconds_total", "Time spent waiting for a database connection.", func() float64 {
			return app.DB.Stat().AcquireDuration().Seconds()
		})
	})
}

// logHandler is the handler ConfigureLogging installed.
var logHandler slog.Handler

// ConfigureLogging installs the default slog handler (text or JSON).
func ConfigureLogging(cfg *config.Config) {
	var level slog.Level
	if err := level.UnmarshalText([]byte(cfg.LogLevel)); err != nil {
		level = slog.LevelInfo
	}
	opts := &slog.HandlerOptions{Level: level}
	var h slog.Handler = slog.NewTextHandler(os.Stderr, opts)
	if cfg.LogFormat == "json" {
		h = slog.NewJSONHandler(os.Stderr, opts)
	}
	logHandler = tracing.LogHandler(h)
	slog.SetDefault(slog.New(logHandler))
}

// Handler installs routes and returns the HTTP handler.
func Handler(app *api.App) http.Handler {
	registerProcessMetrics(app)
	app.HandlePublic("GET", "/metrics", func(c *api.Ctx, w http.ResponseWriter, r *http.Request) {
		if tok := app.Cfg.MetricsToken; tok != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+tok)) != 1 {
			api.WriteError(w, api.ErrUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		metrics.Default.Write(w)
	})
	auth.Install(app)
	resources.Install(app)
	agent.Install(app)
	ws.Install(app, func() *jobs.Hub {
		if resources.Jobs == nil {
			return nil
		}
		return resources.Jobs.Hub
	})
	r := app.Router()
	mcpserver.Mount(app, r)
	r.NotFound(uiHandler(app.Cfg.UIDir).ServeHTTP)
	return r
}

// StartJobs registers this node as an instance, then starts dispatching
// and running jobs on it, and shipping its logs to the external log
// aggregator. Setup does not register it: the commands that call Setup
// alone (migrate, backup, restore) would leave instances that jobs are
// sent to until they are found lost.
func StartJobs(ctx context.Context, app *api.App) (*jobs.Manager, error) {
	if err := resources.Rejoin(ctx, app, app.Cfg.NodeName); err != nil {
		return nil, fmt.Errorf("register this node: %w", err)
	}
	// Not slog's own default handler: it writes through the log package,
	// which a new default sends back to slog.
	base := logHandler
	if base == nil {
		base = slog.NewTextHandler(os.Stderr, nil)
	}
	logship.Default = logship.New(func(ctx context.Context, k string) any { return app.Settings.Get(ctx, k) }, app.Crypto.Decrypt, app.Cfg.NodeName, base)
	slog.SetDefault(slog.New(logship.Default.Handler(base)))
	go logship.Default.Run(ctx)
	gitsync.Register()
	ansible.Register()
	system.Register()
	resources.RegisterJobTypes()
	m := jobs.New(app)
	m.TickHooks = append(m.TickHooks, resources.ScheduleTick, resources.WorkflowTick, resources.InstanceTick, resources.ConnectorTick, resources.ChoiceSourceTick, resources.CatalogTick, resources.NotificationTick)
	m.MaintainHooks = append(m.MaintainHooks, resources.MaintainEventStreams, resources.MaintainHub)
	m.Rejoin = func(ctx context.Context, node string) error { return resources.Rejoin(ctx, app, node) }
	m.StartedHooks = append(m.StartedHooks, resources.JobStartedNotifications, resources.WebhookStatusStarted, resources.CatalogJobStarted)
	m.FinishedHooks = append(m.FinishedHooks, resources.JobFinishedNotifications, resources.WebhookStatusFinished, resources.WorkflowJobFinished, gitops.ProjectUpdated, resources.CatalogJobFinished, resources.ChoiceSourceJobFinished)
	m.Refusal = resources.LaunchRefusal
	resources.Jobs = m
	m.Start(ctx)
	resources.Rules = resources.NewRuleEngine(app, app.Cfg.NodeName)
	go resources.Rules.Run(ctx)
	resources.Connectors = resources.NewConnectorSupervisor(app, app.Cfg.NodeName)
	go resources.Connectors.Run(ctx)
	resources.Docs = resources.NewCollectionDocs(app, app.Cfg.NodeName)
	go resources.Docs.Run(ctx)
	if agent.Default != nil {
		agent.Default.Start(ctx)
	}
	return m, nil
}

// OpenKeyless connects and migrates without opening the keyring (used by key
// management commands), returning the configured master key.
func OpenKeyless(ctx context.Context, cfg *config.Config) (*pgxpool.Pool, crypto.KEK, error) {
	pool, err := db.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		return nil, nil, err
	}
	if err := db.Migrate(ctx, pool); err != nil {
		return nil, nil, err
	}
	kek, err := kms.FromEnv("AWXNEXT_", cfg.SecretKey)
	return pool, kek, err
}
