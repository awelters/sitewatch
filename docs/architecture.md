# Architecture

SiteWatch lets a reviewer save an area of interest (AOI), find satellite imagery over it, compare two acquisition dates, and record a human judgement. It is a worked example of **contract-driven development**: two independent backends implement one API, and the browser cannot tell which is running.

```mermaid
flowchart LR
  Browser -->|"/api/* same origin"| Nginx[nginx :8080]
  Nginx --> API["API: Python (FastAPI) or Go (Chi), one at a time"]
  API --> DB[(PostgreSQL 17 + PostGIS)]
  Worker["Worker: same language as the API"] --> DB
  Worker --> Provider{{"Imagery provider: synthetic fixtures (default) or Planet Sandbox"}}
  Worker --> Artifacts[("artifact volume: rendered PNGs")]
  API --> Artifacts
  Migrate["migrate (goose), runs once"] --> DB
```

## Sources of truth

| Contract | Location | Derived from it (never hand-edited) |
| --- | --- | --- |
| HTTP API: OpenAPI 3.1, written by hand | `contracts/api/` | Go server types (oapi-codegen), Python Pydantic models (datamodel-code-generator), the TypeScript client, Zod schemas and MSW mocks (Orval) |
| Database: Goose migrations and named, parameterized SQL queries | `contracts/db/` | Go and Python query code (sqlc; Python through sqlc-gen-better-python and asyncpg) |
| Conventions the schema cannot express: errors, geometry, idempotency, leases, pagination, fake-provider triggers | [contracts/README.md](../contracts/README.md) | Both backends implement it; shared tests enforce it |

`node tools/codegen/generate.mjs --check` regenerates everything from a clean tree and fails on any difference. It also refuses to run if a generator's version differs from `tools/versions.json`.

The shared tests are the definition of done and must pass unchanged against both backends:

| Test set | Checks |
| --- | --- |
| `tests/contract/schema-cases.json` | Request and response schema rules against each language's generated types |
| `tests/api/http-cases.json` | Black-box HTTP scenarios against a live backend: status, content type, problem codes and pointers, UTC timestamps, nulls, pagination, idempotency, jobs, reviews, provider failures |
| `tests/db/` and the services' database tests | Generated queries, spatial semantics, migrations, nullability, transactions, fencing and concurrency against real PostGIS (no SQLite substitute) |
| `tests/e2e/` | Playwright browser flows against the Compose stack, including worker downtime and an accessibility scan |

## Boundaries

| Boundary | Rule |
| --- | --- |
| Browser to API | Same origin through nginx (`/api/` is stripped before forwarding). The browser never calls a provider and never sees a credential |
| API and worker to database | Only through the generated named queries. Generated database rows stay separate from API transport models; handwritten services own the mapping and the business rules |
| Worker to provider | One small `ImageryProvider` interface per backend: a deterministic fake (default for development, tests and CI) and a Planet Sandbox adapter (EU host only, tested against mock servers and run once by hand) |
| Compose | One backend and its matching worker at a time; `scripts/compose_preflight.py` enforces it and refuses live mode |

## Design decisions and their costs

| Decision | Why | Cost |
| --- | --- | --- |
| Jobs live in PostgreSQL with **fenced leases**: a claim sets a token that changes on every claim; a crashed worker's lease expires and the job is reclaimed; a stale worker's late writes are rejected by the token | Durable work and crash recovery without a queue service, testable with SQL and a fake clock | Polling, a database that is also the scheduler, at-least-once delivery (a job may render twice; artifact keys include the attempt) |
| Publication (provenance, both artifacts, job success) is **one transaction** | Artifacts are invisible until the job succeeds; no half-published comparisons | The worker holds results until the end |
| **Idempotency** is a database protocol: `POST /comparisons` requires `Idempotency-Key`; first request inserts, a duplicate re-reads; a canonical SHA-256 of the request separates a replay (same ids, current state) from a conflict (`409`) | Safe retries from a flaky client | Extra table and a re-read on every duplicate |
| Images are **files on a volume**; references, digests and provenance are rows | Keeps large blobs out of the database | Local storage only; a real deployment would use object storage |
| Reviews are **append-only** (the database rejects UPDATE and DELETE) and paginated newest first | Auditable human judgement | No corrections, only newer reviews |
| Geometry rules live where they can be enforced once: the area limit is a database CHECK; closure, coordinate range, antimeridian edges and size limits are API-layer rules in the contract | One definition per rule | Two places to look |
| Unknown cloud cover is `null`, never 0 | The Sandbox collection reports none; treating it as clear would mislead | Every consumer handles null |
| Python first, Go second, both behind the same suites | A controlled comparison of two implementations of one boundary, not two architectures | Two codebases to keep in step; four known behavioral differences (below) |
| `migrate` is a one-shot service the API and worker wait for | One migration owner, no start-up race between application processes | One more container |
| Optional satellite basemap (Esri tiles), off in the synthetic demo | The demo works offline and sends no locations anywhere; other modes show the site on real imagery | A toggle and a third-party tile dependency |

## Python and Go parity

Both backends pass the same shared suites. A 169-request differential run (`services/api-go/scripts/compare_backends.py`) found 165 identical and 4 different, all only in error-pointer depth or cosmetics:

| Difference | Python | Go |
| --- | --- | --- |
| Error pointer for pathological site bodies (`1e400`, a lone surrogate, 2000-deep nesting, lowercase `"polygon"`) | `400`, pointer one level up or absent | `400`, exact field |
| Percent-encoded traversal-shaped artifact id sent directly to the API | `404` | `400` |
| Orphan-file sweep | manual | on a timer |
| JSON escaping of `<`, `>`, `&` | as is | `\u003c` (equal after parsing) |

One idle snapshot on a single machine (not a performance claim): the Python image is 232 MB and idles near 52 MiB (API) and 34 MiB (worker); the Go image is 66 MB and idles near 6 MiB each. Request latency was not compared; a loop of `curl` calls mostly measured process start-up, and the workload was a database read.

## What this is not

A single-user local demonstration: no authentication, no multi-tenant isolation, one worker, local artifact storage, no cloud deployment. Limitations and next steps are in [status.md](status.md).
