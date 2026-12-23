package resources

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/damhau/awxnext/internal/api"
	"github.com/damhau/awxnext/internal/crypto"
	"github.com/damhau/awxnext/internal/jobs"
	"github.com/damhau/awxnext/internal/rbac"
	"github.com/damhau/awxnext/internal/tmpl"
)

// Notification types: AWX's email, Slack and webhook, and awxnext's Teams.
var notificationTypeChoices = labelled("email", "Email", "slack", "Slack", "teams", "Microsoft Teams", "webhook", "Webhook")

// notificationSecrets is each type's secret configuration field, stored
// encrypted and shown as $encrypted$.
var notificationSecrets = map[string]string{"email": "password", "slack": "token", "teams": "url", "webhook": "password"}

// webhookFields describes the webhook notification_configuration.
var webhookFields = map[string]string{
	"url": "string", "http_method": "string", "headers": "object", "username": "string", "password": "password",
	"disable_ssl_verification": "boolean",
}

// messageEvents are the events with custom messages, beside workflow_approval.
var messageEvents = append([]string{"started", "success", "error"}, changeEvents...)

const defaultMessage = "{{ job_friendly_name }} #{{ job.id }} '{{ job.name }}' {{ job.status }}: {{ url }}"

// validateNotificationConfig checks a configuration for its type and encrypts its secret.
func validateNotificationConfig(c *Ctx, typ string, cfg map[string]any, old map[string]any) (map[string]any, error) {
	switch typ {
	case "email":
		return validateEmailConfig(c, cfg, old)
	case "slack":
		return validateSlackConfig(c, cfg, old)
	case "teams":
		return validateTeamsConfig(c, cfg, old)
	}
	return validateWebhookConfig(c, cfg, old)
}

// configField is a notification_configuration field with its AWX type. A
// field with no default is required, unless it is optional.
type configField struct {
	name, typ string
	def       any
	optional  bool
}

// checkConfigFields checks a configuration's fields with AWX's messages and
// fills their defaults. Unlike AWX, it refuses fields the type doesn't have.
func checkConfigFields(kind string, fields []configField, cfg map[string]any) (map[string]any, error) {
	known := map[string]bool{}
	for _, f := range fields {
		known[f.name] = true
	}
	for k := range cfg {
		if !known[k] {
			return nil, api.FieldError("notification_configuration", fmt.Sprintf("Unexpected field %q for %s notifications.", k, kind))
		}
	}
	out := map[string]any{}
	var missing []string
	for _, f := range fields {
		v, ok := cfg[f.name]
		if !ok || v == nil {
			switch {
			case f.def != nil:
				out[f.name] = f.def
			case !f.optional:
				missing = append(missing, "'"+f.name+"'")
			}
			continue
		}
		bad := false
		switch f.typ {
		case "string", "password":
			_, ok := v.(string)
			bad = !ok
		case "int":
			n, ok := num(v)
			bad = !ok || n != math.Trunc(n)
		case "bool":
			_, ok := v.(bool)
			bad = !ok
		case "list":
			l, ok := v.([]any)
			bad = !ok
			for _, x := range l {
				if _, ok := x.(string); !ok {
					bad = true
				}
			}
		}
		if bad {
			return nil, api.FieldError("notification_configuration", fmt.Sprintf("Configuration field '%s' incorrect type, expected %s.", f.name, f.typ))
		}
		out[f.name] = v
	}
	if len(missing) > 0 {
		return nil, api.FieldError("notification_configuration", fmt.Sprintf("Missing required fields for Notification Configuration: [%s].", strings.Join(missing, ", ")))
	}
	return out, nil
}

// sealSecret encrypts a configuration's secret field. The placeholder sent
// back keeps the stored value.
func sealSecret(c *Ctx, out, old map[string]any, key string) error {
	s, _ := out[key].(string)
	if s == "" {
		return nil
	}
	stored, _ := old[key].(string)
	enc, err := c.Seal(s, stored)
	if err != nil {
		return api.FieldError("notification_configuration", fmt.Sprintf("%s: %v", key, err))
	}
	out[key] = enc
	return nil
}

// openSecret decrypts a configuration's secret field.
func openSecret(app *api.App, cfg map[string]any, key string) (string, error) {
	s := str(cfg[key])
	if !crypto.IsEncrypted(s) {
		return s, nil
	}
	plain, err := app.Crypto.Decrypt(s)
	if err != nil {
		return "", fmt.Errorf("decrypting %s: %w", key, err)
	}
	return plain, nil
}

// validateWebhookConfig checks a webhook configuration and encrypts its password.
func validateWebhookConfig(c *Ctx, cfg map[string]any, old map[string]any) (map[string]any, error) {
	out := map[string]any{}
	for k, v := range cfg {
		typ, ok := webhookFields[k]
		if !ok {
			return nil, api.FieldError("notification_configuration", fmt.Sprintf("Unexpected field %q for webhook notifications.", k))
		}
		switch typ {
		case "string", "password":
			s, ok := v.(string)
			if !ok {
				return nil, api.FieldError("notification_configuration", fmt.Sprintf("%s must be a string.", k))
			}
			out[k] = s
		case "boolean":
			b, ok := v.(bool)
			if !ok {
				return nil, api.FieldError("notification_configuration", fmt.Sprintf("%s must be a boolean.", k))
			}
			out[k] = b
		case "object":
			m, ok := v.(map[string]any)
			if !ok {
				return nil, api.FieldError("notification_configuration", fmt.Sprintf("%s must be an object.", k))
			}
			for hk, hv := range m {
				if _, ok := hv.(string); !ok {
					return nil, api.FieldError("notification_configuration", fmt.Sprintf("Header %q must be a string.", hk))
				}
			}
			out[k] = m
		}
	}
	u, _ := out["url"].(string)
	pu, err := url.Parse(u)
	if u == "" || err != nil || (pu.Scheme != "http" && pu.Scheme != "https") || pu.Host == "" {
		return nil, api.FieldError("notification_configuration", "url must be an http(s) URL.")
	}
	m, _ := out["http_method"].(string)
	switch strings.ToUpper(m) {
	case "":
		out["http_method"] = "POST"
	case "POST", "PUT":
		out["http_method"] = strings.ToUpper(m)
	default:
		return nil, api.FieldError("notification_configuration", "http_method must be POST or PUT.")
	}
	if _, ok := out["headers"]; !ok {
		out["headers"] = map[string]any{}
	}
	if err := sealSecret(c, out, old, "password"); err != nil {
		return nil, err
	}
	return out, nil
}

// validateMessages checks custom messages as AWX does: templates must parse,
// subjects must be one line, and webhook bodies must render to JSON.
func validateMessages(v any, typ string) error {
	if v == nil {
		return nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		return api.FieldError("messages", "Expected a dict of messages.")
	}
	sample := sampleContext()
	for ev, raw := range m {
		if !contains(append(messageEvents, "workflow_approval"), ev) {
			return api.FieldError("messages", fmt.Sprintf("Unexpected message event %q.", ev))
		}
		if raw == nil {
			continue
		}
		entries := map[string]any{}
		msg, ok := raw.(map[string]any)
		if !ok {
			return api.FieldError("messages", fmt.Sprintf("Expected a dict for %s.", ev))
		}
		if ev == "workflow_approval" {
			for k, sub := range msg {
				entries[ev+"."+k] = sub
			}
		} else {
			entries[ev] = msg
		}
		for name, e := range entries {
			em, ok := e.(map[string]any)
			if !ok && e != nil {
				return api.FieldError("messages", fmt.Sprintf("Expected a dict for %s.", name))
			}
			for k, t := range em {
				s, ok := t.(string)
				if t != nil && !ok || (k != "message" && k != "body") {
					return api.FieldError("messages", fmt.Sprintf("Invalid entry %s.%s.", name, k))
				}
				if k == "message" && strings.Contains(s, "\n") {
					return api.FieldError("messages", fmt.Sprintf("Messages cannot contain newlines (found newline in %s event)", name))
				}
				out, err := tmpl.Render(s, sample)
				if err != nil {
					return api.FieldError("messages", fmt.Sprintf("Unable to render message for %s: %v", name, err))
				}
				if k == "body" && typ == "webhook" && strings.TrimSpace(s) != "" {
					var js any
					if err := json.Unmarshal([]byte(out), &js); err != nil {
						return api.FieldError("messages", fmt.Sprintf("Webhook body for %s should be valid JSON: %v", name, err))
					}
				}
			}
		}
	}
	return nil
}

func sampleContext() map[string]any {
	job := map[string]any{"id": float64(42), "name": "Example", "status": "successful", "type": "job", "summary_fields": map[string]any{}}
	return map[string]any{"job": job, "job_friendly_name": "Job", "url": "https://example.com/jobs/42", "job_metadata": `{"id": 42}`,
		"approval_status": "approved", "approval_node_name": "Approve", "workflow_url": "https://example.com/jobs/41", "median_elapsed": 12.5,
		"failure": map[string]any{"task": "Install packages", "play": "Web servers", "hosts": "web-01, web-02", "host_count": float64(2),
			"message": "No package matching 'httpd' is available", "path": "site.yml:12"}}
}

func registerNotifications() {
	nt := api.Register(&Resource{
		Name:         "notification_templates",
		Type:         "notification_template",
		Table:        "notification_templates",
		Verbose:      "Notification Template",
		Ordering:     "name",
		ContentType:  "notificationtemplate",
		OrgColumn:    "organization_id",
		FolderColumn: "folder_id",
		Versioned:    true,
		Managed:      true,
		Copyable:     true,
		Fields: []*Field{
			{Name: "organization", Type: api.TFK, Ref: "organizations", Required: true},
			{Name: "notification_type", Type: api.TChoice, Required: true, Choices: notificationTypeChoices},
			{Name: "notification_configuration", Type: api.TJSON, Default: map[string]any{}, Redact: RedactEncrypted},
			{Name: "messages", Type: api.TJSON, Nullable: true, Help: "Optional custom messages for notification template."},
			folderField(),
		},
		BeforeSave: func(c *Ctx, old, data Obj) error {
			typ := str(data["notification_type"])
			if typ == "" && old != nil {
				typ = str(old["notification_type"])
			}
			typeChanged := old != nil && data["notification_type"] != nil && typ != str(old["notification_type"])
			if msgs, given := data["messages"]; given || typeChanged {
				if !given {
					msgs = old["messages"]
				}
				if err := validateMessages(msgs, typ); err != nil {
					return err
				}
			}
			cfg, given := data["notification_configuration"]
			if !given && old != nil && !typeChanged {
				return nil
			}
			if !given {
				cfg = old["notification_configuration"]
			}
			m, _ := cfg.(map[string]any)
			var oldCfg map[string]any
			if old != nil {
				oldCfg, _ = old["notification_configuration"].(map[string]any)
			}
			out, err := validateNotificationConfig(c, typ, m, oldCfg)
			if err != nil {
				return err
			}
			data["notification_configuration"] = out
			return nil
		},
		Serialize: func(c *Ctx, o Obj) {
			if cfg, ok := o["notification_configuration"].(map[string]any); ok {
				key := notificationSecrets[str(o["notification_type"])]
				if p, _ := cfg[key].(string); p != "" {
					cfg[key] = crypto.Placeholder
				}
			}
		},
		Summary: func(c *Ctx, objs []Obj) error {
			for _, o := range objs {
				recent := []Obj{}
				rows, err := c.DB().Query(c, `SELECT id, status, created, error FROM notifications WHERE notification_template_id = $1 ORDER BY id DESC LIMIT 5`, o["id"])
				if err != nil {
					return err
				}
				for rows.Next() {
					var id int64
					var status, errText string
					var created time.Time
					rows.Scan(&id, &status, &created, &errText)
					recent = append(recent, Obj{"id": id, "status": status, "created": api.FormatTime(created), "error": errText})
				}
				rows.Close()
				o["summary_fields"].(Obj)["recent_notifications"] = recent
				failing, err := failingSummary(c, o["id"])
				if err != nil {
					return err
				}
				o["summary_fields"].(Obj)["failing"] = failing
			}
			return nil
		},
	})
	nt.SubLists = append(nt.SubLists, readOnlyChildSub("notifications", "notifications", "notification_template_id"))
	nt.Actions = append(nt.Actions, &api.Action{Name: "test", Methods: []string{"POST"}, Perm: "change", Handler: func(c *Ctx, w http.ResponseWriter, r *http.Request, obj Obj) {
		id, _ := api.ID(obj["id"])
		base := c.App.Cfg.BaseURL
		subject := fmt.Sprintf("Tower Notification Test %d %s", id, base)
		var body any = Obj{"body": fmt.Sprintf("Ansible Tower Test Notification %d %s", id, base)}
		if str(obj["notification_type"]) == "email" {
			body = fmt.Sprintf(emailTestBody, id, base)
		}
		nid, err := createNotification(c, c.App.DB, id, nil, subject, body)
		if err != nil {
			api.WriteError(w, err)
			return
		}
		go deliver(context.Background(), c.App, nid)
		api.WriteJSON(w, 202, Obj{"notification": nid})
	}})
	// used_by (awxnext): the objects this notification is attached to, and for
	// which events, among those the user can see.
	nt.Actions = append(nt.Actions, &api.Action{Name: "used_by", Methods: []string{"GET"}, Handler: func(c *Ctx, w http.ResponseWriter, r *http.Request, obj Obj) {
		id, _ := api.ID(obj["id"])
		rows, err := c.DB().Query(c, `SELECT content_type, object_id, array_agg(event ORDER BY event) FROM notification_template_links
			WHERE notification_template_id = $1 GROUP BY 1, 2 ORDER BY 1, 2`, id)
		if err != nil {
			api.WriteError(w, err)
			return
		}
		type link struct {
			ct     string
			id     int64
			events []string
		}
		var links []link
		for rows.Next() {
			var l link
			if err := rows.Scan(&l.ct, &l.id, &l.events); err == nil {
				links = append(links, l)
			}
		}
		rows.Close()
		out := []Obj{}
		for _, l := range links {
			res := api.Lookup(notifiedResources[l.ct])
			if res == nil {
				continue
			}
			if ok, _ := api.CanView(c, res, l.id); !ok {
				continue
			}
			o, err := api.Get(c, res, l.id)
			if err != nil {
				continue
			}
			item := Obj{"type": res.Type, "id": l.id, "name": o["name"], "events": l.events}
			if inv, ok := o["inventory"]; ok {
				item["inventory"] = inv
			}
			out = append(out, item)
		}
		api.WriteJSON(w, 200, Obj{"count": len(out), "results": out})
	}})

	notifView := api.Lookup("notification_templates")
	api.Register(&Resource{
		Name:         "notifications",
		Type:         "notification",
		Table:        "notifications",
		Verbose:      "Notification",
		Ordering:     "-id",
		NoName:       true,
		ReadOnly:     true,
		NoActivity:   true,
		SearchFields: []string{"subject"},
		Fields: []*Field{
			{Name: "notification_template", Type: api.TFK, Ref: "notification_templates", ReadOnly: true},
			{Name: "error", Type: api.TText, ReadOnly: true},
			{Name: "status", Type: api.TChoice, ReadOnly: true, Choices: labelled("pending", "Pending", "successful", "Successful", "failed", "Failed")},
			{Name: "notifications_sent", Type: api.TInt, ReadOnly: true},
			{Name: "notification_type", Type: api.TChoice, ReadOnly: true, Choices: notificationTypeChoices},
			{Name: "recipients", Type: api.TText, ReadOnly: true},
			{Name: "subject", Type: api.TText, ReadOnly: true},
			{Name: "body", Type: api.TJSON, ReadOnly: true},
			{Name: "event", Type: api.TText, ReadOnly: true, Help: "The job event this notification was sent for (awxnext): started, success, error, first_error, recovered or slow."},
			{Name: "attempts", Type: api.TInt, ReadOnly: true, Help: "How many times awxnext tried to send it (awxnext)."},
		},
		View: func(c *Ctx, arg ArgFunc) string {
			if c.User.Superuser || c.User.Auditor {
				return "TRUE"
			}
			return "t.notification_template_id IN (SELECT t.id FROM notification_templates t WHERE " + viewOf(c, notifView, arg) + ")"
		},
	})
	// resend (awxnext): a failed notification, sent again as a new one by
	// those who may change its template.
	notifications := api.Lookup("notifications")
	notifications.Actions = append(notifications.Actions, &api.Action{Name: "resend", Methods: []string{"POST"}, Handler: func(c *Ctx, w http.ResponseWriter, r *http.Request, obj Obj) {
		if err := api.RequirePermID(c, "id", "notification_templates", obj["notification_template"], "change"); err != nil {
			api.WriteError(w, err)
			return
		}
		if str(obj["status"]) != "failed" {
			api.WriteJSON(w, 400, Obj{"detail": "Only a failed notification can be sent again."})
			return
		}
		id, _ := api.ID(obj["id"])
		nid, err := resendNotification(c, c.App.DB, id)
		if err != nil {
			api.WriteError(w, err)
			return
		}
		go deliver(context.Background(), c.App, nid)
		api.WriteJSON(w, 202, Obj{"notification": nid})
	}})

	// Attaching a template to an object needs change on both.
	for _, res := range api.Resources() {
		for _, s := range res.SubLists {
			if strings.HasPrefix(s.Name, "notification_templates_") && s.Associate != nil && s.CanAttach == nil {
				s.CanAttach = func(c *Ctx, parent Obj, child int64) error {
					return api.RequirePermID(c, "id", "notification_templates", child, "change")
				}
			}
		}
	}
}

// createNotification records a pending notification.
func createNotification(ctx context.Context, db api.DBTX, ntID int64, jobID *int64, subject string, body any) (int64, error) {
	return createJobNotification(ctx, db, ntID, jobID, "", subject, body)
}

// createJobNotification records a pending notification of a job's event.
func createJobNotification(ctx context.Context, db api.DBTX, ntID int64, jobID *int64, event, subject string, body any) (int64, error) {
	var typ string
	var cfg map[string]any
	if err := db.QueryRow(ctx, "SELECT notification_type, notification_configuration FROM notification_templates WHERE id = $1", ntID).Scan(&typ, &cfg); err != nil {
		return 0, err
	}
	recipients := str(cfg["url"])
	switch typ {
	case "email":
		recipients = listRecipients(cfg, "recipients")
	case "slack":
		recipients = listRecipients(cfg, "channels")
	case "teams":
		card, _ := body.(teamsCard)
		recipients, body = "", teamsMessage(subject, card)
	}
	b, _ := json.Marshal(body)
	var id int64
	err := db.QueryRow(ctx, `INSERT INTO notifications (notification_template_id, unified_job_id, notification_type, recipients, subject, body, event)
		VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id`, ntID, jobID, typ, recipients, subject, string(b), event).Scan(&id)
	return id, err
}

func sendWebhook(ctx context.Context, app *api.App, cfg map[string]any, body []byte) error {
	method := str(cfg["http_method"])
	if method == "" {
		method = "POST"
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, str(cfg["url"]), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", api.ProductName+"/"+api.ProductVersion)
	if h, ok := cfg["headers"].(map[string]any); ok {
		for k, v := range h {
			req.Header.Set(k, str(v))
		}
	}
	if user := str(cfg["username"]); user != "" || str(cfg["password"]) != "" {
		pw := str(cfg["password"])
		if crypto.IsEncrypted(pw) {
			if pw, err = app.Crypto.Decrypt(pw); err != nil {
				return fmt.Errorf("decrypting password: %w", err)
			}
		}
		req.SetBasicAuth(user, pw)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if boolv(cfg["disable_ssl_verification"]) {
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // explicitly requested by the template
	}
	resp, err := (&http.Client{Transport: transport}).Do(req)
	if err != nil {
		return retryNetwork(fmt.Errorf("Error sending notification webhook: %w", err))
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return retryStatus(fmt.Errorf("Error sending notification webhook: %s", resp.Status), resp)
	}
	return nil
}

// jobContentTypes lists the objects whose notification templates apply to a job.
func jobNotificationTargets(ctx context.Context, db api.DBTX, row jobs.Row) [][2]any {
	var out [][2]any
	ujt := row.Int("unified_job_template_id")
	var ujtType string
	if ujt != 0 {
		db.QueryRow(ctx, "SELECT type FROM unified_job_templates WHERE id = $1", ujt).Scan(&ujtType)
	}
	ct := map[string]string{"job_template": "jobtemplate", "project": "project", "inventory_source": "inventorysource",
		"system_job_template": "systemjobtemplate", "workflow_job_template": "workflowjobtemplate", "collection_remote": "collectionremote"}[ujtType]
	if ct != "" {
		out = append(out, [2]any{ct, ujt})
	}
	if row.Str("type") == "job" && row.Int("project_id") != 0 {
		out = append(out, [2]any{"project", row.Int("project_id")})
	}
	var org int64
	switch row.Str("type") {
	case "inventory_update", "ad_hoc_command":
		db.QueryRow(ctx, "SELECT coalesce(organization_id, 0) FROM inventories WHERE id = $1", row.Int("inventory_id")).Scan(&org)
	case "system_job":
	default:
		org = row.Int("organization_id")
	}
	if org != 0 {
		out = append(out, [2]any{"organization", org})
	}
	return out
}

var friendlyNames = map[string]string{"job": "Job", "project_update": "Project Update", "inventory_update": "Inventory Update",
	"ad_hoc_command": "AdHoc Command", "system_job": "Management Job", "workflow_job": "Workflow Job", "collection_sync": "Collection Sync"}

// JobUIURL is the UI address of a job's output.
func JobUIURL(app *api.App, id int64) string {
	return strings.TrimRight(app.Cfg.BaseURL, "/") + fmt.Sprintf("/jobs/%d", id)
}

// notificationContext builds the template context for a job.
func notificationContext(c *Ctx, row jobs.Row) (map[string]any, map[string]any) {
	typ := row.Str("type")
	id := row.ID()
	job := map[string]any{}
	if res := api.LookupType(typ); res != nil {
		if obj, err := api.Get(c, res, id); err == nil {
			if out, err := api.SerializeOne(c, res, obj); err == nil {
				b, _ := json.Marshal(out)
				json.Unmarshal(b, &job)
			}
		}
	}
	for _, k := range []string{"job_env", "job_args", "job_cwd", "related", "result_traceback"} {
		delete(job, k)
	}
	if sf, ok := job["summary_fields"].(map[string]any); ok {
		delete(sf, "user_capabilities")
	}
	url := JobUIURL(c.App, id)
	meta := map[string]any{"id": id, "name": row.Str("name"), "url": url, "status": row.Str("status"),
		"started": job["started"], "finished": job["finished"], "traceback": row.Str("result_traceback"), "friendly_name": friendlyNames[typ]}
	if sf, ok := job["summary_fields"].(map[string]any); ok {
		if cb, ok := sf["created_by"].(map[string]any); ok {
			meta["created_by"] = cb["username"]
		}
		for _, k := range []string{"inventory", "project"} {
			if o, ok := sf[k].(map[string]any); ok {
				meta[k] = o["name"]
			}
		}
	}
	if typ == "job" {
		meta["playbook"], meta["limit"], meta["extra_vars"] = row.Str("playbook"), row.Str("limit"), maskSurveyPasswords(row.Str("extra_vars"))
		hosts := map[string]any{}
		rows, err := c.DB().Query(c, `SELECT host_name, failed, changed, dark, failures, ok, processed, skipped, rescued, ignored
			FROM job_host_summaries WHERE job_id = $1`, id)
		if err == nil {
			for rows.Next() {
				var name string
				var failed bool
				var changed, dark, failures, ok, processed, skipped, rescued, ignored int
				rows.Scan(&name, &failed, &changed, &dark, &failures, &ok, &processed, &skipped, &rescued, &ignored)
				hosts[name] = map[string]any{"failed": failed, "changed": changed, "dark": dark, "failures": failures, "ok": ok,
					"processed": processed, "skipped": skipped, "rescued": rescued, "ignored": ignored}
			}
			rows.Close()
		}
		meta["hosts"] = hosts
	}
	metaJSON, _ := json.MarshalIndent(meta, "", "    ")
	return map[string]any{"job": job, "job_friendly_name": friendlyNames[typ], "url": url, "job_metadata": string(metaJSON)}, meta
}

var approvalMessages = map[string]string{
	"running":   `The approval node "{{ approval_node_name }}" needs review. This node can be viewed at: {{ workflow_url }}`,
	"approved":  `The approval node "{{ approval_node_name }}" was approved. {{ workflow_url }}`,
	"denied":    `The approval node "{{ approval_node_name }}" was denied. {{ workflow_url }}`,
	"timed_out": `The approval node "{{ approval_node_name }}" has timed out. {{ workflow_url }}`,
}

// notifyApproval sends "approvals" notifications of the workflow (and its
// organization) for an approval reaching status running, approved, denied or timed_out.
// An event rule's approval notifies its organization's.
func notifyApproval(c *Ctx, approvalID int64, status string) {
	var wfJob, wfjt, org, request int64
	var name, wfName string
	if err := c.App.DB.QueryRow(c, `SELECT coalesce(w.id, 0), coalesce(w.unified_job_template_id, 0), coalesce(w.organization_id, r.organization_id, q.organization_id, 0), a.name, coalesce(q.id, 0), coalesce(w.name, '')
		FROM unified_jobs a LEFT JOIN workflow_job_nodes n ON n.job_id = a.id LEFT JOIN unified_jobs w ON w.id = n.workflow_job_id
		LEFT JOIN event_rules r ON r.id = a.event_rule_id LEFT JOIN catalog_requests q ON q.id = a.catalog_request_id
		WHERE a.id = $1 AND (w.id IS NOT NULL OR r.id IS NOT NULL OR q.id IS NOT NULL)`, approvalID).
		Scan(&wfJob, &wfjt, &org, &name, &request, &wfName); err != nil {
		return
	}
	rows, err := c.App.DB.Query(c, `SELECT DISTINCT notification_template_id FROM notification_template_links WHERE event = 'approvals' AND
		((content_type = 'workflowjobtemplate' AND object_id = $1) OR (content_type = 'organization' AND object_id = $2)) ORDER BY 1`, wfjt, org)
	if err != nil {
		return
	}
	var ids []int64
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		ids = append(ids, id)
	}
	rows.Close()
	workflowURL := JobUIURL(c.App, wfJob)
	switch {
	case request != 0:
		workflowURL = portalApprovalURL(c.App, approvalID)
	case wfJob == 0:
		workflowURL = approvalsURL(c.App)
	}
	meta, _ := json.MarshalIndent(map[string]any{"id": approvalID, "name": name, "url": workflowURL, "status": status,
		"friendly_name": "Workflow Approval", "workflow_job": wfJob}, "", "    ")
	tctx := map[string]any{"approval_status": status, "approval_node_name": name, "workflow_url": workflowURL,
		"job": map[string]any{"id": approvalID, "name": name, "status": status, "type": "workflow_approval"}, "job_friendly_name": "Workflow Approval",
		"url": workflowURL, "job_metadata": string(meta)}
	for _, ntID := range ids {
		var typ string
		var messages map[string]any
		c.App.DB.QueryRow(c, "SELECT notification_type, messages FROM notification_templates WHERE id = $1", ntID).Scan(&typ, &messages)
		subjectT, bodyT := approvalMessages[status], ""
		if typ == "email" {
			bodyT = approvalEmailBodies[status]
		}
		if wa, ok := messages["workflow_approval"].(map[string]any); ok {
			if msg, ok := wa[status].(map[string]any); ok {
				if s := str(msg["message"]); s != "" {
					subjectT = s
				}
				if b := str(msg["body"]); b != "" {
					bodyT = b
				}
			}
		}
		subject, err := tmpl.Render(subjectT, tctx)
		if err != nil {
			subject = "Unable to render message: " + err.Error()
		}
		var body any = map[string]any{"body": subject, "approval_status": status, "approval_node_name": name, "workflow_url": workflowURL, "id": approvalID}
		if typ == "email" {
			body = renderEmailBody(bodyT, tctx)
		} else if typ == "slack" {
			body = ""
		} else if typ == "teams" {
			link := workflowURL
			if status == "running" && request == 0 {
				link = approvalsURL(c.App)
			}
			body = teamsApprovalCard(name, status, wfName, link)
		} else if strings.TrimSpace(bodyT) != "" {
			var parsed any
			rendered, err := tmpl.Render(bodyT, tctx)
			if err == nil {
				err = json.Unmarshal([]byte(rendered), &parsed)
			}
			if err == nil {
				body = parsed
			}
		}
		id := approvalID
		nid, err := createNotification(c, c.App.DB, ntID, &id, subject, body)
		if err != nil {
			continue
		}
		go deliver(context.Background(), c.App, nid)
	}
}

// linkedNotifications are the notification templates attached to any of the
// targets for any of the events, each once.
func linkedNotifications(ctx context.Context, db api.DBTX, targets [][2]any, events ...string) []int64 {
	seen := map[int64]bool{}
	var ids []int64
	for _, t := range targets {
		rows, err := db.Query(ctx, `SELECT notification_template_id FROM notification_template_links
			WHERE content_type = $1 AND object_id = $2 AND event = ANY($3) ORDER BY notification_template_id`, t[0], t[1], events)
		if err != nil {
			return nil
		}
		for rows.Next() {
			var id int64
			rows.Scan(&id)
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
		rows.Close()
	}
	return ids
}

// notifyJob sends a job's notifications for an event. extra adds to the
// messages' context.
func notifyJob(ctx context.Context, m *jobs.Manager, row jobs.Row, event string, extra map[string]any) {
	sendJobNotifications(ctx, m, row, event, extra, linkedNotifications(ctx, m.DB(), jobNotificationTargets(ctx, m.DB(), row), event))
}

// sendJobNotifications sends a job's event with these notification
// templates.
func sendJobNotifications(ctx context.Context, m *jobs.Manager, row jobs.Row, event string, extra map[string]any, ids []int64) {
	if len(ids) == 0 {
		return
	}
	c := &api.Ctx{Context: ctx, App: m.App, User: rbac.System(), Extra: map[string]any{}}
	tctx, meta := notificationContext(c, row)
	failure := emptyFailure()
	if event != "started" {
		failure = jobFailure(ctx, m.DB(), row)
	}
	tctx["failure"] = failure
	for k, v := range extra {
		tctx[k] = v
	}
	jobID := row.ID()
	for _, ntID := range ids {
		var typ string
		var messages map[string]any
		m.DB().QueryRow(ctx, "SELECT notification_type, messages FROM notification_templates WHERE id = $1", ntID).Scan(&typ, &messages)
		subjectT, bodyT := defaultMessage, ""
		if s, ok := changeMessages[event]; ok {
			subjectT = s
		}
		if typ == "email" {
			bodyT = emailDefaultBody
		}
		if msg, ok := messages[event].(map[string]any); ok {
			if s := str(msg["message"]); s != "" {
				subjectT = s
			}
			if b := str(msg["body"]); b != "" {
				bodyT = b
			}
		}
		subject, err := tmpl.Render(subjectT, tctx)
		if err != nil {
			subject = "Unable to render message: " + err.Error()
		}
		var body any = meta
		if typ == "email" {
			body = renderEmailBody(bodyT, tctx)
		} else if typ == "slack" {
			body = ""
		} else if typ == "teams" {
			job, _ := tctx["job"].(map[string]any)
			card := teamsJobCard(job, meta)
			card.facts = append(card.facts, failureFacts(failure)...)
			if median, ok := extra["median_elapsed"].(float64); ok {
				card.color = "Warning"
				card.facts = append(card.facts, [2]string{"Median", teamsDuration(median)})
			}
			body = card
		} else if strings.TrimSpace(bodyT) != "" {
			rendered, err := tmpl.Render(bodyT, tctx)
			var parsed any
			if err == nil {
				err = json.Unmarshal([]byte(rendered), &parsed)
			}
			if err != nil {
				body = map[string]any{"error": "Unable to render webhook body: " + err.Error()}
			} else {
				body = parsed
			}
		}
		nid, err := createJobNotification(ctx, m.DB(), ntID, &jobID, event, subject, body)
		if err != nil {
			slog.Error("creating notification", "template", ntID, "err", err)
			continue
		}
		go deliver(context.Background(), m.App, nid)
	}
}

// JobStartedNotifications and JobFinishedNotifications are manager hooks.
func JobStartedNotifications(ctx context.Context, m *jobs.Manager, row jobs.Row) {
	notifyJob(ctx, m, row, "started", nil)
}

// JobFinishedNotifications sends the change events before AWX's event, so
// that once a run's success or error notification exists, they do too.
func JobFinishedNotifications(ctx context.Context, m *jobs.Manager, row jobs.Row) {
	event := "error"
	if row.Str("status") == "successful" {
		event = "success"
	}
	notifyChanges(ctx, m, row)
	notifyJob(ctx, m, row, event, nil)
	closeSlackThreads(ctx, m, row)
}

// renderEmailBody renders an email body template; a template that fails to
// render sends its error instead, as a subject does.
func renderEmailBody(src string, tctx map[string]any) string {
	out, err := tmpl.Render(src, tctx)
	if err != nil {
		return "Unable to render message: " + err.Error()
	}
	return out
}
