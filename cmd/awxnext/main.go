// Command awxnext is the AWX Next control plane.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/damhau/awxnext/internal/agent"
	"github.com/damhau/awxnext/internal/api"
	"github.com/damhau/awxnext/internal/auth"
	"github.com/damhau/awxnext/internal/config"
	"github.com/damhau/awxnext/internal/crypto"
	"github.com/damhau/awxnext/internal/importer"
	"github.com/damhau/awxnext/internal/jobexec"
	"github.com/damhau/awxnext/internal/kms"
	"github.com/damhau/awxnext/internal/resources"
	"github.com/damhau/awxnext/internal/runners/ansible"
	"github.com/damhau/awxnext/internal/server"
	"github.com/damhau/awxnext/internal/tracing"
	"github.com/damhau/awxnext/internal/version"
)

func usage() {
	fmt.Fprintf(os.Stderr, `Usage: awxnext <command> [flags]

Commands:
  serve             run the API server and dispatcher
  migrate           apply database migrations
  createsuperuser   create (or update) a superuser
  keys rotate       create a new active data encryption key
  keys export       print all data keys unwrapped (escrow; store offline!)
  keys import FILE  restore escrowed data keys, wrapped with the configured master key
  keys rewrap       re-wrap data keys from the AWXNEXT_OLD_* master key to the current one
  import-awx        import the configuration of an AWX installation from its database
  backup [-o FILE] [--passphrase-file F]
                    back up the database (pg_dump), and the data keys' escrow with a passphrase
  restore [--passphrase-file F] FILE
                    restore a backup into an empty database (pg_restore) and queue project updates
  inventory-import  import an inventory file, directory or script (as awx-manage inventory_import)
  hub import [--repository R] [--organization O] [--keyring FILE] DIR
                    import the collections ansible-galaxy collection download wrote, with their signatures
  provision-instance --hostname H [--node_type T] [--uuid U]
                    register an instance (as awx-manage provision_instance)
  deprovision-instance --hostname H
                    remove an instance (as awx-manage deprovision_instance)
  register-queue --queuename Q [--hostnames A,B] [--instance_percent N] [--instance_minimum N]
                    create or update an instance group (as awx-manage register_queue)
  unregister-queue --queuename Q
                    remove an instance group (as awx-manage unregister_queue)
  remove-from-queue --queuename Q --hostname H
                    take an instance out of a group (as awx-manage remove_from_queue)
  list-instances [--no-color]
                    list instance groups and instances (as awx-manage list_instances)
  agent             run a remote execution node agent (dials back to the control plane)
  shim              run one job inside a container group pod (started by the control plane)
  install-shim DEST copy this binary to DEST (job pod init container)
  rules test [-v] DIR
                    run the EventRuleTest documents of a GitOps directory through its event rules, offline
  version           print the version
`)
	os.Exit(2)
}

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	cfg := config.Load()
	server.ConfigureLogging(cfg)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var err error
	switch os.Args[1] {
	case "serve":
		err = serve(ctx, cfg)
	case "migrate":
		_, err = server.Setup(ctx, cfg)
	case "createsuperuser":
		err = createSuperuser(ctx, cfg, os.Args[2:])
	case "keys":
		err = keys(ctx, cfg, os.Args[2:])
	case "import-awx":
		err = importAWX(ctx, cfg, os.Args[2:])
	case "backup":
		err = runBackup(ctx, cfg, os.Args[2:])
	case "restore":
		err = runRestore(ctx, cfg, os.Args[2:])
	case "inventory-import":
		err = inventoryImport(ctx, cfg, os.Args[1:])
	case "hub":
		err = hubCommand(ctx, cfg, os.Args[2:])
	case "agent":
		err = runAgent(ctx, os.Args[2:])
	case "shim":
		err = runShim(ctx, os.Args[2:])
	case "rules":
		code := rulesCommand(ctx, os.Args[2:])
		stop()
		os.Exit(code)
	case "install-shim":
		if len(os.Args) != 3 {
			usage()
		}
		err = agent.InstallShim(os.Args[2])
	case "version":
		v := version.Get()
		fmt.Printf("awxnext %s", v.Version)
		if v.Commit != "" {
			fmt.Printf(" (%s", v.Commit[:min(12, len(v.Commit))])
			if v.Modified {
				fmt.Print(", modified")
			}
			if v.Built != "" {
				fmt.Printf(", built %s", v.Built)
			}
			fmt.Print(")")
		}
		fmt.Printf("\nAWX API %s\n%s\n", api.ProductVersion, v.Go)
	default:
		if name, ok := manageCommand(os.Args[1]); ok {
			err = manage(ctx, cfg, name, os.Args[2:])
			break
		}
		usage()
	}
	if err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func serve(ctx context.Context, cfg *config.Config) error {
	if err := server.Harden(); err != nil {
		slog.Warn("could not hide the server's environment from other processes of its user", "err", err)
	}
	switch cfg.ContainerRuntime {
	case "none", "process", "":
		iso, err := jobexec.Setup(ctx, cfg.JobIsolation, cfg.JobExec, cfg.JobsRoot, cfg.ProjectsRoot, "/etc/passwd")
		switch {
		case iso != nil:
			jobexec.Default = iso
			// Checkouts are the server's alone; jobs get a copy.
			os.Chmod(cfg.ProjectsRoot, 0o700)
			slog.Info("jobs run as job users, each its own", "users", len(iso.Users), "helper", iso.Helper)
		case err != nil && cfg.JobIsolation == "users":
			return fmt.Errorf("AWXNEXT_JOB_ISOLATION=users: %w", err)
		case cfg.JobPods == "true":
			slog.Info("playbooks run in pods of their own, none on this node")
		default:
			reason := "AWXNEXT_JOB_ISOLATION=off"
			if err != nil {
				reason = err.Error()
			}
			slog.Warn("jobs run as processes of the server's user (AWXNEXT_CONTAINER_RUNTIME=none): a playbook can read the files of other running jobs and change project checkouts; use this runtime for one trusted team only, or run jobs as job users (the all-in-one image)", "reason", reason)
			if agent.HasServiceAccountToken() {
				slog.Warn("a job that runs here can read this pod's Kubernetes service account token, and with the chart's containerGroups.rbac create pods that read the release's secrets, the master key included: set AWXNEXT_JOB_PODS=true, or mount no token")
			}
		}
	}
	if cfg.SecretKey == "change-me" {
		slog.Warn("AWXNEXT_SECRET_KEY is the example value of the Compose file; set your own before storing credentials")
	}
	if u, err := url.Parse(cfg.DatabaseURL); err == nil {
		if pw, _ := u.User.Password(); pw == "awxnext" {
			slog.Warn("the database password is the example value of the Compose file; set AWXNEXT_DB_PASSWORD when creating the database")
		}
	}
	stopTracing, err := tracing.Setup(ctx, api.ProductVersion, cfg.NodeName)
	if err != nil {
		return fmt.Errorf("tracing: %w", err)
	}
	defer func() {
		flush, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		stopTracing(flush)
	}()
	app, err := server.Setup(ctx, cfg)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.ProjectsRoot, 0o755); err != nil {
		return fmt.Errorf("projects root: %w", err)
	}
	jm, err := server.StartJobs(ctx, app)
	if err != nil {
		return err
	}
	defer jm.Wait()
	// A connector stopped with the node is placed on another one at once.
	defer resources.Connectors.Wait()
	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           server.Handler(app),
		ReadHeaderTimeout: 10 * time.Second,
	}
	errc := make(chan error, 1)
	go func() {
		slog.Info("listening", "addr", cfg.Listen, "version", api.ProductVersion)
		errc <- srv.ListenAndServe()
	}()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return srv.Shutdown(shutdown)
}

func createSuperuser(ctx context.Context, cfg *config.Config, args []string) error {
	fs := flag.NewFlagSet("createsuperuser", flag.ExitOnError)
	username := fs.String("username", "admin", "username")
	password := fs.String("password", os.Getenv("AWXNEXT_ADMIN_PASSWORD"), "password (or AWXNEXT_ADMIN_PASSWORD)")
	email := fs.String("email", "", "email")
	fs.Parse(args)
	if *password == "" {
		return errors.New("a password is required")
	}
	app, err := server.Setup(ctx, cfg)
	if err != nil {
		return err
	}
	err = auth.EnsureSuperuser(ctx, app, *username, *email, *password)
	if err == nil {
		fmt.Printf("superuser %q ready\n", *username)
	}
	return err
}

func keys(ctx context.Context, cfg *config.Config, args []string) error {
	if len(args) == 0 {
		usage()
	}
	switch args[0] {
	case "rotate":
		app, err := server.Setup(ctx, cfg)
		if err != nil {
			return err
		}
		id, err := app.Crypto.Rotate(ctx)
		if err == nil {
			fmt.Printf("new active data key %s\n", id)
		}
		return err
	case "export":
		app, err := server.Setup(ctx, cfg)
		if err != nil {
			return err
		}
		out, err := app.Crypto.Export(ctx)
		if err == nil {
			fmt.Println(string(out))
		}
		return err
	case "import":
		if len(args) < 2 {
			return errors.New("usage: awxnext keys import FILE")
		}
		bundle, err := os.ReadFile(args[1])
		if err != nil {
			return err
		}
		pool, kek, err := server.OpenKeyless(ctx, cfg)
		if err != nil {
			return err
		}
		n, err := crypto.Import(ctx, pool, kek, bundle)
		if err == nil {
			fmt.Printf("imported %d data keys\n", n)
		}
		return err
	case "rewrap":
		pool, newKEK, err := server.OpenKeyless(ctx, cfg)
		if err != nil {
			return err
		}
		oldKEK, err := kms.FromEnv("AWXNEXT_OLD_", "")
		if err != nil {
			return fmt.Errorf("old master key (AWXNEXT_OLD_*): %w", err)
		}
		box, err := crypto.Open(ctx, pool, oldKEK)
		if err != nil {
			return err
		}
		if err := box.Rewrap(ctx, newKEK); err != nil {
			return err
		}
		fmt.Printf("data keys re-wrapped with %s\n", newKEK.ID())
		return nil
	}
	usage()
	return nil
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func runAgent(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("agent", flag.ExitOnError)
	cfg := agent.Config{Version: api.ProductVersion}
	fs.StringVar(&cfg.URL, "url", os.Getenv("AWXNEXT_AGENT_URL"), "control plane URL (AWXNEXT_AGENT_URL)")
	fs.StringVar(&cfg.Token, "token", os.Getenv("AWXNEXT_AGENT_TOKEN"), "agent token from /api/v2/instances/N/agent_token/ (AWXNEXT_AGENT_TOKEN)")
	fs.StringVar(&cfg.Runtime, "runtime", envOr("AWXNEXT_AGENT_RUNTIME", "podman"), "podman, docker or none (ansible-runner installed on the node)")
	fs.StringVar(&cfg.RunnerCommand, "runner", envOr("AWXNEXT_RUNNER_CMD", "ansible-runner"), "ansible-runner binary for runtime none")
	fs.StringVar(&cfg.WorkDir, "work-dir", envOr("AWXNEXT_AGENT_WORK_DIR", "/var/lib/awxnext-agent"), "directory for job files")
	fs.IntVar(&cfg.Capacity, "capacity", 0, "forks capacity (default: computed from CPU and memory)")
	fs.StringVar(&cfg.CACert, "ca-cert", os.Getenv("AWXNEXT_AGENT_CA_CERT"), "PEM file with the CA of the control plane certificate")
	fs.BoolVar(&cfg.InsecureSkipVerify, "insecure", false, "skip TLS verification (testing only)")
	fs.Parse(args)
	if cfg.URL == "" || cfg.Token == "" {
		return errors.New("--url and --token are required")
	}
	return agent.RunAgent(ctx, cfg)
}

func runShim(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("shim", flag.ExitOnError)
	url := fs.String("url", "", "work unit URL")
	cfg := agent.Config{Runtime: "none", ExactWorkDir: true, Token: os.Getenv("AWXNEXT_SHIM_TOKEN")}
	fs.StringVar(&cfg.WorkDir, "work-dir", "/runner", "private data dir")
	fs.StringVar(&cfg.RunnerCommand, "runner", "ansible-runner", "ansible-runner binary")
	fs.BoolVar(&cfg.InsecureSkipVerify, "insecure", os.Getenv("AWXNEXT_SHIM_INSECURE") != "", "skip TLS verification")
	fs.Parse(args)
	if *url == "" || cfg.Token == "" {
		return errors.New("--url and AWXNEXT_SHIM_TOKEN are required")
	}
	return agent.RunShim(ctx, cfg, *url)
}

// inventoryImport is awx-manage inventory_import: the same options, the
// import recorded as a `file` inventory source with an update.
func inventoryImport(ctx context.Context, cfg *config.Config, argv []string) error {
	fs := flag.NewFlagSet("inventory-import", flag.ExitOnError)
	o := ansible.FileImport{Args: append([]string{"awxnext"}, argv...)}
	fs.StringVar(&o.InventoryName, "inventory-name", "", "name of inventory to sync")
	fs.Int64Var(&o.InventoryID, "inventory-id", 0, "id of inventory to sync")
	fs.BoolVar(&o.Overwrite, "overwrite", false, "overwrite the destination hosts and groups")
	fs.BoolVar(&o.OverwriteVars, "overwrite-vars", false, "overwrite (rather than merge) variables")
	fs.Bool("keep-vars", false, "DEPRECATED legacy option, has no effect")
	fs.StringVar(&o.Source, "source", "", "inventory directory, file, or script to load")
	fs.StringVar(&o.EnabledVar, "enabled-var", "", `host variable used to set/clear enabled flag when host is online/offline, may be specified as "foo.bar" to traverse nested dicts`)
	fs.StringVar(&o.EnabledValue, "enabled-value", "", "value of host variable specified by --enabled-var that indicates host is enabled/online")
	fs.StringVar(&o.GroupFilter, "group-filter", "", "regular expression to filter group name(s); only matches are imported")
	fs.StringVar(&o.HostFilter, "host-filter", "", "regular expression to filter host name(s); only matches are imported")
	fs.BoolVar(&o.ExcludeEmptyGroups, "exclude-empty-groups", false, "when set, exclude all groups that have no child groups, hosts, or variables")
	fs.StringVar(&o.InstanceIDVar, "instance-id-var", "", `host variable that specifies the unique, immutable instance ID, may be specified as "foo.bar" to traverse nested dicts`)
	fs.IntVar(&o.Verbosity, "v", 0, "verbosity (0-3)")
	fs.Parse(argv[1:])
	app, err := server.Setup(ctx, cfg)
	if err != nil {
		return err
	}
	_, err = ansible.ImportFile(ctx, app, o, os.Stdout)
	return err
}

func importAWX(ctx context.Context, cfg *config.Config, args []string) error {
	fs := flag.NewFlagSet("import-awx", flag.ExitOnError)
	src := fs.String("source", os.Getenv("AWX_DATABASE_URL"), "AWX database URL, e.g. postgres://awx:pass@host/awx (AWX_DATABASE_URL)")
	key := fs.String("secret-key", os.Getenv("AWX_SECRET_KEY"), "AWX SECRET_KEY used to decrypt credentials (AWX_SECRET_KEY)")
	dry := fs.Bool("dry-run", false, "import in a transaction that is rolled back, and report")
	fs.Parse(args)
	if *src == "" || *key == "" {
		return errors.New("--source and --secret-key are required")
	}
	app, err := server.Setup(ctx, cfg)
	if err != nil {
		return err
	}
	rep, err := importer.Run(ctx, app, importer.Options{SourceURL: *src, SecretKey: *key, DryRun: *dry,
		Log: func(f string, a ...any) { slog.Info(fmt.Sprintf(f, a...)) }})
	if rep != nil {
		out, _ := json.MarshalIndent(rep, "", "  ")
		fmt.Println(string(out))
	}
	if err == nil && *dry {
		fmt.Println("dry run: nothing was written")
	}
	return err
}
