package test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/damhau/awxnext/internal/api"
)

func TestResourcesDecideTheirSecurity(t *testing.T) {
	setup(t)
	for _, res := range api.Resources() {
		for _, p := range res.Problems() {
			t.Error(p)
		}
	}
}

// unmaskedCiphertexts lists the fields that aren't Sensitive and whose column
// holds a ciphertext, once the tests have stored what they store. Job events
// are left out: they hold what playbooks print, a pasted ciphertext included.
func unmaskedCiphertexts(ctx context.Context) []string {
	var out []string
	for _, res := range api.Resources() {
		if strings.HasSuffix(res.Name, "_events") {
			continue
		}
		for _, f := range res.Fields {
			if f.Sensitive || f.Virtual || f.Type != api.TJSON && f.Type != api.TText && f.Type != api.TString {
				continue
			}
			where := ""
			if res.Discriminator {
				where = " AND type = '" + res.Type + "'"
			}
			col := f.Column
			if col == "" {
				col = f.Name
			}
			var held bool
			if err := app.DB.QueryRow(ctx, fmt.Sprintf(`SELECT EXISTS (SELECT 1 FROM %s WHERE strpos(%q::text, '$encrypted$v1$') > 0%s)`, res.Table, col, where)).Scan(&held); err != nil {
				out = append(out, fmt.Sprintf("%s.%s: %v", res.Name, f.Name, err))
			} else if held {
				out = append(out, res.Name+"."+f.Name)
			}
		}
	}
	return out
}

func TestCatalogQuestionsAreNotFilterable(t *testing.T) {
	a := adminClient(t)
	for _, q := range []string{"catalog_items/?questions__x__value__startswith=a", "catalog_items/?order_by=questions", "deployments/?outputs__x=a",
		"credentials/?inputs__password=a", "credentials/?order_by=inputs", "job_templates/?credentials__inputs__password=a"} {
		must(t, a.get(q), 400)
	}
}

func TestInputSourceMoveNeedsChangeOnItsOldCredential(t *testing.T) {
	a := adminClient(t)
	org := must(t, a.post("organizations/", map[string]any{"name": uniq("org")}), 201).id()
	kind := func(ns string) int64 {
		return int64(must(t, a.get("credential_types/?namespace="+ns), 200).results()[0]["id"].(float64))
	}
	cred := func(ns string, inputs map[string]any) int64 {
		return must(t, a.post("credentials/", map[string]any{"name": uniq("cred"), "organization": org, "credential_type": kind(ns), "inputs": inputs}), 201).id()
	}
	target, own := cred("ssh", map[string]any{}), cred("ssh", map[string]any{})
	source := cred("hashivault_kv", map[string]any{"url": "https://vault.example.com", "token": "t", "api_version": "v1"})
	src := must(t, a.post("credential_input_sources/", map[string]any{"target_credential": target, "source_credential": source,
		"input_field_name": "password", "metadata": map[string]any{"secret_path": "/a", "secret_key": "b"}}), 201).id()
	u, uid := newUser(t, a)
	grant := func(role string, id int64) {
		t.Helper()
		rd := int64(must(t, a.get("role_definitions/?name="+role), 200).results()[0]["id"].(float64))
		must(t, a.post("role_user_assignments/", map[string]any{"role_definition": rd, "user": uid, "object_id": id}), 201)
	}
	grant("Credential+Use", target)
	grant("Credential+Use", source)
	grant("Credential+Admin", own)
	path := fmt.Sprintf("credential_input_sources/%d/", src)
	must(t, u.get(path), 200)
	must(t, u.patch(path, map[string]any{"target_credential": own}), 403)
	grant("Credential+Admin", target)
	must(t, u.patch(path, map[string]any{"target_credential": own}), 200)
}
