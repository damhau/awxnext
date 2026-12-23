package resources

import (
	"fmt"
	"strings"

	"github.com/damhau/awxnext/internal/api"
	"github.com/damhau/awxnext/internal/auth"
	"github.com/damhau/awxnext/internal/crypto"
)

// userVisible: superusers/auditors see everyone; others see themselves and users sharing an organization or team.
func userVisible(c *Ctx, arg ArgFunc) string {
	if c.User.Superuser || c.User.Auditor || orgAdminsSeeAll(c) {
		return "TRUE"
	}
	me := arg(c.User.UserID)
	tm := arg(teams(c))
	return fmt.Sprintf(`t.id = %[1]s OR EXISTS (
		SELECT 1 FROM role_assignments a1 WHERE a1.user_id = t.id AND (
			(a1.content_type = 'organization' AND a1.object_id IN (
				SELECT ra.object_id FROM role_assignments ra WHERE (ra.user_id = %[1]s OR ra.team_id = ANY(%[2]s)) AND ra.content_type = 'organization'
				UNION SELECT tt.organization_id FROM teams tt WHERE tt.id = ANY(%[2]s)))
			OR (a1.content_type = 'team' AND a1.object_id = ANY(%[2]s))))`, me, tm)
}

// canManageUser is AWX's UserAccess.can_admin: superusers manage everyone;
// an organization admin, the users of their organizations whose every role is
// inside one. A superuser, a system auditor or the holder of a global role
// answers to superusers only. Personal credentials, in no organization, don't
// count: as in AWX, having one doesn't put a user out of their admin's reach.
func canManageUser(c *Ctx, target Obj) (bool, error) {
	if c.User.Superuser {
		return true, nil
	}
	if boolv(target["is_superuser"]) || boolv(target["is_system_auditor"]) {
		return false, nil
	}
	id, _ := api.ID(target["id"])
	var orgOf strings.Builder
	seen := map[string]bool{}
	for _, r := range api.Resources() {
		if r.ContentType != "" && r.OrgColumn != "" && !seen[r.ContentType] {
			seen[r.ContentType] = true
			fmt.Fprintf(&orgOf, " WHEN '%s' THEN (SELECT o.%s FROM %s o WHERE o.id = held.object_id)", r.ContentType, r.OrgColumn, r.Table)
		}
	}
	var ok bool
	err := c.App.DB.QueryRow(c, `WITH mine AS (
			SELECT ra.object_id FROM role_assignments ra JOIN role_definitions rd ON rd.id = ra.role_definition_id
			WHERE (ra.user_id = $2 OR ra.team_id = ANY($3)) AND ra.content_type = 'organization' AND 'change_organization' = ANY(rd.permissions)),
		theirs AS (
			SELECT held.content_type, CASE held.content_type`+orgOf.String()+` END AS org
			FROM role_assignments held WHERE held.user_id = $1)
		SELECT EXISTS (SELECT 1 FROM theirs WHERE content_type = 'organization' AND org IN (SELECT object_id FROM mine))
			AND NOT EXISTS (SELECT 1 FROM theirs WHERE NOT coalesce(org IN (SELECT object_id FROM mine), content_type = 'credential', false))`,
		id, c.User.UserID, teams(c)).Scan(&ok)
	return ok, err
}

func registerUsers() {
	api.Register(&Resource{
		Name:         "users",
		Type:         "user",
		Table:        "users",
		Verbose:      "User",
		NoName:       true,
		SearchFields: []string{"username", "first_name", "last_name", "email"},
		Ordering:     "username",
		Fields: []*Field{
			{Name: "username", Type: api.TString, Required: true, MaxLength: 150, Help: "Required. 150 characters or fewer. Letters, digits and @/./+/-/_ only."},
			{Name: "first_name", Type: api.TString, Default: "", MaxLength: 150},
			{Name: "last_name", Type: api.TString, Default: "", MaxLength: 150},
			{Name: "email", Type: api.TString, Default: "", MaxLength: 254, Label: "Email address"},
			{Name: "is_superuser", Type: api.TBool, Default: false, Label: "Superuser status", Help: "Designates that this user has all permissions without explicitly assigning them."},
			{Name: "is_system_auditor", Type: api.TBool, Default: false},
			{Name: "password", Type: api.TString, WriteOnly: true, Default: "", Help: "Field used to change the password.", Validate: func(c *Ctx, v any, data Obj) error {
				// AWX's LOCAL_PASSWORD_MIN_* rules; "$encrypted$" keeps the password.
				if s := str(v); s != "" && s != crypto.Placeholder {
					return auth.PasswordPolicy(func(k string) int { return c.App.Settings.Int(c, k) }, s)
				}
				return nil
			}},
			{Name: "is_active", Type: api.TBool, Default: true, Help: "Inactive users cannot sign in."},
			{Name: "ldap_dn", Column: "external_id", Type: api.TString, ReadOnly: true, Help: "The DN of an LDAP user."},
			{Name: "external_source", Type: api.TString, ReadOnly: true, Help: "The identity provider the user signs in with (oidc), empty for local accounts."},
			{Name: "last_login", Type: api.TDateTime, ReadOnly: true, Nullable: true},
		},
		View: userVisible,
		// As AWX's UserPermission: superusers create users here; organization
		// admins create them through organizations/N/users/, where they join
		// the organization they administer.
		CanPostList: func(c *Ctx, data Obj) error {
			if !c.User.Superuser {
				return api.ErrForbidden
			}
			return nil
		},
		CanAdd: func(c *Ctx, data Obj) error {
			if boolv(data["is_superuser"]) || boolv(data["is_system_auditor"]) {
				if !c.User.Superuser {
					return api.ErrForbidden
				}
			}
			if err := manageOrgAuth(c); err != nil {
				return err
			}
			ok, err := isOrgAdminOfAny(c)
			if err != nil {
				return err
			}
			if !ok {
				return api.ErrForbidden
			}
			return nil
		},
		CanChange: func(c *Ctx, old, data Obj) error {
			for _, f := range []string{"is_superuser", "is_system_auditor"} {
				if data[f] != old[f] && !c.User.Superuser {
					return api.Detail(403, "Only superusers may change "+f+".")
				}
			}
			id, _ := api.ID(old["id"])
			if id == c.User.UserID {
				return nil
			}
			if err := manageOrgAuth(c); err != nil {
				return err
			}
			ok, err := canManageUser(c, old)
			if err != nil {
				return err
			}
			if !ok {
				return api.ErrForbidden
			}
			return nil
		},
		CanDelete: func(c *Ctx, obj Obj) error {
			id, _ := api.ID(obj["id"])
			if id == c.User.UserID {
				return api.Detail(403, "Cannot delete yourself.")
			}
			if err := manageOrgAuth(c); err != nil {
				return err
			}
			ok, err := canManageUser(c, obj)
			if err != nil {
				return err
			}
			if !ok {
				return api.ErrForbidden
			}
			return nil
		},
		BeforeSave: func(c *Ctx, old, data Obj) error {
			if old != nil && str(old["external_source"]) != "" {
				// As in AWX, external accounts keep no password.
				delete(data, "password")
				if err := ldapManaged(c, old, data); err != nil {
					return err
				}
			}
			if pw, ok := data["password"]; ok {
				s := str(pw)
				// "$encrypted$" is what reads return: sending it back keeps the password.
				if s == "" || s == crypto.Placeholder {
					delete(data, "password")
					return nil
				}
				h, err := auth.HashPassword(s)
				if err != nil {
					return err
				}
				data["password"] = h
			}
			return nil
		},
		AfterUpdate: func(c *Ctx, old, obj Obj) error {
			if old["password"] == obj["password"] {
				return nil
			}
			id, _ := api.ID(obj["id"])
			return auth.EndOtherSessions(c, id)
		},
		Serialize: func(c *Ctx, o Obj) {
			o["password"] = "$encrypted$"
			o["external_account"] = nil
			o["auth"] = []any{}
			uid := str(o["ldap_dn"]) // external_id
			if str(o["external_source"]) != "ldap" {
				o["ldap_dn"] = ""
			}
			switch src := str(o["external_source"]); src {
			case "":
			case "ldap":
				o["external_account"] = "ldap"
			case "saml":
				// AWX's SAML users are enterprise users, with their social auth.
				o["external_account"] = "enterprise"
				o["auth"] = []any{Obj{"provider": "saml", "uid": uid}}
			case "oidc":
				o["external_account"] = "social"
				o["auth"] = []any{Obj{"provider": src}}
			default:
				// python-social-auth's backends: GitHub's, Google, Azure AD.
				o["external_account"] = "social"
				o["auth"] = []any{Obj{"provider": src, "uid": uid}}
			}
		},
		Capabilities: func(c *Ctx, obj Obj, p map[string]bool) map[string]bool {
			id, _ := api.ID(obj["id"])
			ok, _ := canManageUser(c, obj)
			return map[string]bool{"edit": ok || id == c.User.UserID, "delete": ok && id != c.User.UserID}
		},
		SubLists: []*SubList{
			{
				Name:   "teams",
				Target: "teams",
				Filter: func(arg ArgFunc, uid int64) string {
					return fmt.Sprintf(`t.id IN (SELECT ra.object_id FROM role_assignments ra JOIN role_definitions rd ON rd.id = ra.role_definition_id
						WHERE ra.user_id = %s AND ra.content_type = 'team' AND 'member_team' = ANY(rd.permissions))`, arg(uid))
				},
				ReadOnly: true,
			},
			{
				Name:   "organizations",
				Target: "organizations",
				Filter: func(arg ArgFunc, uid int64) string {
					return fmt.Sprintf(`t.id IN (SELECT ra.object_id FROM role_assignments ra JOIN role_definitions rd ON rd.id = ra.role_definition_id
						WHERE ra.user_id = %s AND ra.content_type = 'organization' AND rd.name = 'Organization Member')`, arg(uid))
				},
				ReadOnly: true,
			},
			{
				Name:   "admin_of_organizations",
				Target: "organizations",
				Filter: func(arg ArgFunc, uid int64) string {
					return fmt.Sprintf(`t.id IN (SELECT ra.object_id FROM role_assignments ra JOIN role_definitions rd ON rd.id = ra.role_definition_id
						WHERE ra.user_id = %s AND ra.content_type = 'organization' AND rd.name = 'Organization Admin')`, arg(uid))
				},
				ReadOnly: true,
			},
			{
				Name:   "credentials",
				Target: "credentials",
				Filter: func(arg ArgFunc, uid int64) string {
					return fmt.Sprintf(`t.id IN (SELECT ra.object_id FROM role_assignments ra JOIN role_definitions rd ON rd.id = ra.role_definition_id
						WHERE ra.user_id = %s AND ra.content_type = 'credential' AND rd.name = 'Credential Admin')`, arg(uid))
				},
				ReadOnly: true,
			},
		},
	})
}

// ldapManaged refuses changes to the fields LDAP sets for its users: the
// username, the default server's attribute map and its superuser flag, as
// AWX's user serializer does while LDAP is configured.
func ldapManaged(c *Ctx, old, data Obj) error {
	if str(old["external_source"]) != "ldap" || strings.TrimSpace(c.App.Settings.String(c, "AUTH_LDAP_SERVER_URI")) == "" {
		return nil
	}
	managed := map[string]bool{"username": true}
	if m, ok := c.App.Settings.Get(c, "AUTH_LDAP_USER_ATTR_MAP").(map[string]any); ok {
		for k := range m {
			managed[k] = true
		}
	}
	if m, ok := c.App.Settings.Get(c, "AUTH_LDAP_USER_FLAGS_BY_GROUP").(map[string]any); ok {
		for k := range m {
			managed[k] = true
		}
	}
	for _, f := range []string{"username", "first_name", "last_name", "email", "is_superuser"} {
		if v, ok := data[f]; ok && managed[f] && fmt.Sprint(v) != fmt.Sprint(old[f]) {
			return api.FieldError(f, fmt.Sprintf("Unable to change %s on user managed by LDAP.", f))
		}
	}
	return nil
}
