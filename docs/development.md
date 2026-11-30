# Development guide

Everything here runs in **fake mode**: deterministic synthetic data from `fixtures/planet/`, no Planet account, no credentials. Live mode is a separate, human-run step: [live-demo.md](live-demo.md).

## 1. Prerequisites

Exact versions and the commands that installed them are in [tools/versions.json](../tools/versions.json); `node tools/doctor.mjs` lists each tool against its pin.

| Tool | Pin | Notes |
| --- | --- | --- |
| Git | recent | |
| Node.js + npm | 24.22.2 / 11.19.1 | `apps/web` rejects other majors (`engines`) |
| Python | 3.13.x | uv is optional; a requirements-based path exists (below) |
| Go | 1.27.4 | |
| golangci-lint | 2.15.0 | `go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0` |
| Container engine | Compose v2 | Rancher Desktop or Docker Desktop, Linux containers |

Pinned Go command-line tools (installed into `GOBIN`, which must be on `PATH`):

```sh
go install github.com/pressly/goose/v3/cmd/goose@v3.30.1
go install github.com/sqlc-dev/sqlc/cmd/sqlc@v1.31.1
go install github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@v2.9.0
go install golang.org/x/vuln/cmd/govulncheck@v1.10.0
```

The first `sqlc` install is slow and silent (a very large module extracts into the Go cache; several minutes on Windows). Let it finish. If an interrupted install leaves "does not contain package github.com/sqlc-dev/doubleclick/token", retry with `GODEBUG=goindex=0` or run `go clean -cache`.

The PostGIS image (`postgis/postgis:17-3.6`, pinned by digest) is `linux/amd64` only; on Apple Silicon it runs under emulation (untested).

## 2. Install dependencies

```powershell
scripts\bootstrap.ps1            # macOS/Linux: scripts/bootstrap.sh
```

This runs `npm ci` for `apps/web`, `tools/codegen` and `tests/e2e`, creates `services/api-python/.venv` from the hash-pinned `requirements-dev.txt`, installs the project editable, and runs `go mod download`. With uv instead: `cd services/api-python; uv sync --locked` (`pyproject.toml` and `uv.lock` are authoritative; the requirements files are exported from them).

Lockfiles record the public npm registry. If your machine uses a corporate registry, check after any `npm install` that `resolved` URLs still point at `registry.npmjs.org`.

## 3. Run the demo (Compose)

```powershell
scripts\compose.ps1 python up --build -d --wait     # or: scripts/compose.sh python up --build -d --wait
scripts\compose.ps1 go up --build -d --wait
```

Open <http://127.0.0.1:8080>. The banner "Demo data, not satellite imagery" must show; every image is generated.

| Service | Role | Port (loopback) |
| --- | --- | --- |
| `db` | PostgreSQL 17 + PostGIS 3.6 | 5432 |
| `migrate` | The only process that applies migrations (`goose up`); runs once | none |
| `api-python` or `api-go` | The API; `GET /health/ready` reports the schema version | 8000 |
| `worker-python` or `worker-go` | The matching job worker | none |
| `web` | nginx: the built app, and `/api/` proxied to the active backend | 8080 |

Order: `db` healthy, then `migrate` completed, then `api` and `worker`. Check each stage: `docker compose ps -a`, `curl http://127.0.0.1:8000/health/ready`, `docker compose logs migrate`.

**One backend at a time.** The wrapper scripts run `scripts/compose_preflight.py` first. It rejects `COMPOSE_PROFILES` naming both backends, a stack from the other backend that still exists (`scripts\compose.ps1 python down` first), and any mode except `fake`. The fixed container names `sitewatch-api` and `sitewatch-worker` are a second guard. To switch: `down` one, `up` the other; the database and artifact volumes are kept, so data carries across.

| Action | Command | Effect |
| --- | --- | --- |
| Stop | `scripts\compose.ps1 <backend> down` | Removes containers; keeps the `db-data` and `artifacts` volumes |
| Reset | `scripts\compose.ps1 <backend> down --volumes` | **Deletes** the database and rendered artifacts. In PowerShell write `--volumes`; `-v` is read as `-Verbose` and does nothing |

**What a root `.env` does.** Nothing requires one: every value in `.env.example` is already the default. Compose reads a root `.env` only for `POSTGRES_*`; the Go backend loads a file only with `SITEWATCH_DOTENV=<path>`; the Python backend and Vite do not read it.

## 4. Run without containers (for debugging)

```powershell
docker compose up -d --wait db           # database only
docker compose run --rm migrate up
cd services\api-python; .\.venv\Scripts\python.exe -m sitewatch api     # and: ... worker
cd services\api-go;     go run ./cmd/api                                # and: go run ./cmd/worker
cd apps\web;            npm run dev                                     # proxies /api to :8000
cd apps\web;            npm run dev:mocks                               # no backend: in-browser fixtures
```

`.vscode/launch.json` has Python and Go API and worker configurations. Per-service options: [Python](../services/api-python/OPERATIONS.md), [Go](../services/api-go/OPERATIONS.md). Stop the database with `docker compose stop db`.

## 5. Tests

| Goal | Command |
| --- | --- |
| Everything (PostGIS suites need Docker) | `scripts\check.ps1` (`-SkipDb` without Docker) or `scripts/check.sh` (`SKIP_DB=1`) |
| Regenerate all derived code; fail on any diff | `node tools/codegen/generate.mjs --check` |
| Shared API cases against a running stack | `SITEWATCH_API_URL=http://127.0.0.1:8080/api python -m pytest -c tests/api/pytest.ini tests/api` |
| Conformance plus browser flows, one backend | `scripts\e2e.ps1 python` or `go` (`scripts/e2e.sh`); `-Fresh` starts from an empty database |
| Screenshots of the demo screens | with a stack up: `E2E_SCREENSHOTS=docs/screenshots` then `npx playwright test specs/screenshots.spec.ts` in `tests/e2e` |
| Credential scan of tracked files | `python scripts/scan_secrets.py` |
| Dependency audits | `pip_audit -r services/api-python/requirements.txt --require-hashes`, `govulncheck ./...` in `services/api-go`, `npm audit --omit=dev` |

`tests/db/run.py`, Compose and `e2e` use fixed container names. **Run one at a time**, not from several terminals or worktrees.

## 6. Contracts and code generation

`contracts/` is the source of truth; everything derived from it is generated and never hand-edited. Layout, binding conventions and the fake-provider triggers are in [contracts/README.md](../contracts/README.md).

```powershell
scripts\codegen.ps1            # regenerate all derived code from contracts/
scripts\codegen.ps1 -Check     # fail if regeneration changes any file
python tests\db\run.py         # pinned PostGIS: Go, Python and cross-language database tests
```

To change a contract: edit `contracts/**` (a **new, higher-numbered** migration for schema changes; never edit an applied one), regenerate, update the shared cases in `tests/` if behavior changed, run `scripts\check.ps1`, and commit the contract and every regenerated file together.

## 7. Troubleshooting

- **`preflight: ... already exists`**: the other backend is still there; `down` it.
- **Jobs stay Queued**: the worker waits for the current schema version; check `docker compose logs migrate`.
- **Port 8000, 8080 or 5432 in use**: another stack or dev server; Compose binds loopback only.
- **HTML 413 from nginx**: bodies over 8 MiB are refused by the proxy before the API's 1 MiB rule can answer.
- **`npm ci` resolves a private mirror**: see the lockfile note in section 2.
