package test

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/damhau/awxnext/internal/api"
	"github.com/damhau/awxnext/internal/crypto"
	"github.com/damhau/awxnext/internal/settings"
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

// misplacedCiphertexts lists the stored secrets that don't open where they
// are, once the tests have stored what they store: written without
// crypto.Store. Variables hold the ciphertexts tests paste, so only the names
// a job is to have decrypted count there.
func misplacedCiphertexts(ctx context.Context) []string {
	var out []string
	check := func(where, sql string, place func(row string) crypto.Place) {
		rows, err := app.DB.Query(ctx, sql)
		if err != nil {
			out = append(out, where+": "+err.Error())
			return
		}
		defer rows.Close()
		for rows.Next() {
			var row, text string
			if err := rows.Scan(&row, &text); err != nil {
				out = append(out, where+": "+err.Error())
				return
			}
			for _, ct := range regexp.MustCompile(`\$encrypted\$v1\$[^"'\s\\]*`).FindAllString(text, -1) {
				if _, err := app.Crypto.OpenAt(place(row), ct); err != nil || strings.Contains(ct, "@") {
					out = append(out, fmt.Sprintf("%s of %s: %s: %v", where, row, ct, err))
				}
			}
		}
	}
	tables := map[string]string{"credentials": "inputs", "catalog_items": "questions", "catalog_requests": "launch", "collection_signing_keys": "private_key",
		"deployments": "outputs", "eda_controller_tokens": "token", "notification_templates": "notification_configuration", "schedules": "extra_data",
		"workflow_job_nodes": "extra_data,ancestor_artifacts,loop_items", "workflow_job_template_nodes": "extra_data",
		"unified_job_templates": "survey_spec,webhook_key,scm_proxy", "unified_jobs": "artifacts,start_args"}
	for table, columns := range tables {
		for _, col := range strings.Split(columns, ",") {
			check(table+"."+col, fmt.Sprintf("SELECT id::text, %s::text FROM %s WHERE strpos(%s::text, '$encrypted$v1$') > 0", col, table, col),
				func(row string) crypto.Place { return crypto.At(table, col, row) })
		}
	}
	check("settings", "SELECT key, value::text FROM settings WHERE strpos(value::text, '$encrypted$v1$') > 0", settings.Place)
	check("unified_jobs.extra_vars", `SELECT j.id::text, e.value FROM unified_jobs j, jsonb_object_keys(j.survey_passwords) p,
		jsonb_each_text(CASE WHEN j.extra_vars LIKE '{%' THEN j.extra_vars::jsonb ELSE '{}' END) e WHERE e.key = p AND strpos(e.value, '$encrypted$v1$') > 0`,
		func(row string) crypto.Place { return crypto.At("unified_jobs", "extra_vars", row) })
	for _, res := range api.Resources() {
		if !res.Versioned {
			continue
		}
		for _, f := range res.Fields {
			if !f.Sensitive || f.Virtual {
				continue
			}
			col := f.Column
			if col == "" {
				col = f.Name
			}
			if col == "extra_vars" {
				continue
			}
			check("object_versions of "+res.Name+"."+f.Name, fmt.Sprintf(`SELECT object_id::text, (data->'%s')::text FROM object_versions
				WHERE resource = '%s' AND strpos((data->'%s')::text, '$encrypted$v1$') > 0`, f.Name, res.Name, f.Name),
				func(row string) crypto.Place { return crypto.At(res.Table, col, row) })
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
