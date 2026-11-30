# Contracts

The authoritative, hand-authored sources. Everything generated from them is derived output.

| Path | What it is |
| --- | --- |
| `api/openapi.yaml`, `api/components/*.yaml` | OpenAPI 3.1 contract (12 operations, named schemas, examples) |
| `api/redocly.yaml` | Redocly lint rules (must lint with **zero** problems) |
| `api/dist/openapi.yaml` | **Generated** bundle; the single input of every generator |
| `db/migrations/*.sql` | Goose migrations, the only schema owner. `00001` creates `sites`; `00002` upgrades it and adds the rest; `00003` hardens jobs, areas, idempotency keys and review ordering |
| `db/queries/*.sql` | Named, parameterized queries using native `$1, $2` placeholders |
| `db/sqlc/postgis_stubs.sql` | sqlc-only declarations of PostGIS functions. Never applied to a database |
| `db/sqlc.yaml` | Both consumer targets: Go (pgx/v5) and Python (asyncpg), same schema and same queries |

## Regenerate

```powershell
scripts\codegen.ps1           # macOS/Linux: scripts/codegen.sh
scripts\codegen.ps1 -Check    # regenerate, then fail if ANY generated file changed
```

Outputs (never hand-edit; each carries a generated-code marker and is marked `linguist-generated`):
`contracts/api/dist/`, `apps/web/src/generated/`, `services/api-go/internal/httpapi/apigen/`,
`services/api-go/internal/db/dbgen/`, `services/api-python/src/sitewatch/generated/`.

The driver verifies the pinned tool versions in `tools/versions.json` first (a different version
would make "no diff" meaningless). Install once with `npm ci` in `tools/codegen` (bootstrap does it).

## Conventions that bind implementers

- Optional properties are **omitted** when absent; properties that can be `null` on a response are
  **always present** (`null`). On REQUESTS, `SiteCreate.description` and `ReviewCreate.note` are
  optional **and nullable**: omitting them and sending `null` mean the same ("none") and both are
  stored and returned as `null`; an empty string is a real value. Every other request property is
  non-nullable (`null` is `400`). Required-nullable response properties: `Site.description`,
  `Review.note`, `Scene.cloudCoverPercent` and the nullable `Job` fields.
- Request bodies reject unknown properties (`additionalProperties: false`) and never coerce types
  (`"20"` is not an integer, `"-93.3"` is not a number). The generated Python models use strict
  primitives and the generated Zod bodies are `.strict()`; the Go backend must configure its JSON
  decoder with `DisallowUnknownFields` and validate ranges, lengths and enums by hand.
- Collections are `[]`, never `null`. Unknown cloud cover is `null`, never `0`.
- Timestamps in responses are UTC RFC 3339 with `Z`. Timestamps in requests may carry any RFC 3339
  offset and are normalized to UTC; a time without a zone, or a bare date, is `400`. The date and
  time are separated by `T` or `t`, the zone is `Z`, `z` or `+hh:mm`/`-hh:mm` (so `+0200` and a
  space separator are `400`). Identifiers are
  UUIDs (any letter case accepted, lowercase hyphenated returned). Numbers are `double` (Go `float64`).
- Errors: every non-2xx body is `application/problem+json` (`Problem`) with `status` equal to the HTTP
  status. `validation_failed` lists `errors[].pointer`: an RFC 6901 pointer into the body (`/name`,
  `/geometry/...`, `/endTime`) or the bare parameter/header name (`limit`, `cursor`, `siteId`,
  `Idempotency-Key`). Geometry rule violations use `/geometry` (or a deeper pointer). A malformed,
  empty, non-object or over-1-MiB body is `validation_failed` without a pointer. `X-Request-Id`
  is echoed as `requestId` when it is 8-128 characters of `[A-Za-z0-9._-]`, otherwise one is generated.
- Geometry crosses the database boundary as GeoJSON **text**, written and read with full precision
  (`ST_AsGeoJSON(geom, 15)`); the database always returns a `MultiPolygon`. **Single definition of
  each geometry rule** (`400 validation_failed`, pointer `/geometry`):
  - JSON Schema (structure): Polygon/MultiPolygon only, at least 4 positions per closed ring, at most
    1000 positions per ring, 20 rings per polygon, 20 polygons, 2D positions only.
  - API code, identical in both backends: unclosed ring, longitude/latitude outside -180..180 /
    -90..90 (the bounds themselves are valid, so a vertex on 180 or on a pole is accepted), any ring
    edge whose consecutive longitudes differ by MORE than 180 degrees (exactly 180 is allowed), more
    than 5,000 positions in total, request bodies over 1 MiB.
  - Database `CHECK`s (so backends cannot disagree; map the violation to `400`): valid and
    non-empty geometry, which covers self-intersection and holes outside their exterior
    (`sites_geom_valid`), coordinate range (`sites_geom_range`), and a geodesic area between 1 m2 and
    10,000 km2 (`sites_area_range`, PostGIS `ST_Area` on `geography`, WGS84 spheroid). Backends never
    compute area themselves.
  - Ring winding and vertex order are preserved as submitted (both windings are accepted). A Polygon
    is returned as a one-polygon MultiPolygon.
  - Scene footprints are provider data, not AOIs: no area limit and no antimeridian rule (a provider
    footprint that crosses 180 is split there); they only have to be valid and in range.
- Generated Go structs carry types, not constraints (`tests/contract/schema-cases.json` pins which
  violations Go catches; the geometry union keeps raw JSON until `AsPolygon`/`AsMultiPolygon`).
  Go must add handwritten validation for ranges, enums, lengths, required fields and unknown fields.

- **Comparison creation and idempotency.** `POST /comparisons` requires exactly one
  `Idempotency-Key` header (8-128 characters of `[A-Za-z0-9._~-]`; missing, malformed or duplicated is
  `400`, pointer `Idempotency-Key`). The key is global to the deployment. The canonical request is
  `{"siteId","beforeSceneId","afterSceneId"}` with lowercase hyphenated UUIDs; `request_hash` is the
  lowercase-hex SHA-256 of its compact JSON (keys in that order, no whitespace). Validation order:
  header, body shape, unknown site/scene (`404`), then identical scenes / `beforeSceneId` not strictly
  earlier than `afterSceneId` / a scene whose footprint does not intersect the site (`400` with
  pointer `/afterSceneId` or `/beforeSceneId`). A rejected request never consumes its key. Then:
  `BEGIN; CreateComparison` (`ON CONFLICT DO NOTHING`); a returned row means create the job in the
  same transaction and `COMMIT`; no row means roll back, read `GetComparisonByIdempotencyKey` and
  compare `request_hash` (equal: `202` with the SAME `jobId`/`comparisonId` and the job's current
  `state`; different: `409 idempotency_conflict`). A concurrent duplicate waits for the first
  transaction and then takes the replay path, so exactly one comparison and one job exist per key.
- **Jobs are at-least-once with fenced leases.** Every claim gets a new `lease_token`. A worker may
  extend, complete, retry or fail a job, and write its artifacts and provenance, only while it holds
  the CURRENT token and the lease has not expired; otherwise the query affects 0 rows (or returns no
  row), even if another claim used the same owner label. All time is passed as a parameter. A worker
  publishes its result in ONE transaction: `UpdateComparisonProvenance` (with `renderedAt`), both
  `UpsertArtifact` calls, then `CompleteJobSucceeded`, which succeeds only if all of that is present.
  Artifacts are invisible until the job has succeeded and cannot change afterwards, and
  `artifacts.storage_key` must include the attempt so a retry never rewrites bytes behind an
  exposed id. Retryable failures (`upstream_timeout`, `upstream_rate_limited`, `upstream_unavailable`)
  go back to `queued` with `ScheduleJobRetry` until `max_attempts` (3); others fail at once with
  `retryable: false`. A lease that expires on the final attempt is failed with `FailExpiredExhaustedJobs`.
  `CreateJob` takes `run_after` from the caller's clock (the same clock claims use), so clock skew
  between a host and the database cannot shift a job's first claim. A crash can leave an artifact file
  that no row references; `ListArtifactStorageKeys` returns every referenced key so a sweep can delete
  files that are absent from it and older than a grace period.
- **Cursors and methods.** A cursor is opaque and bound to the normalized query that produced it
  (path ids and filters, and for search the interval, `maxCloudCover` and site), but NOT to `limit`:
  the client may change the page size between pages. A cursor that does not decode or does not match is
  `400 validation_failed` with pointer `cursor` (query parameter) or `/cursor` (body). An unsupported
  HTTP method on a known path is `405 validation_failed` with an `Allow` header listing every method
  the path supports (`GET, POST` for `/sites`), as `application/problem+json`.
- **Reviews** are append-only and ordered by a database sequence (`reviews.seq`), newest first.
  `Comparison.reviews` is the first page (at most 20) and `reviewCount` the total;
  `GET /comparisons/{id}/reviews` pages through every review (`limit` 1-100, opaque `cursor` over `seq`).
  A review allocated but not yet committed may be missed by a concurrent reader and appears on the next
  read. A scene referenced by a comparison keeps its `acquired_at` and footprint (a later search only
  refreshes cloud cover and metadata).
- **Fake data mode.** The default provider is deterministic and offline, and returns the six scenes
  in `fixtures/planet/scenes.json` whose footprint intersects the site, oldest first, filtered by
  `maxCloudCover` (unknown cloud cover is kept) and the search interval. Provider outcomes are
  triggered by the SITE NAME, exactly (names are user data only in fake mode):

  | Site name | Search | Comparison job |
  | --- | --- | --- |
  | `fake-outcome:access-denied` | `502 upstream_denied` | n/a |
  | `fake-outcome:rate-limited` | `429 upstream_rate_limited`, `Retry-After: 2`, `retryAfterSeconds: 2` | n/a |
  | `fake-outcome:timeout` | `504 upstream_timeout` | n/a |
  | `fake-outcome:empty-results` | `200` with `items: []` | n/a |
  | `fake-outcome:processing-failed` | normal | fails at once, `processing_failed`, not retryable, 1 attempt |
  | `fake-outcome:render-denied` | normal | fails at once, `upstream_denied`, not retryable, 1 attempt |
  | `fake-outcome:render-timeout` | normal | 3 attempts, then `upstream_timeout`, retryable |
  | `fake-outcome:render-rate-limited` | normal | 3 attempts, then `upstream_rate_limited`, retryable |

  Retry back-off in fake mode is 1 second. Any other name behaves normally; a successful comparison
  renders two 128x128 PNGs from `fixtures/planet/images/` with the fixture bounds.
- **Shared tests are the definition of done** and must pass unchanged against both backends:
  `tests/contract/schema-cases.json` (generated types), `tests/api/http-cases.json` run by
  `tests/api/http_runner.py` against a live backend in fake mode
  (`SITEWATCH_API_URL=http://127.0.0.1:8000 python -m pytest -c tests/api/pytest.ini tests/api`), and
  `tests/db/run.py` (generated queries against real PostGIS, including real concurrency).
- The browser calls `/api/...`; the dev proxy and nginx strip `/api` before forwarding, so the
  backends serve the paths exactly as written in the contract (`/sites`, `/health/live`, ...).

## Changing a contract

Contract files are shared by every consumer, so change them deliberately and in one commit:

1. Write the smallest concrete change and the use case that needs it.
2. Edit `contracts/**`. Schema changes are a **new, higher-numbered** migration; never edit an applied one.
3. Regenerate with `scripts\codegen.ps1` and review the diff of every generated file; an unexpected diff is a generator or contract problem, not something to fix by hand.
4. Update the shared cases in `tests/` and both backends so the behavior stays identical.
5. Run `scripts\check.ps1` (includes `tests/db/run.py` against real PostGIS) and commit the contract, migration, generated outputs, tests and implementation together.
