package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"sort"
	"strings"
	"time"

	"github.com/damhau/awxnext/internal/api"
	"github.com/damhau/awxnext/internal/crypto"
	"github.com/damhau/awxnext/internal/metrics"
	"github.com/damhau/awxnext/internal/tracing"
	"github.com/jackc/pgx/v5"
)

// Create inserts a pending unified job. Column names are unified_jobs columns.
// Call Wake after the surrounding transaction commits.
func Create(ctx context.Context, app *api.App, db api.DBTX, values map[string]any) (int64, error) {
	if values["type"] == nil {
		return 0, fmt.Errorf("job type is required")
	}
	if _, ok := values["status"]; !ok {
		values["status"] = "pending"
	}
	// A job created in a trace, as an event rule's launch is, runs in it.
	if _, ok := values["trace_parent"]; !ok {
		if tp := tracing.Traceparent(ctx); tp != "" {
			values["trace_parent"] = tp
		}
	}
	id, err := api.ReserveID(ctx, db, "unified_jobs")
	if err != nil {
		return 0, err
	}
	values = maps.Clone(values)
	values["id"] = id
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	cols := make([]string, len(keys))
	phs := make([]string, len(keys))
	args := make([]any, len(keys))
	for i, k := range keys {
		cols[i] = pgx.Identifier{k}.Sanitize()
		phs[i] = fmt.Sprintf("$%d", i+1)
		if args[i], err = crypto.Store(app.Crypto, crypto.At("unified_jobs", k, id), values[k]); err != nil {
			return 0, err
		}
	}
	if _, err := db.Exec(ctx, "INSERT INTO unified_jobs ("+strings.Join(cols, ", ")+") VALUES ("+strings.Join(phs, ", ")+")", args...); err != nil {
		return 0, err
	}
	// As in AWX, a template's current job is set as soon as the job is
	// pending: the collection's project module waits on current_update from
	// the response that created the project.
	if ujt, ok := api.ID(values["unified_job_template_id"]); ok && ujt != 0 && activeStatus[fmt.Sprint(values["status"])] {
		_, err = db.Exec(ctx, "UPDATE unified_job_templates SET current_job_id = $2, status = $3 WHERE id = $1", ujt, id, values["status"])
	}
	return id, err
}

var activeStatus = map[string]bool{"pending": true, "waiting": true, "running": true}

// Wake signals the dispatcher (on any node) that there is work.
func Wake(ctx context.Context, db api.DBTX) {
	db.Exec(ctx, "SELECT pg_notify($1, '')", chDispatch)
}

// dispatchPending starts or places pending jobs. Approvals stay pending until decided.
func (m *Manager) dispatchPending(ctx context.Context) error {
	get := time.Now()
	rows, err := m.DB().Query(ctx, "SELECT id FROM unified_jobs WHERE status = 'pending' AND type <> 'workflow_approval' ORDER BY created, id LIMIT 200")
	if err != nil {
		return err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		ids = append(ids, id)
	}
	rows.Close()
	getSecs := time.Since(get).Seconds()
	pending := time.Now()
	m.deps.jobs, m.deps.secs = 0, 0
	var started, blocked, startSecs float64
	assigned := false
	for _, id := range ids {
		row, err := LoadRow(ctx, m.App, id)
		if err != nil {
			continue
		}
		one := time.Now()
		ok, err := m.dispatchOne(ctx, row)
		if err != nil {
			slog.Error("dispatching job", "job", id, "err", err)
			m.finish(ctx, row, Result{Status: "error", Explanation: err.Error()})
			continue
		}
		if ok {
			started++
			startSecs += time.Since(one).Seconds()
		} else {
			blocked++
		}
		assigned = assigned || ok
	}
	// AWX's task and dependency manager metrics; awxnext computes
	// dependencies in the same pass.
	now := float64(time.Now().UnixNano()) / 1e9
	for k, v := range map[string]float64{"task_manager_get_tasks_seconds": getSecs, "task_manager_pending_processed": float64(len(ids)),
		"task_manager_tasks_started": started, "task_manager_tasks_blocked": blocked, "task_manager_start_task_seconds": startSecs,
		"task_manager_process_pending_tasks_seconds": time.Since(pending).Seconds(),
		"dependency_manager_get_tasks_seconds":       getSecs, "dependency_manager_generate_dependencies_seconds": m.deps.secs,
		"dependency_manager__schedule_seconds": getSecs + m.deps.secs, "dependency_manager_pending_processed": float64(m.deps.jobs),
		"dependency_manager_recorded_timestamp": now} {
		metrics.Sub.Set(k, v)
	}
	metrics.Sub.Add("dependency_manager__schedule_calls", 1)
	if assigned {
		m.Notify(ctx, chWork, "")
	}
	return nil
}

func (m *Manager) dispatchOne(ctx context.Context, row Row) (bool, error) {
	sp := spec(row.Str("type"))
	if sp == nil {
		return false, fmt.Errorf("unknown job type %q", row.Str("type"))
	}
	id := row.ID()
	if !row.Bool("dependencies_processed") {
		if m.Refusal != nil {
			if why := m.Refusal(ctx, m, row); why != "" {
				m.finish(ctx, row, Result{Status: "failed", Explanation: why})
				return false, nil
			}
		}
		depStart := time.Now()
		if sp.Dependencies != nil {
			deps, err := sp.Dependencies(ctx, m, row)
			if err != nil {
				return false, err
			}
			for _, d := range deps {
				if _, err := m.DB().Exec(ctx, "INSERT INTO unified_job_dependencies (unified_job_id, depends_on_id) VALUES ($1, $2) ON CONFLICT DO NOTHING", id, d); err != nil {
					return false, err
				}
			}
		}
		if _, err := m.DB().Exec(ctx, "UPDATE unified_jobs SET dependencies_processed = true WHERE id = $1", id); err != nil {
			return false, err
		}
		m.deps.jobs++
		m.deps.secs += time.Since(depStart).Seconds()
	}
	// Wait for dependencies; fail if one of them failed.
	var blocking int
	var failedDep struct {
		id        int64
		typ, name string
	}
	drows, err := m.DB().Query(ctx, `SELECT d.id, d.type, d.name, d.status FROM unified_job_dependencies x JOIN unified_jobs d ON d.id = x.depends_on_id
		WHERE x.unified_job_id = $1`, id)
	if err != nil {
		return false, err
	}
	for drows.Next() {
		var did int64
		var typ, name, status string
		drows.Scan(&did, &typ, &name, &status)
		switch status {
		case "successful":
		case "failed", "error", "canceled":
			failedDep.id, failedDep.typ, failedDep.name = did, typ, name
		default:
			blocking++
		}
	}
	drows.Close()
	if failedDep.id != 0 {
		b, _ := json.Marshal(map[string]any{"job_type": failedDep.typ, "job_name": failedDep.name, "job_id": fmt.Sprint(failedDep.id)})
		m.finish(ctx, row, Result{Status: "failed", Explanation: "Previous Task Failed: " + string(b)})
		return false, nil
	}
	if blocking > 0 {
		return false, nil
	}
	if sp.Serial && !row.Bool("allow_simultaneous") && row.Has("unified_job_template_id") {
		var busy bool
		m.DB().QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM unified_jobs WHERE unified_job_template_id = $1 AND id <> $2
			AND type = $3 AND status IN ('waiting', 'running'))`, row["unified_job_template_id"], id, row.Str("type")).Scan(&busy)
		if busy {
			return false, nil
		}
	}
	if sp.InDispatcher {
		// Workflow jobs run in the dispatcher itself (no capacity).
		_, err := m.DB().Exec(ctx, "UPDATE unified_jobs SET status = 'running', started = now(), controller_node = $2 WHERE id = $1 AND status = 'pending'", id, m.Node)
		if err == nil {
			m.publishStatus(ctx, row, "running")
		}
		return false, err
	}
	impact := 1
	if sp.Impact != nil {
		impact = sp.Impact(ctx, m, row)
	}
	pl, reason, err := m.place(ctx, row, sp, impact)
	if err != nil {
		return false, err
	}
	if pl == nil {
		if reason != "" && row.Str("job_explanation") != reason {
			m.DB().Exec(ctx, "UPDATE unified_jobs SET job_explanation = $2 WHERE id = $1", id, reason)
		}
		return false, nil
	}
	tag, err := m.DB().Exec(ctx, `UPDATE unified_jobs SET status = 'waiting', execution_node = $2, controller_node = $3,
		instance_group_id = $4, task_impact = $5, job_explanation = '', modified = now() WHERE id = $1 AND status = 'pending'`,
		id, pl.executionNode, pl.controllerNode, pl.groupID, impact)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() > 0 {
		m.publishStatus(ctx, row, "waiting")
	}
	return tag.RowsAffected() > 0, nil
}

type placement struct {
	executionNode  string
	controllerNode string
	groupID        *int64
}

type instanceRow struct {
	hostname  string
	nodeType  string
	capacity  int
	remaining int
}

// instanceGroupsFor returns the ordered instance group preference for a job,
// as AWX's preferred_instance_groups: template, inventory, organization,
// prevent_instance_group_fallback on the template or inventory stopping the
// chain, and "default" only when none of them has a group.
func (m *Manager) instanceGroupsFor(ctx context.Context, row Row) ([]int64, error) {
	var out []int64
	add := func(ct string, id int64) error {
		if id == 0 {
			return nil
		}
		rows, err := m.DB().Query(ctx, "SELECT instance_group_id FROM instance_group_links WHERE content_type = $1 AND object_id = $2 ORDER BY position", ct, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var g int64
			rows.Scan(&g)
			out = append(out, g)
		}
		return nil
	}
	// Instance groups chosen at launch (stored on the job) take precedence.
	if err := add("unifiedjob", row.ID()); err != nil {
		return nil, err
	}
	if len(out) > 0 {
		return out, nil
	}
	ujt := row.Int("unified_job_template_id")
	var tplNoFallback, invNoFallback bool
	if ujt != 0 {
		ct := "jobtemplate"
		if row.Str("type") == "inventory_update" {
			ct = "inventorysource"
		}
		if err := add(ct, ujt); err != nil {
			return nil, err
		}
		m.DB().QueryRow(ctx, "SELECT prevent_instance_group_fallback FROM unified_job_templates WHERE id = $1", ujt).Scan(&tplNoFallback)
	}
	if !tplNoFallback {
		if inv := row.Int("inventory_id"); inv != 0 {
			if err := add("inventory", inv); err != nil {
				return nil, err
			}
			m.DB().QueryRow(ctx, "SELECT prevent_instance_group_fallback FROM inventories WHERE id = $1", inv).Scan(&invNoFallback)
		}
		if !invNoFallback {
			if err := add("organization", row.Int("organization_id")); err != nil {
				return nil, err
			}
		}
	}
	if len(out) == 0 {
		var def int64
		if err := m.DB().QueryRow(ctx, "SELECT id FROM instance_groups WHERE name = 'default'").Scan(&def); err == nil {
			out = append(out, def)
		}
	}
	return dedupe(out), nil
}

func dedupe(ids []int64) []int64 {
	seen := map[int64]bool{}
	var out []int64
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

func (m *Manager) place(ctx context.Context, row Row, sp *TypeSpec, impact int) (*placement, string, error) {
	var groups []int64
	if sp.ControlPlane {
		var cp int64
		if err := m.DB().QueryRow(ctx, "SELECT id FROM instance_groups WHERE name = 'controlplane'").Scan(&cp); err == nil {
			groups = []int64{cp}
		}
	} else {
		var err error
		groups, err = m.instanceGroupsFor(ctx, row)
		if err != nil {
			return nil, "", err
		}
	}
	for _, g := range groups {
		var isContainer bool
		var maxJobs, maxForks int
		if err := m.DB().QueryRow(ctx, "SELECT is_container_group, max_concurrent_jobs, max_forks FROM instance_groups WHERE id = $1", g).Scan(&isContainer, &maxJobs, &maxForks); err != nil {
			continue
		}
		if !m.groupFits(ctx, g, isContainer, maxJobs, maxForks, impact, sp.ControlPlane) {
			continue
		}
		gid := g
		if isContainer {
			ctl, err := m.controlNode(ctx)
			if err != nil || ctl == "" {
				continue
			}
			return &placement{executionNode: "", controllerNode: ctl, groupID: &gid}, "", nil
		}
		cands, err := m.candidates(ctx, g, sp.ControlPlane)
		if err != nil {
			return nil, "", err
		}
		var best *instanceRow
		for i := range cands {
			c := &cands[i]
			if c.remaining >= impact && (best == nil || c.remaining > best.remaining) {
				best = c
			}
		}
		if best == nil {
			// An idle instance may take a job larger than its capacity.
			for i := range cands {
				c := &cands[i]
				if c.remaining == c.capacity && (best == nil || c.capacity > best.capacity) {
					best = c
				}
			}
		}
		if best != nil {
			ctl := best.hostname
			if best.nodeType == "execution" {
				// Remote execution nodes are driven by a control node.
				if ctl, err = m.controlNode(ctx); err != nil || ctl == "" {
					continue
				}
			}
			return &placement{executionNode: best.hostname, controllerNode: ctl, groupID: &gid}, "", nil
		}
	}
	if !sp.ControlPlane {
		var runs bool
		if err := m.DB().QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM instance_groups WHERE id = ANY($1) AND is_container_group)
			OR EXISTS (SELECT 1 FROM instance_group_instances gi JOIN instances i ON i.id = gi.instance_id
				WHERE gi.instance_group_id = ANY($1) AND i.node_type IN ('execution', 'hybrid'))`, groups).Scan(&runs); err == nil && !runs {
			return nil, noExecutionNode, nil
		}
	}
	return nil, "Waiting for capacity in the job's instance groups.", nil
}

const noExecutionNode = "None of the job's instance groups can run playbooks: they hold no execution node and are not container groups."

// controlTaskImpact is AWX_CONTROL_NODE_TASK_IMPACT's default: the forks a
// control plane task counts for against its group's max_forks.
const controlTaskImpact = 1

// groupFits is AWX's has_remaining_capacity: whether a job fits under its
// group's max_concurrent_jobs and max_forks, zero meaning no limit. A
// group's jobs and forks are those running on its ready, enabled
// instances, whichever group sent them there; a container group's are the
// jobs it runs. A control plane task counts as controlTaskImpact forks and
// no job.
func (m *Manager) groupFits(ctx context.Context, g int64, container bool, maxJobs, maxForks, impact int, controlPlane bool) bool {
	if maxJobs == 0 && maxForks == 0 {
		return true
	}
	jobImpact := 1
	if controlPlane {
		impact, jobImpact = controlTaskImpact, 0
	}
	on := "j.instance_group_id = $1"
	if !container {
		on = `j.execution_node IN (SELECT i.hostname FROM instances i JOIN instance_group_instances gi ON gi.instance_id = i.id
			WHERE gi.instance_group_id = $1 AND i.enabled AND i.node_state = 'ready')`
	}
	var jobs, forks int
	if err := m.DB().QueryRow(ctx, `SELECT count(*), coalesce(sum(j.task_impact), 0) FROM unified_jobs j
		WHERE j.status IN ('waiting', 'running') AND `+on, g).Scan(&jobs, &forks); err != nil {
		return false
	}
	if maxJobs > 0 && maxJobs-jobs-jobImpact < 0 {
		return false
	}
	return maxForks == 0 || maxForks-forks-impact >= 0
}

func (m *Manager) candidates(ctx context.Context, group int64, controlPlane bool) ([]instanceRow, error) {
	types := "('execution', 'hybrid')"
	if controlPlane {
		types = "('control', 'hybrid')"
	}
	rows, err := m.DB().Query(ctx, `SELECT i.hostname, i.node_type, i.capacity,
			i.capacity - coalesce((SELECT sum(task_impact) FROM unified_jobs j
				WHERE j.execution_node = i.hostname AND j.status IN ('waiting', 'running')), 0)
		FROM instances i JOIN instance_group_instances gi ON gi.instance_id = i.id
		WHERE gi.instance_group_id = $1 AND i.enabled AND i.node_state = 'ready' AND i.node_type IN `+types+`
			AND i.last_seen > now() - interval '2 minutes'
		ORDER BY i.hostname`, group)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []instanceRow
	for rows.Next() {
		var r instanceRow
		if err := rows.Scan(&r.hostname, &r.nodeType, &r.capacity, &r.remaining); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// controlNode picks the least busy live control-capable node.
func (m *Manager) controlNode(ctx context.Context) (string, error) {
	var host string
	err := m.DB().QueryRow(ctx, `SELECT i.hostname FROM instances i
		WHERE i.node_type IN ('control', 'hybrid') AND i.enabled AND i.last_seen > now() - interval '2 minutes'
		ORDER BY (SELECT count(*) FROM unified_jobs j WHERE j.controller_node = i.hostname AND j.status IN ('waiting','running')), i.hostname
		LIMIT 1`).Scan(&host)
	return host, err
}
