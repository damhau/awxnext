package test

import (
	"bytes"
	"fmt"
	"net/http"
	"testing"
)

func TestOrgAdminManagesOnlyTheirUsers(t *testing.T) {
	a := adminClient(t)
	mine, other := newOrg(t, a), newOrg(t, a)
	boss, bossID := newUser(t, a)
	must(t, a.post(fmt.Sprintf("organizations/%d/admins/", mine), map[string]any{"id": bossID}), 204)
	inMine := func(uid int64) {
		t.Helper()
		must(t, boss.post(fmt.Sprintf("organizations/%d/users/", mine), map[string]any{"id": uid}), 204)
	}
	member := func(t *testing.T) (*client, int64) {
		u, id := newUser(t, a)
		inMine(id)
		return u, id
	}
	grant := func(t *testing.T, uid int64, res string, id int64, role string) {
		t.Helper()
		must(t, a.post(fmt.Sprintf("users/%d/roles/", uid), map[string]any{"id": objectRole(t, a, res, id, role)}), 204)
	}
	inventory := func(org int64) int64 {
		return must(t, a.post("inventories/", map[string]any{"name": uniq("inv"), "organization": org}), 201).id()
	}
	team := func(org int64) int64 {
		return must(t, a.post("teams/", map[string]any{"name": uniq("team"), "organization": org}), 201).id()
	}

	refused := map[string]func(t *testing.T) int64{
		"member of another organization": func(t *testing.T) int64 {
			_, id := newUser(t, a)
			must(t, a.post(fmt.Sprintf("organizations/%d/users/", other), map[string]any{"id": id}), 204)
			inMine(id)
			return id
		},
		"admin of another organization": func(t *testing.T) int64 {
			_, id := newUser(t, a)
			must(t, a.post(fmt.Sprintf("organizations/%d/admins/", other), map[string]any{"id": id}), 204)
			inMine(id)
			return id
		},
		"role on another organization's inventory": func(t *testing.T) int64 {
			_, id := member(t)
			grant(t, id, "inventories", inventory(other), "read_role")
			return id
		},
		"another organization's team": func(t *testing.T) int64 {
			_, id := member(t)
			must(t, a.post(fmt.Sprintf("teams/%d/users/", team(other)), map[string]any{"id": id}), 204)
			return id
		},
		"global role": func(t *testing.T) int64 {
			_, id := member(t)
			if _, err := app.DB.Exec(t.Context(), `INSERT INTO role_assignments (role_definition_id, user_id)
				SELECT id, $1 FROM role_definitions WHERE name = 'Organization Member'`, id); err != nil {
				t.Fatal(err)
			}
			return id
		},
		"system auditor": func(t *testing.T) int64 {
			_, id := member(t)
			must(t, a.patch(fmt.Sprintf("users/%d/", id), map[string]any{"is_system_auditor": true}), 200)
			return id
		},
		"superuser": func(t *testing.T) int64 {
			_, id := member(t)
			must(t, a.patch(fmt.Sprintf("users/%d/", id), map[string]any{"is_superuser": true}), 200)
			return id
		},
	}
	for name, make := range refused {
		t.Run(name, func(t *testing.T) {
			path := fmt.Sprintf("users/%d/", make(t))
			must(t, boss.patch(path, map[string]any{"password": "taken-over"}), 403)
			must(t, boss.patch(path, map[string]any{"first_name": "x"}), 403)
			must(t, boss.delete(path), 403)
			caps := must(t, boss.get(path), 200).Body["summary_fields"].(map[string]any)["user_capabilities"].(map[string]any)
			if caps["edit"] != false || caps["delete"] != false {
				t.Errorf("capabilities: %v", caps)
			}
		})
	}

	// Roles inside the organization, and personal credentials, keep a user theirs.
	u, id := member(t)
	grant(t, id, "inventories", inventory(mine), "admin_role")
	must(t, boss.post(fmt.Sprintf("teams/%d/users/", team(mine)), map[string]any{"id": id}), 204)
	must(t, u.post("credentials/", map[string]any{"name": uniq("c"), "user": id, "credential_type": credType(t, a, "ssh"), "inputs": map[string]any{"username": "u"}}), 201)
	path := fmt.Sprintf("users/%d/", id)
	must(t, boss.patch(path, map[string]any{"password": "reset-by-boss"}), 200)
	must(t, (&client{t: t, user: u.user, pass: "reset-by-boss"}).get("me/"), 200)
	must(t, boss.delete(path), 204)
}

func TestPasswordChangeEndsOtherSessions(t *testing.T) {
	a := adminClient(t)
	u, id := newUser(t, a)
	path := fmt.Sprintf("users/%d/", id)
	mine, elsewhere := login(t, u.user, u.pass), login(t, u.user, u.pass)
	patch := func(body string) {
		t.Helper()
		req, _ := http.NewRequest("PATCH", srv.URL+"/api/v2/"+path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRFToken", scan(t, "SELECT csrf FROM sessions WHERE user_id = $1 ORDER BY created LIMIT 1", id))
		req.AddCookie(mine)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 200 {
			t.Fatalf("PATCH %s: %d", body, res.StatusCode)
		}
	}
	patch(`{"first_name": "Me", "password": "$encrypted$"}`)
	if meWith(t, elsewhere) != 200 {
		t.Fatal("a change without a password ended a session")
	}
	patch(`{"password": "another-pw"}`)
	if got := []int{meWith(t, mine), meWith(t, elsewhere)}; got[0] != 200 || got[1] != 401 {
		t.Fatalf("own and other session after a password change: %v, want 200 and 401", got)
	}
	must(t, a.patch(path, map[string]any{"password": "reset-by-admin"}), 200)
	if meWith(t, mine) != 401 {
		t.Fatal("a session outlived the password's reset by an admin")
	}
}
