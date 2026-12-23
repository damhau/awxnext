package settings

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"

	"github.com/damhau/awxnext/internal/netguard"
)

func init() {
	for _, d := range []*Def{
		// system
		{Key: "TOWER_URL_BASE", Category: "system", Type: "string", Default: "", Label: "Base URL of the service", Help: "Used by services like notifications to render a valid URL to the service."},
		{Key: "ACTIVITY_STREAM_ENABLED", Category: "system", Type: "boolean", Default: true, Label: "Enable Activity Stream", Help: "Record who changed which object, role and setting. Version history is recorded either way."},
		{Key: "ACTIVITY_STREAM_ENABLED_FOR_INVENTORY_SYNC", Category: "system", Type: "boolean", Default: false, Label: "Enable Activity Stream for Inventory Sync", Help: "Also record the hosts and groups inventory syncs add and remove. Off by default: a sync can touch thousands of hosts."},
		{Key: "ORG_ADMINS_CAN_SEE_ALL_USERS", Category: "system", Type: "boolean", Default: true, Label: "All Users Visible to Organization Admins", Help: "On: organization admins see every user and team. Off: only those of their organizations."},
		{Key: "MANAGE_ORGANIZATION_AUTH", Category: "system", Type: "boolean", Default: true, Label: "Organization Admins Can Manage Users and Teams", Help: "Off: only superusers create, change and delete users and teams and change organization and team roles, for example when an identity provider owns membership."},
		{Key: "DEFAULT_EXECUTION_ENVIRONMENT", Nullable: true, Category: "system", Type: "field", Default: nil, Label: "Global default execution environment", Help: "The execution environment of jobs whose template, project and organization set none. Empty: the first managed execution environment."},
		{Key: "INSTALL_UUID", Category: "system", Type: "string", Default: "", ReadOnly: true, Public: true, Help: "This installation's identifier, made when it first starts. Shipped logs, backups and job event archives carry it."},
		{Key: "CUSTOM_VENV_PATHS", Category: "system", Type: "list", Default: []any{}, CompatOnly: true, Help: "No effect in awxnext: custom virtual environments are replaced by execution environments."},
		{Key: "REMOTE_HOST_HEADERS", Category: "system", Type: "list", Default: []any{"REMOTE_ADDR", "REMOTE_HOST"}, Help: "Where a provisioning callback finds the calling host's address or name: REMOTE_ADDR is the connection's address, HTTP_<NAME> a request header, such as HTTP_X_FORWARDED_FOR behind a reverse proxy."},
		{Key: "PROXY_IP_ALLOWED_LIST", Category: "system", Type: "list", Default: []any{}, Help: "The IP addresses of the proxies whose HTTP_ headers in REMOTE_HOST_HEADERS are trusted. Empty: any client's headers are trusted."},
		{Key: "EVENT_STREAM_TRUSTED_PROXIES", Category: "system", Type: "list", Default: []any{}, Validate: networks, Label: "Proxies trusted to pass client certificates",
			Help: "The addresses of the proxies in front of awxnext that check event stream senders' client certificates and pass them on in EVENT_STREAM_CLIENT_CERT_HEADER. One per entry: an address (10.0.0.5) or a network (10.0.0.0/8). The header of any other client is ignored. Empty: mTLS event streams refuse every request."},
		{Key: "EVENT_STREAM_CLIENT_CERT_HEADER", Category: "system", Type: "string", Default: "X-Forwarded-Client-Cert", Validate: headerName, Label: "Client certificate header",
			Help: "The header in which the trusted proxies pass the client's certificate: Envoy's X-Forwarded-Client-Cert, URL-encoded PEM (ingress-nginx's ssl-client-cert), or base64 DER (Traefik's X-Forwarded-Tls-Client-Cert)."},
		{Key: "EVENT_STREAM_ALLOWED_LOCAL_ADDRESSES", Category: "system", Type: "list", Default: []any{}, Validate: localAddresses, Label: "Local addresses OIDC event stream issuers may be at",
			Help: "awxnext fetches the keys of an OIDC event stream's issuer itself, from the address its credential gives, and refuses loopback (127.0.0.0/8, ::1), link-local (169.254.0.0/16, fe80::/10) and unspecified addresses, and cloud metadata services: they are awxnext's own host. Allow some here, one per entry: an address (127.0.0.1), a network (127.0.0.0/8), or an address and port (127.0.0.1:8443)."},
		{Key: "EVENT_RULE_DECISION_RETENTION_DAYS", Category: "system", Type: "integer", Default: 90, Validate: atLeastZero, Label: "Days event rule and launch policy decisions are kept",
			Help: "Days the cleanup_event_streams management job keeps the decisions of event rules that matched: launched, throttled, held back, and the rest. Each is kept as long as its event at least. A decision whose filter didn't match is kept only as long as its event. 0: as long as their events. Launch policies' decisions are kept as many days; 0: as long as their jobs."},
		{Key: "MCP_ENABLED", Category: "system", Type: "boolean", Default: true, Public: true, Label: "Serve the MCP server",
			Help: "Assistants that speak MCP (Claude Code, Claude Desktop, VS Code, Cursor) reach awxnext's tools at /api/mcp/, with a personal access token or an OIDC bearer token, and act with its user's rights. Off: /api/mcp/ answers 404."},
		{Key: "MCP_ALLOW_WRITE_OPERATIONS", Category: "system", Type: "boolean", Default: false, Public: true, Label: "Let assistants make changes",
			Help: "On: the MCP server also lists the tools that launch, change and delete, to the users whose token may write, and they act with the user's rights. Off: assistants only read, whatever the user's rights."},
		{Key: "MCP_PAGE_SIZE", Category: "system", Type: "integer", Default: 25, Validate: oneTo200, Label: "Items per page of MCP list tools",
			Help: "How many objects an MCP list tool returns when the assistant doesn't ask for a page size. From 1 to 200."},
		{Key: "EVENT_RULE_SUCCESS_RATE_DAYS", Category: "system", Type: "integer", Default: 30, Validate: oneToTenYearsOfDays, Label: "Days of an event rule's success rate",
			Help: "The days over which an event rule's success rate counts its checked fixes: the share of those that settled in that time that fixed their key. From 1 to 3650."},
		{Key: "HUB_STORAGE", Category: "system", Type: "choice", Default: "database", Label: "Collection Hub Storage",
			Choices: [][]any{{"database", "Database"}, {"s3", "Amazon S3 or S3-compatible"}, {"azure_blob", "Azure Blob Storage"}},
			Help:    "Where the collection hub keeps the artifacts of new collection versions. Those already stored stay readable where they are."},
		{Key: "HUB_STORAGE_BUCKET", Category: "system", Type: "string", Default: "", Label: "Collection Hub Bucket",
			Help: "The S3 bucket or the Azure Blob Storage container of the collection hub's artifacts. It must exist."},
		{Key: "HUB_STORAGE_PREFIX", Category: "system", Type: "string", Default: "collections/", Label: "Collection Hub Prefix",
			Help: "Prepended to the artifacts' keys, followed by the install's INSTALL_UUID, so installs can share a bucket."},
		{Key: "HUB_STORAGE_ENDPOINT", Category: "system", Type: "string", Default: "", Label: "Collection Hub Endpoint",
			Help: "For S3, an S3-compatible service (https://minio.example.com:9000), empty for AWS. For Azure, the account's blob endpoint (https://<account>.blob.core.windows.net/)."},
		{Key: "HUB_STORAGE_REGION", Category: "system", Type: "string", Default: "", Label: "Collection Hub Region",
			Help: "The S3 region; empty for the environment's (AWS_REGION), else us-east-1."},
		{Key: "HUB_MAX_UPLOAD_SIZE", Category: "system", Type: "integer", Default: 100 << 20, Validate: atLeastOneKiB, Label: "Collection Hub Maximum Upload Size",
			Help: "The largest collection artifact, in bytes, the hub takes from ansible-galaxy collection publish."},
		{Key: "HUB_COLLECTION_DOCS", Category: "system", Type: "choice", Default: "isolated", Label: "Collection Hub Docs",
			Choices: [][]any{{"isolated", "In a container or as a job user"}, {"server_user", "Also as the server's user"}, {"off", "Off"}},
			Help:    "How the hub reads the docs of each collection version's modules and plugins, with ansible-doc, after the import. ansible-doc imports some of the collection's Python code, so by default it runs where jobs run: in the organization's default execution environment with podman or docker, or as a job user with runtime none; a node with neither reads them in a pod of that image if it runs in a Kubernetes cluster with a service account that may create pods (the Helm chart's containerGroups.rbac), and doesn't read docs otherwise. Also as the server's user: there too, as the server's own user, when you trust uploaders as the server. Off: docs are not read."},
		{Key: "HUB_REMOTE_ALLOWED_LOCAL_ADDRESSES", Category: "system", Type: "list", Default: []any{}, Validate: localAddresses, Label: "Local addresses collection remotes may be at",
			Help: "Collection remotes' syncs refuse loopback (127.0.0.0/8, ::1), link-local (169.254.0.0/16, fe80::/10) and unspecified addresses, and cloud metadata services: they are awxnext's own host. Allow some here, one per entry: an address (127.0.0.1), a network (127.0.0.0/8), or an address and port (127.0.0.1:8080), for example a Galaxy server or a proxy on the same host."},
		{Key: "HUB_STORAGE_CREDENTIAL", Category: "system", Type: "integer", Default: nil, Nullable: true, Label: "Collection Hub Credential",
			Help: "An Amazon Web Services (access key) or Microsoft Azure Resource Manager (client ID and secret) credential. Empty: the environment's (AWS's default chain; AZURE_STORAGE_CONNECTION_STRING, or Azure's default chain: environment, workload identity, managed identity)."},
		{Key: "SUBSCRIPTIONS_USERNAME", Category: "system", Type: "string", Default: "", CompatOnly: true, Help: "No effect in awxnext: there are no Red Hat subscriptions to manage."},
		{Key: "AUTOMATION_ANALYTICS_GATHER_INTERVAL", Category: "system", Type: "integer", Default: 14400, CompatOnly: true, Help: "No effect in awxnext: nothing is sent to Red Hat analytics."},
		{Key: "INSIGHTS_TRACKING_STATE", Category: "system", Type: "boolean", Default: false, CompatOnly: true, Help: "No effect in awxnext: nothing is sent to Red Hat analytics."},

		// jobs
		{Key: "AD_HOC_COMMANDS", Category: "jobs", Type: "list", Label: "Ansible Modules Allowed for Ad Hoc Jobs", Help: "The modules ad hoc commands may run.", Default: []any{
			"command", "shell", "yum", "apt", "apt_key", "apt_repository", "apt_rpm", "service", "group", "user", "mount", "ping",
			"selinux", "setup", "win_ping", "win_service", "win_updates", "win_group", "win_user"}},
		{Key: "ALLOW_JINJA_IN_EXTRA_VARS", Category: "jobs", Type: "choice", Default: "template", Choices: [][]any{{"always", "Always"}, {"never", "Never"}, {"template", "Only On Job Template Definitions"}}, Help: "Which extra variables may use Jinja. Only on job template definitions: those saved on the template; variables given at launch, survey answers included, are passed as plain text. Always: all of them. Never: none. Unless Always, an ad hoc command whose module arguments use Jinja is refused."},
		{Key: "ALLOW_ANSIBLE_VARS_AT_LAUNCH", Category: "jobs", Type: "boolean", Default: false, Label: "Allow ansible_* variables at launch",
			Help: "Off: launch-time variables, survey questions and answers, schedule and ad hoc variables named ansible_* are refused, as they control how Ansible connects and runs (for example ansible_ssh_common_args). On: AWX's behaviour. Variables on templates, inventories and hosts are not affected."},
		{Key: "IGNORE_UNPROMPTED_LAUNCH_FIELDS", Category: "jobs", Type: "boolean", Default: false, Label: "Ignore launch fields that are not prompted",
			Help: "Off: a launch that sends a field the template does not prompt for (limit, inventory, extra variables…) is refused. On: AWX's behaviour, the field is ignored, the job starts without it and the response lists it in ignored_fields."},
		{Key: "AWX_ISOLATION_BASE_PATH", Category: "jobs", Type: "string", Default: "/tmp", CompatOnly: true, Help: "No effect in awxnext: job directories are under AWXNEXT_JOBS_ROOT."},
		{Key: "AWX_ISOLATION_SHOW_PATHS", Category: "jobs", Type: "list", Default: []any{}, Label: "Paths to expose to isolated jobs", Help: "Host paths mounted into execution environment containers, one per entry: HOST-DIR[:CONTAINER-DIR[:OPTIONS]], options such as ro or z. Jobs on the none runtime see the host's files already."},
		{Key: "AWX_TASK_ENV", Category: "jobs", Type: "nested object", Default: map[string]any{}, Label: "Extra Environment Variables", Help: "Environment variables added to jobs, ad hoc commands and inventory syncs."},
		{Key: "AWX_RUNNER_KEEPALIVE_SECONDS", Category: "jobs", Type: "integer", Default: 0, Label: "K8S Ansible Runner Keep-Alive Message Interval", Help: "Seconds of silence after which a job's worker sends a keepalive, so quiet tasks on remote execution nodes and container groups are not cut off by idle timeouts. 0: never."},
		{Key: "GALAXY_TASK_ENV", Category: "jobs", Type: "nested object", Default: map[string]any{"ANSIBLE_FORCE_COLOR": "false", "GIT_SSH_COMMAND": "ssh -o StrictHostKeyChecking=no"}, Help: "Environment variables for ansible-galaxy when it installs a project's roles and collections, for example a proxy that only Galaxy needs."},
		{Key: "PROJECT_UPDATE_VVV", Category: "jobs", Type: "boolean", Default: false, CompatOnly: true, Help: "No effect in awxnext: project syncs run git directly, not a playbook."},
		{Key: "AWX_ROLES_ENABLED", Category: "jobs", Type: "boolean", Default: true, Help: "When a job starts, install the roles its project's roles/requirements.yml or requirements.yml lists."},
		{Key: "AWX_COLLECTIONS_ENABLED", Category: "jobs", Type: "boolean", Default: true, Help: "When a job starts, install the collections its project's collections/requirements.yml or requirements.yml lists."},
		{Key: "AWX_SHOW_PLAYBOOK_LINKS", Category: "jobs", Type: "boolean", Default: false, Help: "Follow symbolic links wherever they point when listing a project's playbooks. Off: only links to files inside the project are listed."},
		{Key: "AWX_MOUNT_ISOLATED_PATHS_ON_K8S", Category: "jobs", Type: "boolean", Default: false, Label: "Expose host paths for Container Groups", Help: "Also mount the paths to expose into container group pods, as hostPath volumes of the node the pod runs on."},
		{Key: "GALAXY_IGNORE_CERTS", Category: "jobs", Type: "boolean", Default: false, Help: "Skip the certificate check when installing roles and collections from Galaxy servers."},
		{Key: "STDOUT_MAX_BYTES_DISPLAY", Category: "jobs", Type: "integer", Default: 1048576, Help: "Output larger than this, in bytes, is only offered as a download by the stdout endpoints. 0: no limit."},
		{Key: "EVENT_STDOUT_MAX_BYTES_DISPLAY", Category: "jobs", Type: "integer", Default: 1024, CompatOnly: true, Help: "No effect in awxnext: job output shows events in full; MAX_UI_JOB_EVENTS limits how many load at once."},
		{Key: "JOB_EVENT_MAX_RATE", Category: "jobs", Type: "integer", Default: 1000, Validate: atLeastZero, Label: "Job Event Maximum Rate",
			Help: "Events one job stores per second. Beyond it, consecutive verbose events (plain output lines) are folded into one, so a very verbose job cannot starve the others; its output stays complete. 0: no limit."},
		{Key: "MAX_WEBSOCKET_EVENT_RATE", Category: "jobs", Type: "integer", Default: 30, Label: "Job Event Maximum Websocket Messages Per Second", Help: "Job events sent live to each browser per second; the job page fetches the rest from the API. 0: no limit."},
		{Key: "BULK_JOB_MAX_LAUNCH", Category: "jobs", Type: "integer", Default: 100, Label: "Max jobs to allow bulk jobs to launch", Help: "The most jobs one bulk job launch may start."},
		{Key: "BULK_HOST_MAX_CREATE", Category: "jobs", Type: "integer", Default: 100, Label: "Max number of hosts to allow to be created in a single bulk action", Help: "The most hosts one bulk host create may add."},
		{Key: "BULK_HOST_MAX_DELETE", Category: "jobs", Type: "integer", Default: 250, Label: "Max number of hosts to allow to be deleted in a single bulk action", Help: "The most hosts one bulk host delete may remove."},
		{Key: "SCHEDULE_MAX_JOBS", Category: "jobs", Type: "integer", Default: 10, Label: "Maximum Scheduled Jobs", Help: "A schedule creates no job while this many jobs of its template are waiting to run."},
		{Key: "AWX_ANSIBLE_CALLBACK_PLUGINS", Category: "jobs", Type: "list", Default: []any{}, Help: "Directories of more Ansible callback plugins, as the job sees them (in its execution environment). Jobs, ad hoc commands and inventory syncs get them in ANSIBLE_CALLBACK_PLUGINS."},
		{Key: "DEFAULT_JOB_TIMEOUT", Category: "jobs", Type: "integer", Default: 0, Help: "Seconds after which a job or ad hoc command still running is stopped and fails, unless its template sets its own timeout. 0: no limit."},
		{Key: "DEFAULT_JOB_IDLE_TIMEOUT", Category: "jobs", Type: "integer", Default: 0, Help: "Seconds without output after which a job or ad hoc command is stopped. 0: no limit."},
		{Key: "DEFAULT_INVENTORY_UPDATE_TIMEOUT", Category: "jobs", Type: "integer", Default: 0, Help: "Seconds after which an inventory sync still running is stopped and fails, unless its source sets its own timeout. 0: no limit."},
		{Key: "DEFAULT_PROJECT_UPDATE_TIMEOUT", Category: "jobs", Type: "integer", Default: 0, Help: "Seconds after which a project sync still running is stopped and fails, unless its project sets its own timeout. It also bounds installing a project's requirements when a job starts. 0: no limit."},
		{Key: "ANSIBLE_FACT_CACHE_TIMEOUT", Category: "jobs", Type: "integer", Default: 0, Help: "For templates that use the fact cache: facts stored longer ago than this, in seconds, are not given to the next job. They stay stored. 0: no limit."},
		{Key: "MAX_FORKS", Category: "jobs", Type: "integer", Default: 200, Label: "Maximum number of forks per job", Help: "Most forks a template, launch, schedule, workflow node or ad hoc command may ask for. 0: no limit."},
		{Key: "PROJECT_ALLOW_FILE_URLS", Category: "jobs", Type: "boolean", Default: false, Help: "Allow git projects to use file:// URLs or local paths on the control plane. Only enable for trusted single-tenant installs."},
		{Key: "CREDENTIAL_LOOKUP_SERVER_IDENTITY_HOSTS", Category: "jobs", Type: "list", Default: []any{}, Validate: identityHosts, Label: "Hosts credential lookups may authenticate to as awxnext",
			Help: "The hosts to which an external credential lookup may send awxnext's own identity: HashiCorp Vault's Kubernetes login (the pod's service account token), and Azure Key Vault without a client secret (awxnext's workload or managed identity). One per entry: vault.example.com, vault.example.com:8200, *.vault.azure.net, or http://vault.vault.svc:8200 for plain HTTP; without a scheme, https only. An Azure authority_host other than the cloud's must be listed too. Empty: lookups never use awxnext's identity. Once a host is listed, anyone who may create a credential can read there what awxnext's identity can read."},
		{Key: "CREDENTIAL_LOOKUP_ALLOWED_LOCAL_ADDRESSES", Category: "jobs", Type: "list", Default: []any{}, Validate: localAddresses, Label: "Local addresses credential lookups may reach",
			Help: "External credential lookups refuse loopback (127.0.0.0/8, ::1), link-local (169.254.0.0/16, fe80::/10) and unspecified addresses, and cloud metadata services: they are awxnext's own host. Allow some here, one per entry: an address (127.0.0.1), a network (127.0.0.0/8), or an address and port (127.0.0.1:8200), for example a Vault agent beside awxnext. Azure's managed identity endpoint, which awxnext calls itself, needs no entry."},
		{Key: "INVENTORY_SOURCE_ALLOWED_LOCAL_ADDRESSES", Category: "jobs", Type: "list", Default: []any{}, Validate: localAddresses, Label: "Local addresses rvav sources may reach",
			Help: "awxnext reads rvav inventory sources itself, from the address their credential gives, and refuses loopback (127.0.0.0/8, ::1), link-local (169.254.0.0/16, fe80::/10) and unspecified addresses, and cloud metadata services: they are awxnext's own host. Allow some here, one per entry: an address (127.0.0.1), a network (127.0.0.0/8), or an address and port (127.0.0.1:8080), for example an rvav on the same host."},
		{Key: "CHOICE_SOURCE_HOSTS", Category: "jobs", Type: "list", Default: []any{}, Validate: identityHosts, Label: "Hosts choice sources may call",
			Help: "The hosts whose JSON APIs choice sources may call to list a survey's choices, and their OAuth token endpoints. One per entry: netbox.example.com, netbox.example.com:8443, *.example.com, or http://cmdb.cmdb.svc:8080 for plain HTTP; without a scheme, https only. Empty: no http choice source can call anything. Anyone who may create a choice source in an organization can then make awxnext call these hosts, with a credential they may use."},
		{Key: "CHOICE_SOURCE_ALLOWED_LOCAL_ADDRESSES", Category: "jobs", Type: "list", Default: []any{}, Validate: localAddresses, Label: "Local addresses choice sources may reach",
			Help: "Choice sources refuse loopback (127.0.0.0/8, ::1), link-local (169.254.0.0/16, fe80::/10) and unspecified addresses, and cloud metadata services, even for a listed host: they are awxnext's own host. Allow some here, one per entry: an address (127.0.0.1), a network (127.0.0.0/8), or an address and port (127.0.0.1:8080)."},
		{Key: "JOB_EVENTS_HOT_DAYS", Category: "jobs", Type: "integer", Default: 14, Help: "Days job events stay in the database before they are served from the compressed archive."},
		{Key: "HOST_HISTORY_DAYS", Category: "jobs", Type: "integer", Default: 30, Validate: atLeastZero, Label: "Days of host task history",
			Help: "Days each host's task results are kept for its history on the host's page, cleaned by the Cleanup Host History management job. They outlive job events. Drift a check-mode run found stays until a run clears it. 0: no history is kept, and drift isn't tracked."},
		{Key: "REPORT_HISTORY_DAYS", Category: "jobs", Type: "integer", Default: 400, Validate: oneToTenYearsOfDays, Label: "Days of report history",
			Help: "Days the reports keep each finished job and each host's daily results, cleaned by the Cleanup Job Details management job. They outlive the jobs: a report over a longer period is cut short."},
		{Key: "JOB_EVENTS_ARCHIVE_STORAGE", Category: "jobs", Type: "choice", Default: "database", Label: "Job Event Archive Storage",
			Choices: [][]any{{"database", "Database"}, {"s3", "Amazon S3 or S3-compatible"}, {"azure_blob", "Azure Blob Storage"}},
			Help:    "Where new job event archives are kept. Archives already made stay readable where they are."},
		{Key: "JOB_EVENTS_ARCHIVE_BUCKET", Category: "jobs", Type: "string", Default: "", Label: "Job Event Archive Bucket",
			Help: "The S3 bucket or the Azure Blob Storage container of the archives. It must exist."},
		{Key: "JOB_EVENTS_ARCHIVE_PREFIX", Category: "jobs", Type: "string", Default: "job-events/", Label: "Job Event Archive Prefix",
			Help: "Prepended to the archives' keys, followed by the install's INSTALL_UUID, so installs can share a bucket."},
		{Key: "JOB_EVENTS_ARCHIVE_ENDPOINT", Category: "jobs", Type: "string", Default: "", Label: "Job Event Archive Endpoint",
			Help: "For S3, an S3-compatible service (https://minio.example.com:9000), empty for AWS. For Azure, the account's blob endpoint (https://<account>.blob.core.windows.net/)."},
		{Key: "JOB_EVENTS_ARCHIVE_REGION", Category: "jobs", Type: "string", Default: "", Label: "Job Event Archive Region",
			Help: "The S3 region; empty for the environment's (AWS_REGION), else us-east-1."},
		{Key: "JOB_EVENTS_ARCHIVE_CREDENTIAL", Category: "jobs", Type: "integer", Default: nil, Nullable: true, Label: "Job Event Archive Credential",
			Help: "An Amazon Web Services (access key) or Microsoft Azure Resource Manager (client ID and secret) credential. Empty: the environment's (AWS's default chain; AZURE_STORAGE_CONNECTION_STRING, or Azure's default chain: environment, workload identity, managed identity)."},
		{Key: "AWX_COLLECTIONS_ENABLED_ON_PROJECT_SYNC", Category: "jobs", Type: "boolean", Default: true, CompatOnly: true, Help: "No effect in awxnext: requirements are installed when a job starts, under AWX_ROLES_ENABLED and AWX_COLLECTIONS_ENABLED."},

		// authentication
		{Key: "SESSION_COOKIE_AGE", Category: "authentication", Type: "integer", Default: 1800, Label: "Idle Time Force Log Out", Help: "Seconds without activity after which a session ends (at least 60)."},
		{Key: "SESSIONS_PER_USER", Category: "authentication", Type: "integer", Default: -1, Label: "Maximum Number of Simultaneous Logged In Sessions", Help: "Logging in beyond this number ends the user's oldest session. -1: no limit."},
		{Key: "DISABLE_LOCAL_AUTH", Category: "authentication", Type: "boolean", Default: false, Help: "Disable password login for non-superusers. Superusers keep local login for break-glass access."},
		{Key: "AUTH_BASIC_ENABLED", Category: "authentication", Type: "boolean", Default: true, Label: "Enable HTTP Basic Auth", Help: "Accept a username and password in the Authorization header of API calls. The awx.awx collection uses it unless it is given a token."},
		{Key: "OAUTH2_PROVIDER", Category: "authentication", Type: "nested object", Default: map[string]any{"ACCESS_TOKEN_EXPIRE_SECONDS": 31536000000, "AUTHORIZATION_CODE_EXPIRE_SECONDS": 600, "REFRESH_TOKEN_EXPIRE_SECONDS": 2628000}, CompatOnly: true, Help: "No effect in awxnext: OAuth2 applications are not supported; use personal tokens or OIDC."},
		{Key: "LOCAL_PASSWORD_MIN_LENGTH", Category: "authentication", Type: "integer", Default: 0, Public: true, Label: "Minimum number of characters in local password",
			Help: "Minimum number of characters required in a local password. 0 means no minimum"},
		{Key: "LOCAL_PASSWORD_MIN_DIGITS", Category: "authentication", Type: "integer", Default: 0, Public: true, Label: "Minimum number of digit characters in local password",
			Help: "Minimum number of digit characters required in a local password. 0 means no minimum"},
		{Key: "LOCAL_PASSWORD_MIN_UPPER", Category: "authentication", Type: "integer", Default: 0, Public: true, Label: "Minimum number of uppercase characters in local password",
			Help: "Minimum number of uppercase characters required in a local password. 0 means no minimum"},
		{Key: "LOCAL_PASSWORD_MIN_SPECIAL", Category: "authentication", Type: "integer", Default: 0, Public: true, Label: "Minimum number of special characters in local password",
			Help: "Minimum number of special characters required in a local password. 0 means no minimum"},
		{Key: "SOCIAL_AUTH_ORGANIZATION_MAP", Category: "authentication", Type: "nested object", Default: nil, Nullable: true, Label: "Social Auth Organization Map",
			Help: `AWX's map of the organizations an external user joins, by username or email, applied at each login with the OIDC group mapping: {"Default": {"users": true}, "Ops": {"admins": ["alice@example.com"], "users": "/^[^@]+@example\.com$/i", "remove_users": false}}. Each expression is null (no change), true, false, or strings and /regex/ (flags i, m), matched from the start. An unmatched user is removed unless remove_admins or remove_users is false. A login with its own map (GitHub, Google, Azure AD, SAML) uses that one instead, as in AWX.`},
		{Key: "SOCIAL_AUTH_TEAM_MAP", Category: "authentication", Type: "nested object", Default: nil, Nullable: true, Label: "Social Auth Team Map",
			Help: `AWX's map of the teams an external user joins, by username or email: {"Web": {"organization": "Ops", "users": "/^web-/", "remove": true}}. A login with its own map uses that one instead, as in AWX.`},
		{Key: "ALLOW_OAUTH2_FOR_EXTERNAL_USERS", Category: "authentication", Type: "boolean", Default: false, CompatOnly: true, Help: "No effect in awxnext: OAuth2 applications are not supported; use personal tokens or OIDC."},
		{Key: "LOGIN_REDIRECT_OVERRIDE", Category: "authentication", Type: "string", Default: "", Label: "Login redirect override URL", Help: "Where the web UI sends users who are not logged in, instead of its login page (for example a single sign-on login URL). Open the UI with ?login=local to reach the local login page anyway."},

		// oidc
		{Key: "SOCIAL_AUTH_OIDC_KEY", Category: "oidc", Type: "string", Default: nil, Nullable: true, Label: "OIDC Key", Help: "The OIDC key (Client ID) from your IDP."},
		{Key: "SOCIAL_AUTH_OIDC_SECRET", Category: "oidc", Type: "string", Default: "", Secret: true, Label: "OIDC Secret", Help: "The OIDC secret (Client Secret) from your IDP."},
		{Key: "SOCIAL_AUTH_OIDC_OIDC_ENDPOINT", Category: "oidc", Type: "string", Default: "", Label: "OIDC Provider URL", Help: "The URL for your OIDC provider including the path up to /.well-known/openid-configuration"},
		{Key: "SOCIAL_AUTH_OIDC_VERIFY_SSL", Category: "oidc", Type: "boolean", Default: true, Label: "Verify OIDC Provider Certificate", Help: "Check the OIDC provider's TLS certificate. Turn it off only for a test provider with a self-signed certificate."},
		{Key: "OIDC_PROMPT", Category: "oidc", Type: "choice", Default: nil, Nullable: true, Label: "OIDC Prompt",
			Choices: [][]any{{"select_account", "Ask which account to use"}, {"login", "Ask to sign in again"}, {"consent", "Ask for consent again"}},
			Help:    "The prompt parameter of the login's authorization request: select_account shows the provider's account picker (Microsoft Entra ID, Google) instead of signing in with the browser's current account, login asks for the password again, consent shows the consent screen again. Not set: the provider decides, and reuses its session when it has one."},
		{Key: "OIDC_SCOPES", Category: "oidc", Type: "list", Default: []any{"openid", "profile", "email", "groups"}, Help: "The scopes asked of the OIDC provider at login. Most providers send the groups claim only with the groups scope."},
		{Key: "OIDC_USERNAME_CLAIM", Category: "oidc", Type: "string", Default: "preferred_username", Help: "The claim that gives the username. When a token lacks it, preferred_username, upn, email, the client ID and sub are tried in turn."},
		{Key: "OIDC_GROUPS_CLAIM", Category: "oidc", Type: "string", Default: "groups", Help: "Claim holding group names. Dotted paths are supported, e.g. realm_access.roles."},
		{Key: "OIDC_AUDIENCES", Category: "oidc", Type: "list", Default: []any{}, Help: "Accepted audiences for bearer JWTs. Defaults to the client id."},
		{Key: "OIDC_ALLOW_BEARER", Category: "oidc", Type: "boolean", Default: true, Help: "Accept access tokens issued by the OIDC provider as API bearer tokens."},
		{Key: "OIDC_LINK_EXISTING_USERS", Category: "oidc", Type: "boolean", Default: false, Help: "Allow OIDC logins to take over an existing local user with the same username."},
		{Key: "OIDC_MAPPING", Category: "oidc", Type: "list", Default: []any{}, Label: "OIDC Group Mapping",
			Help: `Rules mapping groups to access. Examples: {"group": "awx-admins", "superuser": true}, {"group": "auditors", "auditor": true}, {"group": "ops", "organization": "Ops", "role": "member"}, {"group": "ops-leads", "organization": "Ops", "team": "Leads", "role": "admin"}. Group can be a regex with "group_regex". Mappings are authoritative and re-evaluated on every login.`},

		// ui
		{Key: "CUSTOM_LOGIN_INFO", Category: "ui", Type: "string", Default: "", Public: true, Label: "Custom Login Info", Help: "Text shown on the login page, for example who to ask for an account."},
		{Key: "CUSTOM_LOGO", Category: "ui", Type: "string", Default: "", Public: true, Label: "Custom Logo", Help: "Image shown on the login page: a data URL of a GIF, PNG or JPEG image (data:image/png;base64,…)."},
		{Key: "MAX_UI_JOB_EVENTS", Category: "ui", Type: "integer", Default: 4000, Public: true, Label: "Max Job Events Retrieved by UI", Help: "Events the job output page loads at once; more can be loaded on demand, or the output downloaded. 0: all."},
		{Key: "UI_LIVE_UPDATES_ENABLED", Category: "ui", Type: "boolean", Default: true, Public: true, Label: "Enable Live Updates in the UI", Help: "Off: the web UI opens no websocket; pages show new data when reloaded."},
		{Key: "PENDO_TRACKING_STATE", Category: "ui", Type: "string", Default: "off", Public: true, CompatOnly: true, Help: "No effect in awxnext: the web UI sends no usage data."},
	} {
		Register(d)
	}
}

// identityHosts and localAddresses check the entries of the credential
// lookup and rvav source settings, which netguard parses.
func identityHosts(v any) error {
	_, err := netguard.ParseHosts(stringList(v))
	return err
}

func localAddresses(v any) error {
	_, err := netguard.ParseAllowed(stringList(v))
	return err
}

func networks(v any) error {
	_, err := netguard.ParseNetworks(stringList(v))
	return err
}

var headerRe = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

func headerName(v any) error {
	if s, _ := v.(string); !headerRe.MatchString(s) {
		return errors.New("Enter a header name: letters, digits and dashes.")
	}
	return nil
}

func stringList(v any) []string {
	var out []string
	l, _ := v.([]any)
	for _, x := range l {
		out = append(out, fmt.Sprint(x))
	}
	return out
}

func oneToTenYearsOfDays(v any) error {
	if n, err := strconv.ParseFloat(fmt.Sprint(v), 64); err == nil && (n < 1 || n > 3650) {
		return errors.New("Ensure this value is between 1 and 3650.")
	}
	return nil
}

func oneTo200(v any) error {
	if n, err := strconv.ParseFloat(fmt.Sprint(v), 64); err == nil && (n < 1 || n > 200) {
		return errors.New("Ensure this value is between 1 and 200.")
	}
	return nil
}

func atLeastOneKiB(v any) error {
	if n, err := strconv.ParseFloat(fmt.Sprint(v), 64); err == nil && n < 1024 {
		return errors.New("Ensure this value is greater than or equal to 1024.")
	}
	return nil
}

func atLeastZero(v any) error {
	if n, err := strconv.ParseFloat(fmt.Sprint(v), 64); err == nil && n < 0 {
		return errors.New("Ensure this value is greater than or equal to 0.")
	}
	return nil
}
