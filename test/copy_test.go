package test

import (
	"fmt"
	"testing"
)

func TestCopyKeepsToWhatTheUserMayUse(t *testing.T) {
	f := newLaunchFixture(t)
	a := f.a
	u, uid := newUser(t, a)
	grant := func(res string, id int64, role string) {
		t.Helper()
		must(t, a.post(fmt.Sprintf("users/%d/roles/", uid), map[string]any{"id": objectRole(t, a, res, id, role)}), 204)
	}
	created := func(res string, body map[string]any) (int64, string) {
		t.Helper()
		body["name"] = uniq("copy")
		return must(t, a.post(res+"/", body), 201).id(), body["name"].(string)
	}
	ids := func(path string) string {
		t.Helper()
		out := []int64{}
		for _, r := range must(t, a.get(path), 200).results() {
			out = append(out, int64(r["id"].(float64)))
		}
		return fmt.Sprint(out)
	}
	copyOf := func(res string, id int64) int64 {
		t.Helper()
		return must(t, u.post(fmt.Sprintf("%s/%d/copy/", res, id), map[string]any{"name": uniq("copy")}), 201).id()
	}
	refused := func(res string, id int64) {
		t.Helper()
		path := fmt.Sprintf("%s/%d/copy/", res, id)
		if r := must(t, u.get(path), 200); r.Body["can_copy"] != false || r.Body["can_copy_without_user_input"] != false {
			t.Errorf("GET %s: %s", path, r.Raw)
		}
		must(t, u.post(path, map[string]any{"name": uniq("copy")}), 403)
	}
	reports := func(res string, id int64, want map[string][]string) {
		t.Helper()
		path := fmt.Sprintf("%s/%d/copy/", res, id)
		r := must(t, u.get(path), 200)
		if r.Body["can_copy"] != true || r.Body["can_copy_without_user_input"] != (len(want) == 0) {
			t.Errorf("GET %s: %s", path, r.Raw)
		}
		for _, kind := range []string{"templates", "credentials", "inventories", "instance_groups", "labels"} {
			if got := r.Body[kind+"_unable_to_copy"]; fmt.Sprint(got) != fmt.Sprint(append([]string{}, want[kind]...)) {
				t.Errorf("GET %s: %s left out: %v, want %v", path, kind, got, want[kind])
			}
		}
	}

	// The user may add templates and credentials to the organization.
	grant("organizations", f.org, "job_template_admin_role")
	other := newOrg(t, a)
	ssh, vault := credType(t, a, "ssh"), credType(t, a, "vault")
	usable, _ := created("credentials", map[string]any{"organization": other, "credential_type": ssh, "inputs": map[string]any{"username": "u"}})
	secret, secretName := created("credentials", map[string]any{"organization": other, "credential_type": vault, "inputs": map[string]any{"vault_password": "p"}})
	ig1, _ := created("instance_groups", map[string]any{})
	ig2, ig2Name := created("instance_groups", map[string]any{})
	ig3, _ := created("instance_groups", map[string]any{})
	grant("credentials", usable, "use_role")
	grant("instance_groups", ig1, "use_role")
	grant("instance_groups", ig3, "use_role")
	grant("projects", f.project, "use_role")
	grant("inventories", f.inv, "use_role")

	jt := f.template(t, "site.yml", map[string]any{"ask_credential_on_launch": true, "ask_instance_groups_on_launch": true, "ask_inventory_on_launch": true})
	jtPath := fmt.Sprintf("job_templates/%d/", jt)
	for _, id := range []int64{usable, secret} {
		must(t, a.post(jtPath+"credentials/", map[string]any{"id": id}), 204)
	}
	for _, id := range []int64{ig3, ig2, ig1} {
		must(t, a.post(jtPath+"instance_groups/", map[string]any{"id": id}), 204)
	}
	reader, readerID := newUser(t, a)
	must(t, a.post(fmt.Sprintf("users/%d/roles/", readerID), map[string]any{"id": objectRole(t, a, "job_templates", jt, "read_role")}), 204)
	must(t, reader.post(jtPath+"copy/", map[string]any{"name": uniq("copy")}), 403)

	reports("job_templates", jt, map[string][]string{"credentials": {secretName}, "instance_groups": {ig2Name}})
	cp := copyOf("job_templates", jt)
	if got := ids(fmt.Sprintf("job_templates/%d/credentials/", cp)); got != fmt.Sprint([]int64{usable}) {
		t.Errorf("copied credentials: %s, want only %d", got, usable)
	}
	if got := ids(fmt.Sprintf("job_templates/%d/instance_groups/", cp)); got != fmt.Sprint([]int64{ig3, ig1}) {
		t.Errorf("copied instance groups: %s, want %v in order", got, []int64{ig3, ig1})
	}

	// Credentials: reading or using one isn't enough to become admin of a copy.
	own, _ := created("credentials", map[string]any{"organization": f.org, "credential_type": ssh, "inputs": map[string]any{"username": "u", "password": "p"}})
	grant("organizations", f.org, "credential_admin_role")
	refused("credentials", usable)
	reports("credentials", own, nil)
	copyOf("credentials", own)
	lookup, lookupName := created("credentials", map[string]any{"organization": other, "credential_type": credType(t, a, "hashivault_kv"),
		"inputs": map[string]any{"url": "https://vault.example.com", "token": "t", "api_version": "v2"}})
	must(t, a.post(fmt.Sprintf("credentials/%d/input_sources/", own), map[string]any{"input_field_name": "password", "source_credential": lookup,
		"metadata": map[string]any{"secret_path": "/kv/x", "secret_key": "k"}}), 201)
	reports("credentials", own, map[string][]string{"credentials": {lookupName}})
	if n := must(t, a.get(fmt.Sprintf("credentials/%d/input_sources/", copyOf("credentials", own))), 200).count(); n != 0 {
		t.Errorf("the copy looks up through a credential the user can't use")
	}

	// Workflows: a node keeps its place without the template the user can't
	// execute, or without the prompts they can't use.
	grant("organizations", f.org, "workflow_admin_role")
	foreignInv, foreignInvName := created("inventories", map[string]any{"organization": other})
	project := f.project
	f.project = must(t, a.post("projects/", map[string]any{"name": uniq("p"), "organization": other, "scm_type": "git", "scm_url": f.repo}), 201).id()
	f.waitProject(t)
	hidden := f.template(t, "site.yml", map[string]any{"ask_credential_on_launch": true})
	f.project = project
	hiddenName := fmt.Sprint(must(t, a.get(fmt.Sprintf("job_templates/%d/", hidden)), 200).Body["name"])
	wf, _ := created("workflow_job_templates", map[string]any{"organization": f.org})
	node := func(body map[string]any) int64 {
		t.Helper()
		return must(t, a.post(fmt.Sprintf("workflow_job_templates/%d/workflow_nodes/", wf), body), 201).id()
	}
	n1 := node(map[string]any{"unified_job_template": hidden, "identifier": "first"})
	n2 := node(map[string]any{"unified_job_template": jt, "identifier": "second", "inventory": foreignInv})
	must(t, a.post(fmt.Sprintf("workflow_job_template_nodes/%d/success_nodes/", n1), map[string]any{"id": n2}), 204)
	must(t, a.post(fmt.Sprintf("workflow_job_template_nodes/%d/credentials/", n1), map[string]any{"id": secret}), 204)
	must(t, a.post(fmt.Sprintf("workflow_job_template_nodes/%d/credentials/", n2), map[string]any{"id": secret}), 204)
	must(t, a.post(fmt.Sprintf("workflow_job_template_nodes/%d/instance_groups/", n2), map[string]any{"id": ig2}), 204)
	must(t, a.post(fmt.Sprintf("workflow_job_template_nodes/%d/instance_groups/", n2), map[string]any{"id": ig1}), 204)
	reports("workflow_job_templates", wf, map[string][]string{"templates": {hiddenName}, "inventories": {foreignInvName},
		"credentials": {secretName}, "instance_groups": {ig2Name}})
	nodes := map[string]map[string]any{}
	for _, n := range must(t, a.get(fmt.Sprintf("workflow_job_templates/%d/workflow_nodes/", copyOf("workflow_job_templates", wf))), 200).results() {
		nodes[n["identifier"].(string)] = n
	}
	first, second := nodes["first"], nodes["second"]
	if first == nil || second == nil || first["unified_job_template"] != nil || second["unified_job_template"] != float64(jt) || second["inventory"] != nil {
		t.Fatalf("copied nodes: %v", nodes)
	}
	if fmt.Sprint(first["success_nodes"]) != fmt.Sprintf("[%v]", second["id"]) {
		t.Errorf("the copy lost an edge: %v", first["success_nodes"])
	}
	for path, want := range map[string][]int64{
		fmt.Sprintf("workflow_job_template_nodes/%v/credentials/", first["id"]):      {},
		fmt.Sprintf("workflow_job_template_nodes/%v/credentials/", second["id"]):     {},
		fmt.Sprintf("workflow_job_template_nodes/%v/instance_groups/", second["id"]): {ig1},
	} {
		if got := ids(path); got != fmt.Sprint(want) {
			t.Errorf("%s: %s, want %v", path, got, want)
		}
	}
}
