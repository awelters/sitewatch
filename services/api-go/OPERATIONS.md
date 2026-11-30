# Operations note: Go API and worker

Everything below is about `services/api-go`. The contracts in `contracts/` are authoritative; this
note records how this implementation behaves. State of knowledge: only the fake provider, mocked
`http.RoundTripper`s and `httptest` servers have been exercised. No live Planet call has ever been
made by this code.

## Processes

| Process | Command (from `services/api-go`) | What it does |
| --- | --- | --- |
| API | `go run ./cmd/api` (binary `api`) | Chi router over the oapi-codegen strict server on `SITEWATCH_API_ADDR` (default `127.0.0.1:8000`). Serves the 12 contract operations at the unprefixed contract paths. |
| Worker | `go run ./cmd/worker` (binary `worker`) | Claims queued comparison jobs, renders both images, publishes the result. One job at a time per process. |

Run exactly one API and its matching worker (the Compose configuration enforces this with fixed
container names). Several workers are safe (`FOR UPDATE SKIP LOCKED` plus fenced leases) but are not
part of the supported configuration. The binaries take no arguments and no flags; all configuration is
environment variables. `go build -o bin/ ./cmd/api ./cmd/worker` writes `bin/api(.exe)` and
`bin/worker(.exe)` (git-ignored).

```powershell
cd services\api-go
$env:SITEWATCH_DATABASE_URL = "postgres://sitewatch:sitewatch-dev-only@127.0.0.1:5432/sitewatch?sslmode=disable"
go run .\cmd\api       # terminal 1
go run .\cmd\worker    # terminal 2
```

**Local `.env` (development only).** `SITEWATCH_DOTENV=path\to\file.env` makes both binaries load that
file with `godotenv` before reading the environment; variables already set win. Nothing is loaded
without the flag, and containers never set it.

**VS Code.** The root `.vscode/launch.json` has "Go API" and "Go worker" configurations with the database
URL for the Compose database.

Container commands (see `compose.yaml` and `infra/api-go.Dockerfile`): `["api"]` and `["worker"]`. The
image contains `fixtures/planet/` at `/app/fixtures/planet` (or set `SITEWATCH_FIXTURES_DIR`); fake mode
refuses to start without it. The image runs as UID 10001 and `/data/artifacts` is created and owned by
that user before the volume is mounted.

## Migration prerequisite

The database must be migrated to **Goose version 3** (`contracts/db/migrations`) before either process
does useful work. The API starts regardless (the pool connects lazily and liveness stays up) but
`/health/ready` is `503 not_ready` until `MAX(version_id) WHERE is_applied` is at least 3. The worker
waits (logging `database_not_ready` / `schema_too_old` every 5 s) and does not claim jobs until the
schema is current. This code never applies migrations and never creates extensions; the runtime role
needs only ordinary table privileges.

The API, the worker and the database use one time base for job scheduling: `CreateJob`'s `run_after`,
claims, leases and results all take the application clock (`time.Now().UTC()` of the process doing the
work), so clock skew between a host and the database cannot shift a first claim. Two hosts whose clocks
disagree still disagree about lease expiry by that much.

## Configuration (environment variables, prefix `SITEWATCH_`)

| Variable | Default | Meaning |
| --- | --- | --- |
| `PLANET_MODE` | `fake` | `fake` (deterministic, offline) or `live` (Planet Sandbox). Never inferred. |
| `DATABASE_URL` | local dev DSN | pgx connection URL. Held in a type that prints `[redacted]`; scrubbed from log text. |
| `ARTIFACT_DIR` | `./runtime-data/artifacts` | Root of the local artifact store (git-ignored). |
| `API_ADDR` | `127.0.0.1:8000` | Listen address (the container sets `0.0.0.0:8000`). `API_HOST`/`API_PORT` (Python) are ignored. |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error`. JSON lines on stdout. |
| `DB_POOL_MAX_SIZE` | `10` | Pool size; the pool opens lazily (`MinConns` 0). |
| `DB_CONNECT_TIMEOUT_SECONDS` | `5` | Bound on establishing a connection. |
| `DB_COMMAND_TIMEOUT_SECONDS` | `20` | Server-side `statement_timeout` of every pooled connection. |
| `REQUEST_TIMEOUT_SECONDS` | `20` | Deadline of one API request, including its database work. |
| `READINESS_TIMEOUT_SECONDS` | `2` | Whole-probe bound for `/health/ready`. |
| `WORKER_POLL_INTERVAL_SECONDS` | `1` | Sleep between empty claims. |
| `WORKER_LEASE_SECONDS` | `60` | Lease granted on each claim and each extension. |
| `WORKER_HEARTBEAT_SECONDS` | `20` | Lease extension period; must be shorter than the lease. |
| `WORKER_SWEEP_INTERVAL_SECONDS` | `10` | How often `FailExpiredExhaustedJobs` runs (also at start-up). |
| `WORKER_SHUTDOWN_GRACE_SECONDS` | `25` | How long a stopping worker waits for the running job. |
| `WORKER_RETRY_BACKOFF_SECONDS` | mode default | Fixed back-off override. Default: 1 s in fake mode, `5 s * 2^(attempt-1)` capped at 120 s live; never less than a provider `Retry-After`. |
| `JOB_MAX_ATTEMPTS` | `3` | Attempts given to new jobs (the contract's value). |
| `ORPHAN_SWEEP_INTERVAL_SECONDS`, `ORPHAN_SWEEP_GRACE_SECONDS` | `3600`, `3600` | How often the worker deletes artifact files no row references, and how old they must be first. |
| `FIXTURES_DIR` | repository `fixtures/planet` (found by walking up from the working directory or the executable), else `/app/fixtures/planet` | Fake provider inputs (scenes, PNGs, manifest). |
| `PLANET_CREDENTIALS_FILE` | unset | Live mode only: JSON `{"client_id", "client_secret"}` **outside the repository**. The only credential source; read once at start-up. |
| `LIVE_RENDER_PIXELS`, `LIVE_MAX_SEARCH_PAGES` | `256`, `10` | Live render edge (px, square) and catalog pages per search (100 scenes each). |
| `DOTENV` | unset | Path of a `.env` file to load (development only). |

Invalid values (a heartbeat not shorter than the lease, a non-positive interval, an unknown mode) stop
the process with exit code 1 before anything connects.

## Jobs: leases, fencing, retries

States: `queued -> running -> succeeded | failed`, with `running -> queued` for a scheduled retry.

* **Claim.** `ClaimNextJob` (`FOR UPDATE SKIP LOCKED`) moves a due job (`queued` and `run_after <= now`,
  or `running` with an expired lease and attempts left) to `running`, increments `attempts` and issues a
  fresh `lease_token`. The claim returns before any provider call; **no transaction or pooled
  connection is held while the provider works** (tested against `pg_stat_activity`).
* **Fencing.** Extending, completing, retrying, failing, writing provenance and writing artifacts all
  require the current token and an unexpired lease. A stale worker's writes affect 0 rows, even with the
  same `lease_owner` label. The stale worker then returns `lease_lost`, deletes the files it wrote, and
  leaves the job to its new owner.
* **Heartbeat.** A goroutine tied to the work's context extends the lease every
  `WORKER_HEARTBEAT_SECONDS`. If an extension affects 0 rows the work's context is canceled (the
  in-flight provider request is aborted) and the attempt ends as `lease_lost`. A database error during
  an extension is logged and retried on the next tick.
* **Publication.** One transaction: `UpdateComparisonProvenance` (with `renderedAt` and the actual
  source item ids), both `UpsertArtifact` calls, then `CompleteJobSucceeded`. Any 0-row result rolls
  the whole transaction back. Artifacts are invisible until the job has succeeded.
* **Retries.** `upstream_timeout`, `upstream_rate_limited`, `upstream_unavailable`: while
  `attempts < max_attempts` the job returns to `queued` via `ScheduleJobRetry` with a back-off (above).
  On the last attempt it fails with `retryable: true`. Every other failure (`upstream_denied`,
  `processing_failed`, `no_imagery`, `artifact_failed`, `internal_error`) fails at once with
  `retryable: false`. Failure messages are fixed per code; provider bodies and error text never reach
  the database or the API.
* **Worker exits.** A worker that dies keeps its lease until it expires; another claim then takes the
  job (`attempts + 1`). If the lease expired on the final attempt nothing can claim it, so the periodic
  sweep (`FailExpiredExhaustedJobs`, also run at start-up) fails it with `internal_error`,
  `retryable: true`.
* **Infrastructure errors** (connection loss, timeouts, server shutdown while a job runs) are not job
  failures: the worker logs and abandons the attempt, and lease expiry makes it retryable like a crash.
* **Delivery is at-least-once.** A job may render twice; the attempt number is part of every artifact
  key (`comparisons/<id>/attempt-<n>/<role>.png`), so a retry never rewrites bytes behind an exposed id.

## Readiness and liveness

* `GET /health/live` never touches the database or a provider.
* `GET /health/ready` reads the Goose version under `READINESS_TIMEOUT_SECONDS`. `200 ready` needs
  version >= 3; otherwise `503 not_ready` with `database: ok|unavailable` and `schemaVersion` (null when
  unreachable; `0` when `goose_db_version` does not exist). It makes no vendor call and sends
  `Cache-Control: no-store`.
* Other endpoints answer a database outage or an expired request deadline with `503 unavailable`
  (`Retry-After: 5`); unexpected errors are a safe `500 internal_error` (details only in the log).

## Artifact storage and cleanup

* Files live under `ARTIFACT_DIR`, written to a temporary name and renamed into place. Every operation
  goes through `os.Root`, and keys are additionally validated segment by segment (no `..`, absolute
  paths, separators or odd characters). At most 5 MiB per file.
* The API serves an artifact only through its opaque id: it looks the id up (succeeded jobs only), reads
  the stored key, re-verifies the SHA-256 against the database row and returns the bytes with
  `Content-Length`, `Cache-Control: public, max-age=31536000, immutable`, `ETag` and
  `X-Content-Type-Options: nosniff`. A missing file is `404`, a digest mismatch a safe `500`.
* The worker deletes the files of an attempt that failed, was canceled or lost its lease.
* **Orphans** can remain after a hard crash between writing and publishing. The worker lists every
  referenced key (`ListArtifactStorageKeys`) and deletes unreferenced files older than
  `ORPHAN_SWEEP_GRACE_SECONDS`, at start-up and every `ORPHAN_SWEEP_INTERVAL_SECONDS`.

## Shutdown

* API: on SIGINT/SIGTERM (Ctrl+C or Ctrl+Break on Windows) the server stops accepting connections and
  waits up to 20 s for in-flight requests, then exits 0.
* Worker: it stops claiming, lets the current job finish for `WORKER_SHUTDOWN_GRACE_SECONDS`, then
  cancels it. A canceled job is returned to the queue at once (`ScheduleJobRetry` with `run_after =
  now`, if attempts remain) and its files are removed; at max attempts it is failed by the sweep after
  the lease expires. A hard kill skips all of this and relies on lease expiry.

## Logging

JSON lines on stdout (`log/slog`). Every request line carries `request_id` (the valid `X-Request-Id`,
else generated); worker lines carry `job_id` and `attempt`. A `ReplaceAttr` hook redacts values under
sensitive keys (authorization, token, secret, password, api key, cookie, credential, database_url,
signature) and scrubs bearer/basic credentials, signed-URL query parameters, DSN passwords and
`password=`/`secret=` pairs from any string and any logged error. Request and response bodies and
provider responses are not logged. Query strings are not logged.

## Live mode (human-run only)

`SITEWATCH_PLANET_MODE=live` with `SITEWATCH_PLANET_CREDENTIALS_FILE` pointing outside the repository
uses the Sandbox adapter: EU host `services.sentinel-hub.com` only, collection
`byoc-28eef896-9632-4546-a99e-cea34d74b21e`, Catalog `intersects` search (`Accept: application/geo+json`,
`context.next` paging, at most `LIVE_MAX_SEARCH_PAGES` pages) and Processing true-colour PNG renders
(`Accept: image/png`) of the site's bounding box in a one-second window around the scene's acquisition
time. Provenance carries `planet_sandbox`, `CC-BY-NC-4.0` and the attribution string. The HTTP client
has a 30 s timeout, a 5 s dial timeout, at most 4 connections per host and never follows redirects.
Bounded retries (2) honour `Retry-After` up to 5 s; longer waits are reported to the caller. The
bearer token is cached in memory, refreshed once on 401/403, and never logged. Statuses map to the
contract codes (401/403 denied, 429 rate limited, 408/504 timeout, 5xx unavailable, other 4xx
unavailable for search and `processing_failed` for renders). A caller's canceled context aborts the
in-flight request and is not reported as an upstream failure. This path has only been tested against
mocked `RoundTripper`s and `httptest` servers.

## Running the shared HTTP cases and the database tests

```powershell
# from the repository root; the venv is only the Python that runs the shared cases
services\api-python\.venv\Scripts\python.exe services\api-go\scripts\run_shared_cases.py   # all scenarios
services\api-python\.venv\Scripts\python.exe services\api-go\scripts\run_db_tests.py       # go test ./... on PostGIS
services\api-python\.venv\Scripts\python.exe services\api-go\scripts\run_db_tests.py --race # same, with -race in Docker
services\api-python\.venv\Scripts\python.exe services\api-go\scripts\compare_backends.py    # Go vs Python edge cases
```

* `run_shared_cases.py` starts a throwaway PostGIS (random container name, always removed; or
  `--database-url` for an existing migrated database), migrates it with `goose`, builds and starts
  `api` and `worker` as separate processes in fake mode, runs `tests/api/http_runner.py` and
  `pytest -c tests/api/pytest.ini tests/api`, stops both with Ctrl+Break (SIGTERM on POSIX) and checks
  that each exited 0 after logging its graceful stop.
* `run_db_tests.py` sets `SITEWATCH_TEST_DATABASE_URL` for `go test`. Without that variable the
  database-backed tests skip with an explicit message. `--race` runs the same tests inside the pinned
  `golang` image with gcc added, because the race detector needs cgo and a plain Windows host has no C
  compiler.
* `compare_backends.py` starts both backends on separate databases of one PostGIS and diffs ~170
  edge-case requests (status, problem code, error pointers, contract headers, JSON structure).

## Known limitations

* One job at a time per worker process; no per-site concurrency limits or priorities.
* No authentication (the review actor is the fixed label `local-demo-user`).
* The artifact store is a local directory, not an object store; its orphan sweep is time based.
* Live search cannot filter by cloud cover (the Sandbox catalog has none), rejects intervals with more
  scenes than `LIVE_MAX_SEARCH_PAGES * 100` rather than losing the oldest ones, and live renders are
  unverified for georeferencing, large sites and the one-second selection window.
* A review allocated but not yet committed may be missed by a concurrent reader (documented contract
  behavior).
* `database/sql`, ORMs and handwritten SQL are not used by the application; the test helpers use
  `database/sql` only to let Goose apply the migrations.
