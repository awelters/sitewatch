# Instructions for AI coding assistants

SiteWatch is a contract-first project: React web app, Python and Go backends (interchangeable, one active at a time), PostgreSQL with PostGIS. Read [docs/architecture.md](docs/architecture.md) and [contracts/README.md](contracts/README.md) before changing behavior; [docs/development.md](docs/development.md) has every command.

## Sources of truth

- **HTTP API:** `contracts/api/` (OpenAPI 3.1, hand-written). Do not generate it from a framework.
- **Database:** `contracts/db/migrations/` (Goose, the only migration tool) and `contracts/db/queries/` (named, parameterized SQL, run through sqlc-generated code). No ORM and no second schema owner.
- **Binding conventions** the schema cannot express (errors, geometry, idempotency, leases, pagination, fake-provider triggers): `contracts/README.md`.
- **Definition of done:** the shared tests in `tests/` (`contract/`, `api/`, `db/`, `e2e/`). They must pass unchanged against both backends; fix the implementation, not the test, unless the contract itself is changing.

## Rules

- **Never hand-edit generated files** (`apps/web/src/generated`, `services/api-go/internal/*/*gen`, `services/api-python/src/sitewatch/generated`, `contracts/api/dist`). Fix the contract, the generator config under `tools/codegen/`, or the handwritten adapter, then run `node tools/codegen/generate.mjs`.
- **Keep database rows separate from API models.** Handwritten service code maps between them and owns business decisions.
- **All application SQL lives in `contracts/db/queries/`.** Runtime code calls the generated functions. Schema changes are a new, higher-numbered migration; never edit an applied one.
- **A contract change is one change:** contract, new migration if needed, regenerated outputs, updated shared cases, both backends, and the web client, together. Behavior that differs between Python and Go is a bug in one of them.
- **Fake mode is the default and the only mode used by development, tests, CI and Compose.** Synthetic fixtures are in `fixtures/planet/`.
- **Secrets:** never request, read, print, embed or commit client secrets, tokens, auth headers or credential-bearing URLs; live credentials stay outside the repository and outside agent-accessible environments. Do not run `tools/probe` or live mode yourself; those are human-run steps.
- **Imagery:** do not commit provider imagery or screenshots of it without the owner's approval and a notice in `docs/media/planet-sandbox/` (terms: `docs/notes.md`). Keep attribution and licence in provenance and the UI.
- **Dependencies:** exact versions with lockfiles, recorded in `tools/versions.json`. Check current official documentation when configuration is uncertain. Avoid new abstractions that the fixed use cases do not need.
- **Scope:** no cloud deployment, tasking or data purchases, and no pushing or publishing, without an explicit request.
- **Parallel work:** one branch or worktree per task; do not edit the same checkout or a shared lockfile from several agents. `tests/db/run.py`, Compose and `scripts/e2e.*` use fixed container names, so run only one at a time.

## Commands

```powershell
scripts\bootstrap.ps1                      # install from lockfiles (macOS/Linux: scripts/bootstrap.sh)
scripts\check.ps1                          # everything, including PostGIS suites (-SkipDb without Docker)
node tools/codegen/generate.mjs --check    # regenerate and fail on any diff
scripts\e2e.ps1 python                     # shared API cases plus browser flows against Compose (or: go)
```

## Before you finish

State what you actually ran and what happened; do not replace missing evidence with claims. Update documentation your change affects (usually `contracts/README.md`, `docs/status.md`, or a service's `OPERATIONS.md`). Add or adjust shared test cases for behavior you change, and keep both backends in step.
