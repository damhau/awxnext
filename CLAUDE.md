# awxnext

An AWX-compatible automation controller: a Go server with AWX's `/api/v2`, PostgreSQL, and a
React/Vite/TypeScript UI. AWX's clients (the `awx` CLI, the `awx.awx` collection, the Terraform
provider) must keep working against it.

## Layout

- `cmd/awxnext`: the server and its commands. `cmd/awxbench`, `cmd/gendocs` and
  `cmd/awxnext-jobexec` are tools and helpers.
- `internal/`: the server's packages. Database migrations are in `internal/db/migrations`,
  numbered `NNNN_name.sql`, one more than the last.
- `test/`: Go integration tests against an in-process server and a real PostgreSQL.
  - `test/kind` runs against the Helm chart in kind (CI only).
  - `test/isolation` runs against the Compose image (CI only).
  - `test/awximport` fills a real AWX 24.6.1 and compares what `import-awx` makes of it (CI only,
    `import-awx.yml`). What differs on purpose is in its `known-differences.yml`.
- `ui/`: the web UI. Its logic lives in `ui/src/lib/*.ts`, with a Vitest test next to each file.
- `compat/`: AWX's own client test suites, run against a throwaway stack (`compat/run.py`).
- `deploy/`: Compose and the Helm chart. `docs/` holds the operator guide, the configuration
  reference, the parity table and the roadmap.

## Tests

Run the tests of what you changed, and nothing else: CI runs the rest on push.

- **Go code:** `make test` (vet and `go test -short ./...`, about 30 s), then the full tests
  of the area you changed: `go test ./test/ -run 'TestArea'`, without `-short`.
- **UI (`ui/`):** `cd ui && npx tsc --noEmit -p . && npx vitest run`, then check the page in
  the browser (below).
- **The Helm chart:** `helm lint deploy/helm/awxnext`, and `helm template` with the values you
  changed. `helm.yml` installs it in kind on push.
- **Workflows, Compose, docs:** check that the file parses; there is nothing to run locally.
  A workflow is tested by its first run. A new setting or environment variable is Go code:
  `make test` checks `docs/configuration.md` and `config.Vars`.
- **Before a milestone closes:** `gh workflow run full.yml` and `gh workflow run secfix.yml`.
  full.yml also runs nightly: every Go test with the race detector, the chart and image tests,
  the import from a real AWX, and the compat suites; `make test-full` is the local Go part of it. secfix.yml is secubot
  (below): read its run summary. `make vuln` scans by hand, with Docker, and covers both images;
  secubot builds only the all-in-one.

Writing and running Go tests:

- **Slow tests:** mark a test that takes seconds with `slow(t)`. A test that runs jobs with
  ansible-runner calls `requireAnsible(t)`, which also counts as slow. Both keep the test out of
  the short suite. CI's short job has no ansible-runner, so an unmarked job test fails there.
- **PostgreSQL:** the tests use `AWXNEXT_TEST_DATABASE_URL`, as CI does, or else start a
  throwaway PostgreSQL 16. The first run downloads its binaries from Maven Central
  (repo1.maven.org) into `~/.cache/awxnext/embedded-postgres`; later runs need no network.
- **Running everything locally:** job tests need `ansible-runner` on the PATH; the object
  storage tests need `AWXNEXT_TEST_S3_*` and `AWXNEXT_TEST_AZURITE_BLOB_ENDPOINT` (see
  `test/archive_storage_test.go`). The AWS Secrets Manager lookup test needs moto, as
  `full.yml` starts it: `docker run -d -p 5000:5000 -e INITIAL_NO_AUTH_ACTION_COUNT=0
  motoserver/moto:5.2.5`, then `AWXNEXT_TEST_MOTO_ENDPOINT=http://127.0.0.1:5000 go test
  ./test/ -run TestAWSSecretsManagerMoto`. The endpoint takes an IP address, not a host name:
  the test lists it in `CREDENTIAL_LOOKUP_ALLOWED_LOCAL_ADDRESSES`. It resets moto first, so
  it runs again on the same server.
- **Email through Mailpit:** `TestEmailMailpit` needs the three Mailpits of `full.yml`'s
  "Mailpit" step (run its lines by hand: they make the certificate in `/tmp/mailpit`), then
  `AWXNEXT_TEST_MAILPIT_PLAIN=127.0.0.1:1025,http://127.0.0.1:8025`, `_STARTTLS` (ports
  1026, 8026), `_TLS` (1027, 8027) and `AWXNEXT_TEST_MAILPIT_CA=/tmp/mailpit/cert.pem`. It
  empties each Mailpit first.

CI and the browser:

- **CI on push:**
  - `ci.yml` runs on every push that changes more than docs, `.gitignore` or `LICENSE`, and on
    every PR: the short suite and the UI. On main, it then publishes the all-in-one image as
    `main-<commit time>-<commit>`, and the chart as `oci://ghcr.io/damhau/charts/awxnext`
    version `<Chart.yaml's>-main.<commit time>`, with that image as its default. Argo CD Image Updater deploys that image to the permanent
    instance (the `awxnext` app in damhau/k8s-argocd), so a green push to main goes live.
  - `helm.yml` (the chart in kind) runs when the chart, the Dockerfile or the agent change;
    `compose.yml` (the image with Compose) when Compose, the Dockerfile or the job helper do.
- **Security scanning** (docs/operations.md, "Security scanning"): nothing fails CI on a known
  vulnerability. `secfix.yml` runs secubot: Trivy, govulncheck, gosec and Semgrep, then Claude
  triages each finding and proposes a fix as a draft PR on a `secfix/<id>` branch, or an
  issue. It runs by hand, live; its daily schedule is commented out in `secfix.yml`.
  `.secfix.yml` configures it. It publishes as the owner's secubot GitHub App, so CI runs on
  its PRs as on any other. Dependabot proposes the plain upgrades, and CodeQL analyzes each
  push.
- **Checking the UI in a browser:** use the compat stack at http://localhost:8053
  (`admin` / `compat`), started with the UI override:

  ```sh
  (cd ui && npm run build)
  docker compose -f compat/docker-compose.yml -f compat/docker-compose.ui.yml up -d --build --wait
  ```

  After a UI-only change, run `npm run build` and reload the page. Rebuild the stack only when
  Go code changed. Its database is recreated on each rebuild, so sign in again.

## Rules

- Run `gofmt -l .` on the whole tree before committing; CI fails on any unformatted file.
- `docs/configuration.md` and `ui/src/lib/settings.generated.json` are generated by
  `go run ./cmd/gendocs` from the settings definitions and `internal/config/vars.go`. When you
  add a setting or an environment variable, regenerate them. Add each new variable to
  `config.Vars`: a test checks that every variable the code reads is listed. Place each new
  setting in `ui/src/lib/settingsLayout.ts`: the layout's test fails until it is placed.
- A feature comes with tests, docs, and its row in `docs/parity.md`. When a compat target starts
  passing, remove it from `compat/known-failures.yml`.
- The roadmap is `docs/ROADMAP.md`, tracked on GitHub as milestones and issues. Keep the two in
  sync.
- A resource declares its security, and `TestResourcesDecideTheirSecurity` fails until it does:
  `Sensitive` on a field that can hold a secret, `ChildPerm` on an associable sublist, and
  `Owner` on a foreign key of a resource without a content type. The full tests also fail if a
  field that isn't `Sensitive` ends up holding a ciphertext.
- A stored secret opens only in its table, column and row. The engine handles that for `Sensitive`
  fields; SQL that reads one passes it to `crypto.Load`, and SQL that writes one to `crypto.Store`,
  with the row's id (`api.ReserveID` before an insert, `api.MoveSecrets` after a copy in SQL).
  Renaming such a table or column needs its secrets sealed again.
- New dependencies, Go or images, pin an exact version; the latest stable release is fine.
  For Python, use `uv`.

## Git

- Commit on `main`, with no Claude or co-author trailers.
- `main` has no branch protection: pushes, the owner's and Claude Code's, go straight to it,
  and each green push deploys. Dependabot opens PRs.
- Stage explicit paths, never `git add -A`. The dotfiles at the root (`.bashrc`, `.claude/`,
  `.idea`, `.mcp.json`, `.playwright-mcp/`...) are not part of the project; `.gitignore` lists
  them.
