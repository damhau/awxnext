package test

import (
	"fmt"
	"net/url"
	"testing"
)

func TestFiltersRefuseSensitiveFields(t *testing.T) {
	a := adminClient(t)
	for _, path := range []string{
		"inventories/?variables__icontains=a",
		"hosts/?variables__icontains=a",
		"hosts/?order_by=variables",
		"hosts/?inventory__variables__icontains=a",
		"hosts/?groups__variables__icontains=a",
		"hosts/?or__inventory__variables__icontains=a",
		"hosts/?not__inventory__variables__icontains=a",
		"hosts/?chain__inventory__variables__icontains=a",
		"hosts/?order_by=inventory__variables",
		"hosts/?host_filter=" + url.QueryEscape("inventory__variables__icontains=a"),
		"groups/?variables__icontains=a",
		"job_templates/?inventory__variables__icontains=a",
		"job_templates/?extra_vars__icontains=a",
		"job_templates/?host_config_key__startswith=a",
		"job_templates/?survey_spec__icontains=a",
		"job_templates/?credentials__inputs__username=a",
		"credentials/?inputs__username__startswith=a",
		"credentials/?order_by=inputs",
		"jobs/?extra_vars__icontains=a",
		"jobs/?artifacts__a=a",
		"jobs/?job_args__icontains=a",
		"jobs/?job_template__extra_vars__icontains=a",
		"workflow_job_templates/?extra_vars__icontains=a",
		"workflow_job_template_nodes/?extra_data__a=a",
		"schedules/?extra_data__a=a",
		"notification_templates/?notification_configuration__a=a",
		"ad_hoc_commands/?extra_vars__icontains=a",
	} {
		if r := a.get(path); r.Status != 400 {
			t.Errorf("%s: %d %s", path, r.Status, r.Raw)
		}
	}
	must(t, a.get("credential_types/?inputs__icontains=a"), 200)

	const hop = "inventory__organization__"
	deep := "last_job__unified_job_template__last_job__unified_job_template__last_job__"
	must(t, a.get("hosts/?"+hop+"name=a"), 200)
	must(t, a.get("job_templates/?"+deep+"name=a"), 200)
	must(t, a.get("job_templates/?"+deep+"unified_job_template__name=a"), 400)
	must(t, a.get("hosts/?ansible_facts__a__b__c__d__e__f__g=a"), 200)
}

func TestFiltersStopAtWhatTheUserCanView(t *testing.T) {
	f := newLaunchFixture(t)
	a := f.a
	jt := f.template(t, "site.yml", nil)
	u, uid := newUser(t, a)
	must(t, a.post(fmt.Sprintf("users/%d/roles/", uid), map[string]any{"id": objectRole(t, a, "job_templates", jt, "read_role")}), 204)
	invName := fmt.Sprint(must(t, a.get(fmt.Sprintf("inventories/%d/", f.inv)), 200).Body["name"])
	name := url.QueryEscape(invName)
	id := fmt.Sprintf("id=%d&", jt)
	filters := []string{
		"inventory__name=" + name,
		"inventory__name__startswith=" + name[:3],
		"or__inventory__name=" + name,
		"chain__inventory__name=" + name,
		"inventory__organization__id__gt=0",
	}
	for _, q := range filters {
		path := "job_templates/?" + id + q
		if n := must(t, a.get(path), 200).count(); n != 1 {
			t.Errorf("%s as admin: %d results", path, n)
		}
		if n := must(t, u.get(path), 200).count(); n != 0 {
			t.Errorf("%s matches through an inventory the user can't view", path)
		}
	}
	if n := must(t, u.get("job_templates/?"+id+"order_by=inventory__name"), 200).count(); n != 1 {
		t.Errorf("ordering through an invisible inventory lost the template")
	}
	must(t, a.post(fmt.Sprintf("users/%d/roles/", uid), map[string]any{"id": objectRole(t, a, "inventories", f.inv, "read_role")}), 204)
	for _, q := range filters[:4] {
		if n := must(t, u.get("job_templates/?"+id+q), 200).count(); n != 1 {
			t.Errorf("%s doesn't match through an inventory the user can view", q)
		}
	}
}
