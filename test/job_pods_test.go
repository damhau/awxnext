package test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/damhau/awxnext/internal/config"
	"github.com/damhau/awxnext/internal/resources"
	"github.com/damhau/awxnext/internal/server"
)

func TestJobPodsKeepPlaybooksOffControlNodes(t *testing.T) {
	pool := freshDB(t)
	ctx := context.Background()
	start := func(mode string) error {
		cfg := config.Load()
		cfg.DatabaseURL, cfg.SecretKey, cfg.NodeName, cfg.JobPods = pool.Config().ConnString(), "test-secret", "replica", mode
		a, err := server.Setup(ctx, cfg)
		if err != nil {
			return err
		}
		defer a.DB.Close()
		return resources.Rejoin(ctx, a, cfg.NodeName)
	}
	want := func(when, node string, container bool, members int) {
		t.Helper()
		var gotNode string
		var gotContainer bool
		var gotMembers, control int
		if err := pool.QueryRow(ctx, `SELECT (SELECT node_type FROM instances WHERE hostname = 'replica'), g.is_container_group,
			(SELECT count(*) FROM instance_group_instances WHERE instance_group_id = g.id),
			(SELECT count(*) FROM instance_group_instances m JOIN instance_groups c ON c.id = m.instance_group_id WHERE c.name = 'controlplane')
			FROM instance_groups g WHERE g.name = 'default'`).Scan(&gotNode, &gotContainer, &gotMembers, &control); err != nil {
			t.Fatal(err)
		}
		if got, exp := fmt.Sprint(gotNode, gotContainer, gotMembers, control), fmt.Sprint(node, container, members, 1); got != exp {
			t.Errorf("%s: %s, want %s", when, got, exp)
		}
	}
	for _, s := range []struct {
		mode, node string
		container  bool
		members    int
	}{{"", "hybrid", false, 1}, {"true", "control", true, 0}, {"", "control", true, 0}, {"true", "control", true, 0}, {"false", "hybrid", false, 1}} {
		if err := start(s.mode); err != nil {
			t.Fatalf("%q: %v", s.mode, err)
		}
		want(fmt.Sprintf("after AWXNEXT_JOB_PODS=%q", s.mode), s.node, s.container, s.members)
	}
	if start("maybe") == nil {
		t.Error("AWXNEXT_JOB_PODS=maybe was accepted")
	}
}

func TestJobSaysWhenNoGroupRunsPlaybooks(t *testing.T) {
	a := adminClient(t)
	group := must(t, a.post("instance_groups/", map[string]any{"name": uniq("empty")}), 201).id()
	org := must(t, a.post("organizations/", map[string]any{"name": uniq("org")}), 201).id()
	inv := must(t, a.post("inventories/", map[string]any{"name": uniq("inv"), "organization": org}), 201).id()
	must(t, a.post(fmt.Sprintf("inventories/%d/instance_groups/", inv), map[string]any{"id": group}), 204)
	id := must(t, a.post("ad_hoc_commands/", map[string]any{"inventory": inv, "module_name": "ping", "credential": nil}), 201).id()
	path := fmt.Sprintf("ad_hoc_commands/%d/", id)
	t.Cleanup(func() { a.post(path+"cancel/", nil) })
	var got any
	for range 100 {
		r := must(t, a.get(path), 200)
		if got = r.Body["job_explanation"]; got != "" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if want := "None of the job's instance groups can run playbooks: they hold no execution node and are not container groups."; got != want {
		t.Errorf("explanation %q, want %q", got, want)
	}
}
