# SiteWatch

A worked example of **contract-driven development**: a small monitoring app where one OpenAPI contract and one set of SQL contracts drive a React front end and two interchangeable backends (Python and Go) on PostgreSQL with PostGIS. A user saves an area of interest, finds satellite imagery over it, compares two dates, and records a human review.

## Live demo: real satellite imagery

<img src="docs/media/planet-sandbox/live-comparison-2022-05-10-to-2022-09-27.png" alt="Comparison page from a live run: two 256 px Planet Sandbox renders from 2022-05-10 and 2022-09-27, an Esri satellite map with the site outlined, provenance and a recorded review" width="560">

*Contains Planet Sandbox Data, (c) Planet Labs PBC, licensed [CC BY-NC 4.0](https://creativecommons.org/licenses/by-nc/4.0/). Modified: true-colour rendering, resampled to 256 px, shown in a screenshot. Basemap: Tiles © Esri. See the [notice](docs/media/planet-sandbox/NOTICE.md).*

A real run of the app against the Planet Sandbox PlanetScope collection: a small area of northern Idaho, imaged on **2022-05-10** (partly cloudy) and **2022-09-27** (clear). The page shows both renders, the site on an Esri satellite map, provenance with the licence and source scene ids, and an append-only human review. Cloud cover reads "Unknown" because the Sandbox collection reports none, and much of the visible difference is seasonal. It uses your own Planet credentials, kept outside the repository; steps are in [docs/live-demo.md](docs/live-demo.md).

## Without any account

By default everything runs on deterministic **synthetic** data: no account, no credentials, and the UI labels the images "Demo data, not satellite imagery". Compose never runs live mode.

![Comparison page on synthetic data: two generated images, provenance and a recorded review](docs/screenshots/02-comparison-and-review.png)

## What it demonstrates

- **Contracts first.** `contracts/api/` (OpenAPI 3.1) and `contracts/db/` (Goose migrations plus named SQL) are written by hand. Go types, Pydantic models, the TypeScript client, Zod schemas, mocks and database access code are generated from them, and CI fails on any drift.
- **Two backends, one definition of done.** The same black-box HTTP cases, schema cases and browser flows pass against Python (FastAPI) and Go (Chi). Only one runs at a time.
- **Durable jobs without a queue.** Comparisons run as database-backed jobs with fenced leases, idempotent retries, and an atomic publish step.
- **Honest failure handling.** Provider denial, rate limits, timeouts, empty results and failed renders are first-class, testable outcomes.
- **Real spatial tests.** Generated queries run against actual PostGIS, not a substitute.

## Run it

Needs a container engine with Compose v2. Tests and tooling need the toolchain in [docs/development.md](docs/development.md).

```powershell
scripts\compose.ps1 python up --build -d --wait     # or: scripts/compose.sh python up --build -d --wait
# open http://127.0.0.1:8080
scripts\compose.ps1 python down                     # data is kept
```

Use `go` instead of `python` to run the Go backend with the same front end and data.

## Repository map

| Path | Contents |
| --- | --- |
| `contracts/` | The authoritative API and database contracts; [contracts/README.md](contracts/README.md) holds the binding conventions |
| `apps/web/` | React, TypeScript, TanStack Query, Leaflet, MUI; `npm run dev:mocks` runs with no backend |
| `services/api-python/`, `services/api-go/` | The two API and worker implementations |
| `fixtures/planet/` | Synthetic scenes, images and provider scenarios (CC0) |
| `tests/` | Shared conformance (`contract/`, `api/`), PostGIS suites (`db/`), browser flows (`e2e/`), Compose preflight (`compose/`) |
| `tools/` | Code generation pipeline, tool-version ledger, fixture generator, a human-run provider probe |
| `compose.yaml`, `infra/` | One-backend Compose stack and images |
| `.github/workflows/ci.yml` | Credential-free CI |

## Documentation

| Document | For |
| --- | --- |
| [docs/architecture.md](docs/architecture.md) | Boundaries, design decisions and their costs, Python and Go parity |
| [docs/development.md](docs/development.md) | Setup, running, testing, regenerating code, changing a contract |
| [docs/status.md](docs/status.md) | What was verified, what was not, limits and next steps |
| [docs/live-demo.md](docs/live-demo.md) | Real Planet Sandbox imagery and the credential boundary |
| [docs/discussion-guide.md](docs/discussion-guide.md) | A seven-minute walkthrough and discussion questions |
| [docs/notes.md](docs/notes.md) | Provider licensing and data findings, generator findings |
| [AGENTS.md](AGENTS.md) | Rules and workflow for AI coding assistants |

## Credential boundary

Never paste a provider secret or token into an AI conversation, a container, a test or a log. Keep credentials in a file outside the repository. Compose refuses live mode. `python scripts/scan_secrets.py` scans tracked files for obvious credential shapes.

## License

Code is [MIT](LICENSE); the OpenAPI contract and synthetic fixtures are CC0-1.0. The one Planet Sandbox screenshot in `docs/media/planet-sandbox/` is CC BY-NC 4.0 (not MIT) and carries its own notice; no other provider imagery is included. Details in [NOTICE.md](NOTICE.md).
