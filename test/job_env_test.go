package test

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/damhau/awxnext/internal/db"
)

func TestJobEnvNotSearchable(t *testing.T) {
	a := adminClient(t)
	for _, path := range []string{
		"jobs/?job_env__AWS_SECRET_ACCESS_KEY__startswith=a",
		"jobs/?job_env__icontains=a",
		"jobs/?not__job_env__X=a",
		"jobs/?or__job_env__X=a",
		"jobs/?order_by=job_env",
		"unified_jobs/?job_env__X__startswith=a",
		"unified_jobs/?order_by=-job_env",
		"inventory_updates/?job_env__X=a",
		"ad_hoc_commands/?job_env__X=a",
		"job_templates/?last_job__job_env__X__startswith=a",
		"job_templates/?order_by=last_job__job_env",
		"users/?order_by=password",
	} {
		if r := a.get(path); r.Status != 400 {
			t.Errorf("%s: %d %s", path, r.Status, r.Raw)
		}
	}
	must(t, a.get("job_templates/?order_by=last_job__finished"), 200)
}

func TestJobEnvRedactedByMigration(t *testing.T) {
	pool := freshDB(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`DELETE FROM schema_migrations WHERE version = '0058_redact_job_env'`)
	exec(`INSERT INTO credential_types (name, kind, injectors) VALUES ('custom', 'cloud', '{"env": {"MYCLOUD_LOGIN": "{{ token }}"}}'), ('no env', 'cloud', '{}')`)
	add := func(env string) (id int64) {
		t.Helper()
		if err := pool.QueryRow(ctx, `INSERT INTO unified_jobs (type, name, status, job_env) VALUES ('job', 'old', 'successful', $1) RETURNING id`, env).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	raw := add(`{"AWS_SECRET_ACCESS_KEY": "s1", "ANSIBLE_NET_AUTH_PASS": "s2", "k8s_token": "s3", "MYCLOUD_LOGIN": "s4",
		"HTTPS_PROXY": "http://user:s5@proxy:3128", "SSH_KEY_FILE": "/run/key", "REGION": "eu-west-1", "N": 3}`)
	empty := add(`{}`)
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	const x = "**********"
	for id, want := range map[int64]map[string]any{
		raw: {"AWS_SECRET_ACCESS_KEY": x, "ANSIBLE_NET_AUTH_PASS": x, "k8s_token": x, "MYCLOUD_LOGIN": x,
			"HTTPS_PROXY": "http://user:" + x + "@proxy:3128", "SSH_KEY_FILE": "/run/key", "REGION": "eu-west-1", "N": 3.0},
		empty: {},
	} {
		var b []byte
		if err := pool.QueryRow(ctx, "SELECT job_env FROM unified_jobs WHERE id = $1", id).Scan(&b); err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		json.Unmarshal(b, &got)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("got  %v\nwant %v", got, want)
		}
	}
}
