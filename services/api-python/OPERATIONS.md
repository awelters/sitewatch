# Operations note: Python API and worker

Everything below is about `services/api-python`. The contracts in `contracts/` are authoritative;
this note records how this implementation behaves. State of knowledge: only the fake provider and
mocked HTTPX have been exercised. No live Planet call has ever been made by this code.

## Processes

| Process | Command (from `services/api-python`) | What it does |
| --- | --- | --- |
| API | `python -m sitewatch api` | FastAPI app under uvicorn on `SITEWATCH_API_HOST:SITEWATCH_API_PORT` (default `127.0.0.1:8000`). Serves the 12 contract operations at the unprefixed contract paths. |
| Worker | `python -m sitewatch worker` | Claims queued comparison jobs, renders both images, publishes the result. One job at a time per process. |

Run exactly one API and its matching worker (the normal Compose configuration enforces this with
fixed container names). Several workers are safe (`FOR UPDATE SKIP LOCKED` plus fenced leases) but
are not part of the supported configuration.

PowerShell, no activation needed:

```powershell
cd services\api-python
$env:SITEWATCH_DATABASE_URL = "postgresql://sitewatch:sitewatch-dev-only@127.0.0.1:5432/sitewatch"
.venv\Scripts\python.exe -m sitewatch api      # terminal 1
.venv\Scripts\python.exe -m sitewatch worker   # terminal 2
```

macOS/Linux: `.venv/bin/python -m sitewatch api` and `... worker`. Hot reload for development:
`python -m uvicorn sitewatch.api.app:create_app --factory --reload`.

**VS Code.** The root `.vscode/launch.json` has "Python API" and "Python worker" configurations that run
`module: sitewatch` with `args: ["api"]` or `["worker"]` against the Compose database.

Container commands (see `compose.yaml`): `["python", "-m", "sitewatch", "api"]` and
`["python", "-m", "sitewatch", "worker"]`. The image contains `fixtures/planet/` at
`/app/fixtures/planet` (or set `SITEWATCH_FIXTURES_DIR`); fake mode refuses to start without it.

## Migration prerequisite

The database must be migrated to **Goose version 3** (`contracts/db/migrations`) before either
process does useful work. The API starts regardless (liveness stays up) but `/health/ready` is
`503 not_ready` until `MAX(version_id) WHERE is_applied` is at least 3. The worker waits (logging
`schema_too_old` / `database_not_ready` every 5 s) and does not claim jobs until the schema is
current. This code never applies migrations.

Worker and database clocks must agree: the API's job insert uses the database's `now()` for
`run_after`, while claims and leases use the worker's clock (all time is passed as a parameter, per
the contract). A worker clock that is behind the database delays new jobs by the difference.

## Configuration (environment variables, prefix `SITEWATCH_`)

| Variable | Default | Meaning |
| --- | --- | --- |
| `PLANET_MODE` | `fake` | `fake` (deterministic, offline) or `live` (Planet Sandbox). Never inferred. |
| `DATABASE_URL` | local dev DSN | asyncpg DSN. Never logged (redacted if it appears in a message). |
| `ARTIFACT_DIR` | `./runtime-data/artifacts` | Root of the local artifact store (git-ignored). |
| `API_HOST`, `API_PORT` | `127.0.0.1`, `8000` | Bind address (the container sets `0.0.0.0`). |
| `LOG_LEVEL` | `INFO` | `DEBUG`, `INFO`, `WARNING`, `ERROR`. JSON lines on stdout. |
| `DB_POOL_MAX_SIZE` | `10` | Pool size (the pool opens lazily: `min_size=0`). |
| `DB_CONNECT_TIMEOUT_SECONDS`, `DB_ACQUIRE_TIMEOUT_SECONDS`, `DB_COMMAND_TIMEOUT_SECONDS` | `5`, `5`, `20` | Bounds on connecting, waiting for a pooled connection and running a statement. |
| `READINESS_TIMEOUT_SECONDS` | `2` | Whole-probe bound for `/health/ready`. |
| `WORKER_POLL_INTERVAL_SECONDS` | `1` | Sleep between empty claims. |
| `WORKER_LEASE_SECONDS` | `60` | Lease granted on each claim and each extension. |
| `WORKER_HEARTBEAT_SECONDS` | `20` | Lease extension period; must be shorter than the lease. |
| `WORKER_SWEEP_INTERVAL_SECONDS` | `10` | How often `FailExpiredExhaustedJobs` runs. |
| `WORKER_SHUTDOWN_GRACE_SECONDS` | `25` | How long a stopping worker waits for the running job. |
| `WORKER_RETRY_BACKOFF_SECONDS` | mode default | Fixed back-off override. Default: 1 s in fake mode, `5 s * 2^(attempt-1)` capped at 120 s live; never less than a provider `Retry-After`. |
| `JOB_MAX_ATTEMPTS` | `3` | Attempts given to new jobs (the contract's value). |
| `FIXTURES_DIR` | repository `fixtures/planet`, else `/app/fixtures/planet` | Fake provider inputs (scenes, PNGs, manifest). |
| `PLANET_CREDENTIALS_FILE` | unset | Live mode only: JSON `{"client_id", "client_secret"}` **outside the repository**. The only credential source; read once at start-up. |
| `LIVE_RENDER_PIXELS`, `LIVE_MAX_SEARCH_PAGES` | `256`, `10` | Live render edge (px, square) and catalog pages per search (100 scenes each). |

`.env.example` lists the shared variables and says which consumers can read a `.env` (the Python backend cannot). Compose also passes `SITEWATCH_API_ADDR`, which this
backend ignores (`API_HOST`/`API_PORT` are used).

## Jobs: leases, fencing, retries

States: `queued -> running -> succeeded | failed`, with `running -> queued` for a scheduled retry.

* **Claim.** `ClaimNextJob` (`FOR UPDATE SKIP LOCKED`) moves a due job (`queued` and `run_after <= now`,
  or `running` with an expired lease and attempts left) to `running`, increments `attempts` and issues a
  fresh `lease_token`. The claim returns before any provider call; **no transaction or pooled
  connection is held while the provider works** (tested).
* **Fencing.** Extending, completing, retrying, failing, writing provenance and writing artifacts
  all require the current token and an unexpired lease. A stale worker's writes affect 0 rows, even
  with the same `lease_owner` label. The stale worker then returns `lease_lost`, deletes the files
  it wrote, and leaves the job to its new owner.
* **Heartbeat.** While rendering, the lease is extended every `WORKER_HEARTBEAT_SECONDS`. If an
  extension affects 0 rows the work is cancelled. Database errors during an extension are retried on
  the next tick; if the lease expires meanwhile, the next fenced write fails and the job is reclaimed.
* **Publication.** One transaction: `UpdateComparisonProvenance` (with `renderedAt`, actual source
  item ids), both `UpsertArtifact` calls, then `CompleteJobSucceeded`. Any 0-row result rolls the
  whole transaction back. Artifacts are invisible until the job has succeeded.
* **Retries.** `upstream_timeout`, `upstream_rate_limited`, `upstream_unavailable`: while
  `attempts < max_attempts` the job returns to `queued` via `ScheduleJobRetry` with a back-off
  (above). On the last attempt it fails with `retryable: true`. Every other failure (`upstream_denied`,
  `processing_failed`, `no_imagery`, `artifact_failed`, `internal_error`) fails at once with
  `retryable: false`. Failure messages are fixed per code; provider bodies and exception text never
  reach the database, the API or the logs.
* **Worker exits.** A worker that dies keeps its lease until it expires; another claim then takes the
  job (`attempts + 1`). If the lease expired on the final attempt nothing can claim it, so the
  periodic sweep (`FailExpiredExhaustedJobs`, also run at start-up) fails it with `internal_error`,
  `retryable: true`.
* **Infrastructure errors** (database connection loss in the middle of a job) are not job failures:
  the worker logs and abandons the attempt, and the lease expiry makes it retryable like a crash.
* **Delivery is at-least-once.** A job may render twice; the attempt number is part of every
  artifact key, so a retry never rewrites bytes behind an exposed id.

Job-state transitions exercised by `tests/integration/test_worker_jobs.py`: queued -> running ->
succeeded; running -> failed (non-retryable); running -> queued (back-off, not claimable early) ->
... -> failed (retries exhausted); stale completion/extension/retry/fail rejected; expiry and
reclaim after a worker exit; final-attempt expiry failed by the sweep; shutdown re-queue; publication
rollback; two workers racing for one job.

## Readiness and liveness

* `GET /health/live` never touches the database or a provider.
* `GET /health/ready` opens a pooled connection and reads the Goose version under
  `READINESS_TIMEOUT_SECONDS`. `200 ready` needs version >= 3; otherwise `503 not_ready` with
  `database: ok|unavailable`, `schemaVersion` (null when unreachable). It makes no vendor call.
* Other endpoints answer a database outage with `503 unavailable` (`Retry-After: 5`) within the
  acquire/connect bounds.

## Artifact storage and cleanup

* Files live under `ARTIFACT_DIR` at `comparisons/<comparisonId>/attempt-<n>/<role>.png`, written to
  a temporary name and renamed into place. Keys are built by the application, validated segment by
  segment (no `..`, absolute paths, separators or odd characters), and re-checked to resolve inside
  the root. At most 5 MiB per file.
* The API serves an artifact only through its opaque id: it looks the id up (succeeded jobs only),
  reads the stored key, re-verifies the SHA-256 against the database row and returns the bytes with
  `Content-Length` and `Cache-Control: public, max-age=31536000, immutable`. A key that fails
  validation, a missing file or a digest mismatch is never served (404 / 500 `internal_error`).
* The worker deletes the files of an attempt that failed, was cancelled or lost its lease.
* **Orphans** can remain after a hard crash between writing and publishing (or a rolled-back
  publication that could not delete). They are unreferenced `attempt-<n>` directories. The contract
  has a `ListArtifactStorageKeys` query (the Go worker uses it for an automatic sweep); this worker
  has no sweeper yet, so to clean up, remove `attempt-*` directories whose files are not named by
  `artifacts.storage_key`.

## Shutdown

* API: uvicorn stops accepting connections and waits up to 20 s for in-flight requests (SIGINT/SIGTERM;
  Ctrl+C or Ctrl+Break on Windows).
* Worker: on SIGINT/SIGTERM/SIGBREAK it stops claiming, lets the current job finish for
  `WORKER_SHUTDOWN_GRACE_SECONDS`, then cancels it. A cancelled job is returned to the queue at once
  (`ScheduleJobRetry` with `run_after = now`, if attempts remain) and its files are removed; at
  max attempts it is failed by the sweep after the lease expires. A hard kill (or Windows
  `Stop-Process`) skips all of this and relies on lease expiry.

## Logging

JSON lines on stdout (structlog). Every request line carries `request_id` (the valid
`X-Request-Id`, else generated); worker lines carry `job_id` and `attempt`. A redaction processor
removes values under sensitive keys (authorization, token, secret, password, api key, cookie,
credential, database_url, signature) and scrubs bearer/basic credentials, signed-URL query
parameters and DSN passwords from any string. Request/response bodies and provider responses are
not logged. Library loggers (uvicorn, asyncpg, httpx) pass through the same redactor; httpx request
logging is lowered to WARNING so URLs are not printed.

## Live mode (human-run only)

`SITEWATCH_PLANET_MODE=live` with `SITEWATCH_PLANET_CREDENTIALS_FILE` pointing outside the repository
uses the Sandbox adapter: EU host `services.sentinel-hub.com` only, collection
`byoc-28eef896-9632-4546-a99e-cea34d74b21e`, Catalog `intersects` search (`Accept: application/geo+json`,
newest-first `context.next` paging, at most `LIVE_MAX_SEARCH_PAGES` pages) and Processing true-colour
PNG renders (`Accept: image/png`) of the site's bounding box in a narrow time window around the
scene's acquisition time. Provenance carries `planet_sandbox`, the CC-BY-NC-4.0 licence and the
attribution string. Bounded retries honour `Retry-After` up to 5 s; longer waits are reported to the
caller. Tokens are cached in memory and never logged. This path has only been tested against mocked
HTTPX.

## Running the shared HTTP cases

```powershell
cd services\api-python
.venv\Scripts\python.exe scripts\run_shared_cases.py            # all scenarios
.venv\Scripts\python.exe scripts\run_shared_cases.py --scenario health --keep
```

The script starts a throwaway PostGIS (random container name, removed afterwards; or `--admin-url`),
migrates it with `goose`, starts the API and worker as subprocesses in fake mode, runs
`tests/api/http_runner.py` and `pytest -c tests/api/pytest.ini tests/api`, then stops everything.
The pytest suite's database tests use Testcontainers the same way (they skip with a message when Docker
is unavailable); set `SITEWATCH_TEST_DATABASE_URL` to an admin URL to reuse a server instead.

## Known limitations

* One job at a time per worker process; no per-site concurrency limits or priorities.
* No authentication (the review actor is the fixed label `local-demo-user`).
* Artifact cleanup of crash orphans is manual (see above); the store is a local directory, not an
  object store.
* Live search cannot filter by cloud cover (the Sandbox catalog has none) and returns newest-first
  pages that the service re-sorts oldest-first, so an interval with more scenes than
  `LIVE_MAX_SEARCH_PAGES * 100` is rejected with a request to narrow it rather than silently losing
  the oldest scenes. Live renders are square pixels over the site's bounding box and are unverified
  for georeferencing and large sites; a window of one second around the catalog time is assumed to
  select the requested acquisition (unconfirmed).
* A review allocated but not yet committed may be missed by a concurrent reader (documented
  contract behavior).
* Clock skew between workers and the database delays or advances job claims (see above).
