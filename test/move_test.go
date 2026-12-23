package test

import (
	"fmt"
	"testing"
)

func TestMoveNeedsAddAtTheDestination(t *testing.T) {
	a := adminClient(t)
	here, there := newOrg(t, a), newOrg(t, a)
	folder := must(t, a.post("folders/", map[string]any{"name": uniq("folder"), "organization": here}), 201).id()
	ssh := credType(t, a, "ssh")
	for _, k := range []struct {
		res, orgRole string
		body         map[string]any
	}{
		{"credentials", "credential_admin_role", map[string]any{"credential_type": ssh, "inputs": map[string]any{"username": "u"}}},
		{"workflow_job_templates", "workflow_admin_role", map[string]any{}},
		{"teams", "admin_role", map[string]any{}},
		{"inventories", "inventory_admin_role", map[string]any{}},
	} {
		t.Run(k.res, func(t *testing.T) {
			k.body["name"], k.body["organization"] = uniq("move"), here
			id := must(t, a.post(k.res+"/", k.body), 201).id()
			path := fmt.Sprintf("%s/%d/", k.res, id)
			u, uid := newUser(t, a)
			grant := func(res string, id int64, role string) {
				t.Helper()
				must(t, a.post(fmt.Sprintf("users/%d/roles/", uid), map[string]any{"id": objectRole(t, a, res, id, role)}), 204)
			}
			grant(k.res, id, "admin_role")
			moved := map[string]any{}
			for f, v := range k.body {
				moved[f] = v
			}
			moved["organization"] = there

			must(t, u.patch(path, map[string]any{"description": "still theirs", "organization": here}), 200)
			must(t, u.patch(path, map[string]any{"organization": there}), 403)
			must(t, u.do("PUT", path, moved), 403)
			if k.res != "teams" {
				must(t, u.patch(path, map[string]any{"folder": folder}), 403)
			}

			// The first version is in the first organization.
			must(t, a.patch(path, map[string]any{"organization": there}), 200)
			must(t, u.post(path+"history/1/revert/", nil), 403)
			grant("organizations", here, k.orgRole)
			must(t, u.post(path+"history/1/revert/", nil), 200)

			must(t, u.patch(path, map[string]any{"organization": there}), 403)
			grant("organizations", there, k.orgRole)
			must(t, u.do("PUT", path, moved), 200)
		})
	}

	t.Run("labels", func(t *testing.T) {
		boss, bossID := newUser(t, a)
		must(t, a.post(fmt.Sprintf("organizations/%d/admins/", here), map[string]any{"id": bossID}), 204)
		label := fmt.Sprintf("labels/%d/", must(t, boss.post("labels/", map[string]any{"name": uniq("label"), "organization": here}), 201).id())
		must(t, boss.patch(label, map[string]any{"organization": there}), 403)
		must(t, a.post(fmt.Sprintf("organizations/%d/users/", there), map[string]any{"id": bossID}), 204)
		must(t, boss.patch(label, map[string]any{"organization": there}), 200)
	})
}
