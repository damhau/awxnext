package test

import (
	"fmt"
	"testing"
)

// A project's or an execution environment's credential is sent to the server
// its owner chooses: naming one takes the use role, as in AWX.
func TestCredentialFieldsNeedUse(t *testing.T) {
	a := adminClient(t)
	mine := newOrg(t, a)
	boss, bossID := newUser(t, a)
	must(t, a.post(fmt.Sprintf("organizations/%d/admins/", mine), map[string]any{"id": bossID}), 204)
	cred := func(typ string, inputs map[string]any) int64 {
		t.Helper()
		return must(t, a.post("credentials/", map[string]any{"name": uniq("cred"), "organization": newOrg(t, a),
			"credential_type": credType(t, a, typ), "inputs": inputs}), 201).id()
	}
	scm := cred("scm", map[string]any{"username": "u", "password": "secret"})
	registry := cred("registry", map[string]any{"host": "quay.io", "username": "u", "password": "secret"})
	gpg := cred("gpg_public_key", map[string]any{"gpg_public_key": "key"})

	for _, k := range []struct {
		res, field string
		cred       int64
		body       map[string]any
	}{
		{"projects", "credential", scm, map[string]any{"scm_type": "git", "scm_url": "https://git.example.com/x.git"}},
		{"projects", "signature_validation_credential", gpg, map[string]any{"scm_type": "git", "scm_url": "https://git.example.com/x.git"}},
		{"execution_environments", "credential", registry, map[string]any{"image": "quay.io/x/y"}},
	} {
		t.Run(k.res+" "+k.field, func(t *testing.T) {
			k.body["name"], k.body["organization"] = uniq("ref"), mine
			path := fmt.Sprintf("%s/%d/", k.res, must(t, boss.post(k.res+"/", k.body), 201).id())
			k.body["name"], k.body[k.field] = uniq("ref"), k.cred
			must(t, boss.post(k.res+"/", k.body), 403)
			must(t, boss.patch(path, map[string]any{k.field: k.cred}), 403)

			// Set by someone who may, it stays through other changes.
			must(t, a.patch(path, map[string]any{k.field: k.cred}), 200)
			must(t, boss.patch(path, map[string]any{"description": "x", k.field: k.cred}), 200)
			must(t, boss.patch(path, map[string]any{k.field: nil}), 200)
			must(t, a.post(fmt.Sprintf("users/%d/roles/", bossID), map[string]any{"id": objectRole(t, a, "credentials", k.cred, "use_role")}), 204)
			must(t, boss.patch(path, map[string]any{k.field: k.cred}), 200)
		})
	}
}
