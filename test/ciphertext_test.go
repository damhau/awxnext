package test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/damhau/awxnext/internal/crypto"
	"github.com/damhau/awxnext/internal/db"
	"github.com/damhau/awxnext/internal/resources"
)

const movedSecret = "m0ved-s3cret"

func scan(t *testing.T, sql string, args ...any) string {
	t.Helper()
	var s string
	if err := app.DB.QueryRow(context.Background(), sql, args...).Scan(&s); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return s
}

// openAt decrypts a ciphertext a test read from the database.
func openAt(t *testing.T, stored, table, column string, row any) string {
	t.Helper()
	plain, err := app.Crypto.OpenAt(crypto.At(table, column, row), stored)
	if err != nil {
		t.Errorf("%s.%s of %v: %v", table, column, row, err)
	}
	return plain
}

// storedSecret is the ciphertext of a credential's password.
func storedSecret(t *testing.T, a *client, org int64) (cred int64, ciphertext string) {
	t.Helper()
	cred = must(t, a.post("credentials/", map[string]any{"name": uniq("c"), "organization": org, "credential_type": credType(t, a, "ssh"),
		"inputs": map[string]any{"username": "u", "password": movedSecret}}), 201).id()
	ciphertext = scan(t, "SELECT inputs->>'password' FROM credentials WHERE id = $1", cred)
	if !strings.HasPrefix(ciphertext, "$encrypted$v1$") {
		t.Fatalf("stored password: %q", ciphertext)
	}
	return cred, ciphertext
}

func passwordSurvey(def string) map[string]any {
	return map[string]any{"name": "s", "description": "", "spec": []any{
		map[string]any{"question_name": "Raw", "variable": "raw", "type": "password", "required": false, "default": def}}}
}

func TestCiphertextFromElsewhereRefused(t *testing.T) {
	f := newJobFixture(t)
	a := f.a
	cred, ct := storedSecret(t, a, f.org)
	refused := func(where string, r resp) {
		t.Helper()
		if r.Status != 400 || !strings.Contains(r.Raw, "accepted only where it is stored") {
			t.Errorf("%s: %d %s", where, r.Status, r.Raw)
		}
	}
	ssh := credType(t, a, "ssh")
	for _, field := range []string{"password", "username"} {
		refused("credential "+field, a.post("credentials/", map[string]any{"name": uniq("c"), "organization": f.org, "credential_type": ssh, "inputs": map[string]any{field: ct}}))
	}
	refused("another field of the credential", a.patch(fmt.Sprintf("credentials/%d/", cred), map[string]any{"inputs": map[string]any{"username": ct, "password": "$encrypted$"}}))
	must(t, a.patch(fmt.Sprintf("credentials/%d/", cred), map[string]any{"inputs": map[string]any{"username": "u2", "password": ct}}), 200)
	must(t, a.patch(fmt.Sprintf("credentials/%d/", cred), map[string]any{"inputs": map[string]any{"username": "u3", "password": "$encrypted$"}}), 200)
	copied := must(t, a.post(fmt.Sprintf("credentials/%d/copy/", cred), map[string]any{"name": uniq("copy")}), 201).id()
	for _, id := range []int64{cred, copied} {
		got := scan(t, "SELECT inputs->>'password' FROM credentials WHERE id = $1", id)
		if plain := openAt(t, got, "credentials", "inputs", id); plain != movedSecret || (got == ct) != (id == cred) {
			t.Errorf("credential %d: password %q, stored as %q", id, plain, got)
		}
	}

	refused("project proxy", a.patch(fmt.Sprintf("projects/%d/", f.project), map[string]any{"scm_proxy": ct}))
	refused("setting", a.patch("settings/logging/", map[string]any{"LOG_AGGREGATOR_PASSWORD": ct}))

	jt := f.template(t, "site.yml", map[string]any{"ask_variables_on_launch": true})
	extra := map[string]any{"raw": ct}
	const rrule = "DTSTART:20300101T000000Z RRULE:FREQ=DAILY"
	refused("schedule", a.post(fmt.Sprintf("job_templates/%d/schedules/", jt), map[string]any{"name": uniq("s"), "rrule": rrule, "extra_data": extra}))
	wf := must(t, a.post("workflow_job_templates/", map[string]any{"name": uniq("wf"), "organization": f.org}), 201).id()
	nodes := fmt.Sprintf("workflow_job_templates/%d/workflow_nodes/", wf)
	refused("node", a.post(nodes, map[string]any{"unified_job_template": jt, "extra_data": extra}))
	refused("node without a template", a.post(nodes, map[string]any{"extra_data": extra}))
	refused("bulk launch", a.post("bulk/job_launch/", map[string]any{"jobs": []any{map[string]any{"unified_job_template": jt, "extra_data": extra}}}))

	survey := fmt.Sprintf("job_templates/%d/survey_spec/", jt)
	refused("survey default", a.post(survey, passwordSurvey(ct)))
	must(t, a.post(survey, passwordSurvey("d3fault")), 200)
	must(t, a.post(survey, passwordSurvey("$encrypted$")), 200)
	must(t, a.patch(fmt.Sprintf("job_templates/%d/", jt), map[string]any{"survey_enabled": true}), 200)
	refused("survey answer", a.post(fmt.Sprintf("job_templates/%d/launch/", jt), map[string]any{"extra_vars": extra}))

	// A node's secret is shown, and sent back, as the placeholder.
	n := must(t, a.post(nodes, map[string]any{"unified_job_template": jt, "extra_data": map[string]any{"raw": "n0de-secret"}}), 201)
	if fmt.Sprint(n.Body["extra_data"]) != "map[raw:$encrypted$]" {
		t.Errorf("node extra_data: %v", n.Body["extra_data"])
	}
	was := scan(t, "SELECT extra_data->>'raw' FROM workflow_job_template_nodes WHERE id = $1", n.id())
	must(t, a.patch(fmt.Sprintf("workflow_job_template_nodes/%d/", n.id()), map[string]any{"extra_data": n.Body["extra_data"]}), 200)
	if got := scan(t, "SELECT extra_data->>'raw' FROM workflow_job_template_nodes WHERE id = $1", n.id()); got != was || !strings.HasPrefix(got, "$encrypted$v1$") {
		t.Errorf("node secret: %q, was %q", got, was)
	}
}

func TestNotificationSecretsNotShown(t *testing.T) {
	a := adminClient(t)
	org := newOrg(t, a)
	_, ct := storedSecret(t, a, org)
	conf := func(pw string) map[string]any {
		return map[string]any{"url": "https://hooks.example.com/", "http_method": "POST", "headers": map[string]any{}, "username": "u", "password": pw}
	}
	body := map[string]any{"name": uniq("nt"), "organization": org, "notification_type": "webhook", "notification_configuration": conf(ct)}
	if r := a.post("notification_templates/", body); r.Status != 400 || !strings.Contains(r.Raw, "accepted only where it is stored") {
		t.Errorf("ciphertext: %d %s", r.Status, r.Raw)
	}
	body["notification_configuration"] = conf("first-pw")
	id := must(t, a.post("notification_templates/", body), 201).id()
	base := fmt.Sprintf("notification_templates/%d/", id)
	const q = "SELECT notification_configuration->>'password' FROM notification_templates WHERE id = $1"
	first := scan(t, q, id)
	must(t, a.patch(base, map[string]any{"notification_configuration": conf("second-pw")}), 200)
	for _, path := range []string{base, base + "history/", base + "history/1/", fmt.Sprintf("activity_stream/?object1=notification_template&object1_id=%d", id),
		base + "activity_stream/"} {
		r := a.get(path)
		if strings.Contains(r.Raw, "$encrypted$v1$") || strings.Contains(r.Raw, "first-pw") {
			t.Errorf("%s: %s", path, r.Raw)
		}
	}
	for _, table := range []string{"activity_stream", "object_versions"} {
		if n := scan(t, "SELECT count(*)::text FROM "+table+" WHERE changes::text LIKE '%hooks.example.com%$encrypted$v1$%'"); n != "0" {
			t.Errorf("%s holds %s ciphertexts", table, n)
		}
	}
	must(t, a.post(base+"history/1/revert/", nil), 200)
	if got := scan(t, q, id); got != first {
		t.Errorf("reverted password: %q, want %q", got, first)
	}
}

func TestCiphertextInExtraVarsNotDecrypted(t *testing.T) {
	f := newJobFixture(t)
	a := f.a
	_, ct := storedSecret(t, a, f.org)
	check := func(what string, job resp, want string) {
		t.Helper()
		mustStatus(t, f, job, "successful")
		if out := f.stdout(t, job.id()); !strings.Contains(out, "raw="+want) || strings.Contains(out, movedSecret) {
			t.Errorf("%s: want raw=%s in:\n%s", what, want, out)
		}
	}
	jt := f.template(t, "site.yml", map[string]any{"ask_variables_on_launch": true})
	check("launch", f.launch(t, a, jt, map[string]any{"extra_vars": map[string]any{"raw": ct}}), ct)

	// Nor in the template's variables, under the name of an unanswered password.
	own := f.template(t, "site.yml", map[string]any{"extra_vars": "raw: " + ct, "survey_enabled": true})
	must(t, a.post(fmt.Sprintf("job_templates/%d/survey_spec/", own), passwordSurvey("")), 200)
	check("template", f.launch(t, a, own, nil), ct)

	// A password answer is, when relaunched and scheduled from the job too.
	job := f.launch(t, a, own, map[string]any{"extra_vars": map[string]any{"raw": "pw"}})
	check("answer", job, "pw")
	again := must(t, a.post(fmt.Sprintf("jobs/%d/relaunch/", job.id()), nil), 201)
	check("relaunch", waitJob(t, a, fmt.Sprintf("jobs/%d/", again.id())), "pw")

	if r := a.get(fmt.Sprintf("jobs/%d/create_schedule/", job.id())); strings.Contains(r.Raw, "$encrypted$v1$") {
		t.Errorf("create_schedule: %s", r.Raw)
	}
	s := must(t, a.post(fmt.Sprintf("jobs/%d/create_schedule/", job.id()), nil), 201)
	app.DB.Exec(context.Background(), "UPDATE schedules SET enabled = true, next_run = now() - interval '1 second' WHERE id = $1", s.id())
	resources.ScheduleTick(context.Background(), jobManager)
	runs := a.get(fmt.Sprintf("schedules/%d/jobs/", s.id()))
	if runs.count() != 1 {
		t.Fatalf("scheduled jobs: %s", runs.Raw)
	}
	check("schedule", waitJob(t, a, fmt.Sprintf("jobs/%d/", int64(runs.results()[0]["id"].(float64)))), "pw")
}

func TestSecretVarsMigration(t *testing.T) {
	pool := freshDB(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`DELETE FROM schema_migrations WHERE version = '0059_secret_vars'`)
	exec(`INSERT INTO unified_jobs (type, name, status, extra_vars, survey_passwords) VALUES
		('job', 'a', 'pending', '{"pw": "$encrypted$v1$k$abc=", "n": 1, "tok": "$encrypted$v1$k$def="}', '{"old": "$encrypted$"}'),
		('job', 'b', 'pending', '{"who": "me"}', '{}')`)
	exec(`INSERT INTO activity_stream (operation, object1, changes) VALUES ('update', 'notification_template', '{"c": [{"password": "$encrypted$v1$k$abc="}, {"password": "x"}]}')`)
	exec(`INSERT INTO object_versions (resource, object_id, version, operation, data, changes) VALUES
		('notification_templates', 1, 1, 'create', '{"password": "$encrypted$v1$k$abc="}', '{"password": "$encrypted$v1$k$abc="}')`)
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	for sql, want := range map[string]string{
		"SELECT survey_passwords FROM unified_jobs WHERE name = 'a'": `{"old":"$encrypted$","pw":"$encrypted$","tok":"$encrypted$"}`,
		"SELECT survey_passwords FROM unified_jobs WHERE name = 'b'": `{}`,
		"SELECT changes FROM activity_stream":                        `{"c":[{"password":"$encrypted$"},{"password":"x"}]}`,
		"SELECT changes FROM object_versions":                        `{"password":"$encrypted$"}`,
		"SELECT data FROM object_versions":                           `{"password":"$encrypted$v1$k$abc="}`,
	} {
		var v any
		if err := pool.QueryRow(ctx, sql).Scan(&v); err != nil {
			t.Fatal(err)
		}
		if b, _ := json.Marshal(v); string(b) != want {
			t.Errorf("%s: %s, want %s", sql, b, want)
		}
	}
}

// Someone who can write to the database, but has no key, can't have a secret
// decrypted in an object of theirs.
func TestCiphertextMovedInTheDatabase(t *testing.T) {
	f := newJobFixture(t)
	a := f.a
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if tag, err := app.DB.Exec(ctx, sql, args...); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("%s: %v, %v", sql, tag, err)
		}
	}
	cred, ct := storedSecret(t, a, f.org)
	resolve := func(id int64) string {
		_, err := resources.ResolveCredential(ctx, app, id)
		return fmt.Sprint(err)
	}
	const refused = "it was encrypted for another field or object"
	if err := resolve(cred); err != "<nil>" {
		t.Fatal(err)
	}
	own, _ := storedSecret(t, a, f.org)
	exec("UPDATE credentials SET inputs = jsonb_build_object('username', 'u', 'password', $2::text) WHERE id = $1", own, ct)
	if err := resolve(own); !strings.Contains(err, refused) || !strings.Contains(err, fmt.Sprintf("credentials/inputs/%d", own)) {
		t.Errorf("another row: %s", err)
	}
	must(t, a.patch(fmt.Sprintf("credentials/%d/", own), map[string]any{"inputs": map[string]any{"username": "u", "password": "again"}}), 200)
	if err := resolve(own); err != "<nil>" {
		t.Errorf("entered again: %s", err)
	}

	jt := f.template(t, "site.yml", map[string]any{"survey_enabled": true})
	must(t, a.post(fmt.Sprintf("job_templates/%d/survey_spec/", jt), passwordSurvey("d3fault")), 200)
	exec("UPDATE unified_job_templates SET survey_spec = jsonb_set(survey_spec, '{spec,0,default}', to_jsonb($2::text)) WHERE id = $1", jt, ct)
	job := f.launch(t, a, jt, nil)
	mustStatus(t, f, job, "failed")
	if out := f.stdout(t, job.id()); strings.Contains(out, movedSecret) || !strings.Contains(out+job.Raw, refused) {
		t.Errorf("another table: %s\n%s", job.Raw, out)
	}
	// The suite checks at its end that every stored secret opens.
	must(t, a.post(fmt.Sprintf("job_templates/%d/survey_spec/", jt), passwordSurvey("d3fault")), 200)
	exec("DELETE FROM unified_jobs WHERE id = $1", job.id())
}

func TestCopiedNodeSecretsOpen(t *testing.T) {
	f := newJobFixture(t)
	a := f.a
	jt := f.template(t, "site.yml", map[string]any{"survey_enabled": true, "ask_variables_on_launch": true})
	must(t, a.post(fmt.Sprintf("job_templates/%d/survey_spec/", jt), passwordSurvey("d3fault")), 200)
	jtCopy := must(t, a.post(fmt.Sprintf("job_templates/%d/copy/", jt), map[string]any{"name": uniq("jt")}), 201).id()
	def := scan(t, "SELECT survey_spec->'spec'->0->>'default' FROM unified_job_templates WHERE id = $1", jtCopy)
	if got := openAt(t, def, "unified_job_templates", "survey_spec", jtCopy); got != "d3fault" {
		t.Errorf("copied survey default: %q", got)
	}
	wf := must(t, a.post("workflow_job_templates/", map[string]any{"name": uniq("wf"), "organization": f.org}), 201).id()
	must(t, a.post(fmt.Sprintf("workflow_job_templates/%d/workflow_nodes/", wf), map[string]any{"unified_job_template": jt, "extra_data": map[string]any{"raw": "n0de-secret"}}), 201)
	wfCopy := must(t, a.post(fmt.Sprintf("workflow_job_templates/%d/copy/", wf), map[string]any{"name": uniq("wf")}), 201).id()
	run := must(t, a.post(fmt.Sprintf("workflow_job_templates/%d/launch/", wfCopy), nil), 201)
	waitJob(t, a, fmt.Sprintf("workflow_jobs/%d/", run.id()))
	again := must(t, a.post(fmt.Sprintf("workflow_jobs/%d/relaunch/", run.id()), nil), 201)
	waitJob(t, a, fmt.Sprintf("workflow_jobs/%d/", again.id()))
	for _, id := range []int64{run.id(), again.id()} {
		node := scan(t, "SELECT id::text FROM workflow_job_nodes WHERE workflow_job_id = $1", id)
		if got := openAt(t, scan(t, "SELECT extra_data->>'raw' FROM workflow_job_nodes WHERE id = $1::bigint", node), "workflow_job_nodes", "extra_data", node); got != "n0de-secret" {
			t.Errorf("node of workflow job %d: %q", id, got)
		}
		var job int64
		app.DB.QueryRow(context.Background(), "SELECT job_id FROM workflow_job_nodes WHERE id = $1::bigint", node).Scan(&job)
		// Only a variable the job had decrypted is masked in its output.
		if out := f.stdout(t, job); !strings.Contains(out, `raw=$encrypted$"`) {
			t.Errorf("job of workflow job %d:\n%s", id, out)
		}
	}
}
