package test

import (
	"fmt"
	"strings"
	"testing"
)

func TestAttachChecksTheChild(t *testing.T) {
	a := adminClient(t)
	f := newLaunchFixture(t)
	mine, inv, other := f.org, f.inv, newOrg(t, a)
	boss, bossID := newUser(t, a)
	must(t, a.post(fmt.Sprintf("organizations/%d/admins/", mine), map[string]any{"id": bossID}), 204)
	created := func(res string, body map[string]any) int64 {
		t.Helper()
		body["name"] = uniq("attach")
		return must(t, a.post(res+"/", body), 201).id()
	}
	jt := f.template(t, "site.yml", nil)
	group := created("instance_groups", map[string]any{})
	galaxyType := credType(t, a, "galaxy_api_token")
	galaxy := func(org int64) int64 {
		return created("credentials", map[string]any{"organization": org, "credential_type": galaxyType, "inputs": map[string]any{"url": "https://galaxy.example.com/"}})
	}

	refuse := func(path string, id int64) {
		t.Helper()
		r := boss.post(path, map[string]any{"id": id})
		missing := boss.post(path, map[string]any{"id": 99999999})
		if r.Status != 400 || r.Status != missing.Status ||
			strings.ReplaceAll(r.Raw, fmt.Sprint(id), "N") != strings.ReplaceAll(missing.Raw, "99999999", "N") {
			t.Errorf("attach %d at %s: %d %s, want the answer of a missing one: %d %s", id, path, r.Status, r.Raw, missing.Status, missing.Raw)
		}
	}
	groupPaths := []string{
		fmt.Sprintf("inventories/%d/instance_groups/", inv),
		fmt.Sprintf("job_templates/%d/instance_groups/", jt),
		fmt.Sprintf("organizations/%d/instance_groups/", mine),
	}
	for _, p := range groupPaths {
		refuse(p, group)
	}
	galaxyPath := fmt.Sprintf("organizations/%d/galaxy_credentials/", mine)
	foreign := galaxy(other)
	refuse(galaxyPath, foreign)

	// Seeing isn't using.
	must(t, a.post(fmt.Sprintf("users/%d/roles/", bossID), map[string]any{"id": objectRole(t, a, "instance_groups", group, "read_role")}), 204)
	must(t, a.post(fmt.Sprintf("users/%d/roles/", bossID), map[string]any{"id": objectRole(t, a, "credentials", foreign, "read_role")}), 204)
	for _, p := range groupPaths {
		must(t, boss.post(p, map[string]any{"id": group}), 403)
	}
	must(t, boss.post(galaxyPath, map[string]any{"id": foreign}), 403)

	must(t, a.post(fmt.Sprintf("users/%d/roles/", bossID), map[string]any{"id": objectRole(t, a, "instance_groups", group, "use_role")}), 204)
	for _, p := range groupPaths {
		must(t, boss.post(p, map[string]any{"id": group}), 204)
		must(t, boss.post(p, map[string]any{"id": group, "disassociate": true}), 204)
	}
	must(t, boss.post(galaxyPath, map[string]any{"id": galaxy(mine)}), 204)
}

func TestReaderCannotDetachHosts(t *testing.T) {
	a := adminClient(t)
	inv := must(t, a.post("inventories/", map[string]any{"name": uniq("inv"), "organization": newOrg(t, a)}), 201).id()
	in := func(res string) int64 {
		return must(t, a.post(res+"/", map[string]any{"name": uniq("x"), "inventory": inv}), 201).id()
	}
	host, parent, child := in("hosts"), in("groups"), in("groups")
	links := []struct {
		path string
		id   int64
	}{
		{fmt.Sprintf("groups/%d/hosts/", parent), host},
		{fmt.Sprintf("groups/%d/children/", parent), child},
		{fmt.Sprintf("hosts/%d/groups/", host), child},
	}
	for _, l := range links {
		must(t, a.post(l.path, map[string]any{"id": l.id}), 204)
	}
	u, uid := newUser(t, a)
	must(t, a.post(fmt.Sprintf("users/%d/roles/", uid), map[string]any{"id": objectRole(t, a, "inventories", inv, "read_role")}), 204)
	for _, l := range links {
		for _, disassociate := range []bool{true, false} {
			if r := u.post(l.path, map[string]any{"id": l.id, "disassociate": disassociate}); r.Status != 403 {
				t.Errorf("a reader's change at %s (disassociate %v): %d %s", l.path, disassociate, r.Status, r.Raw)
			}
		}
	}
	must(t, a.post(fmt.Sprintf("users/%d/roles/", uid), map[string]any{"id": objectRole(t, a, "inventories", inv, "admin_role")}), 204)
	for _, l := range links {
		must(t, u.post(l.path, map[string]any{"id": l.id, "disassociate": true}), 204)
		must(t, u.post(l.path, map[string]any{"id": l.id}), 204)
	}
}
