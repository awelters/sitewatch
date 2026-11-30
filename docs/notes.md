# Notes: provider facts, licensing and tooling findings

Observations that shaped the design. Dates are when they were observed; terms and APIs can change, so re-check before relying on them.

## Planet Sandbox: licence (checked 2026-11-25; not legal advice)

Sources: [Planet Sandbox Data](https://docs.planet.com/data/planet-sandbox-data/), the [PlanetScope Sandbox page](https://docs.planet.com/data/imagery/planetscope/sandbox/), [Planet Terms of Use](https://www.planet.com/terms-of-use/) and the [CC BY-NC 4.0 deed](https://creativecommons.org/licenses/by-nc/4.0/).

- Sandbox Data is made available under CC BY-NC. The Terms say sandbox datasets are subject to the licence assigned to the dataset, not the stricter paid-data licence. That stricter licence still governs any non-sandbox Planet data an account can reach: never put that in the repository.
- CC BY-NC 4.0 allows copying and adapting with credit, a licence link, an indication of changes, no implied endorsement, and **no commercial use**. "Commercial" means use primarily for commercial advantage or monetary compensation; whether a public portfolio or demo qualifies is a grey area the licence does not settle.
- Practice here: provider imagery lives only in `docs/media/planet-sandbox/` with its own notice (source, collection, dates, licence link, changes). The repository's MIT licence does not cover it. Synthetic fixtures are the default for tests and demos.

## Planet Sandbox: what the data was like (human probe runs, 2026-11-25)

Collection `byoc-28eef896-9632-4546-a99e-cea34d74b21e`, served by `services.sentinel-hub.com`, over the probe's small northern Idaho box.

- **Deployment.** The collection exists on the EU API host. A token from that host was accepted by the US host, but Catalog search there returned 404. Leave the token host at `services.sentinel-hub.com`; the US host returned 503 for token requests. The data itself is over Idaho.
- **Coverage.** 219 distinct acquisition dates and 846 scenes between 2022-05-01 and 2023-04-30; 213 of those dates have a footprint containing the whole box.
- **Thin metadata.** Search results carry only `datetime`, `proj:bbox`, `proj:epsg` and `proj:geometry`. There is **no scene-level cloud cover**, so the app shows "Unknown" (never 0%).
- **A footprint does not guarantee a usable image.** One covered date rendered pure white (cloud flagged 100%); another rendered as a featureless haze with the UDM2 `cloud` band at **0%**. Do not equate "0% cloud" with "clear". The contract has no clear-coverage metric; adding one needs a pixel-level quality source.
- **Usable pair:** 2022-05-10 and 2022-09-27 show the same field layout 140 days apart, mostly seasonal change.
- **Not verified:** render georeferencing, colour calibration (the true-colour scale factor is the probe's own), and the ARPS collection `3f605f75-86c4-411a-b4ae-01c896f0e54e` for any particular account.

## Code generation findings

- **datamodel-code-generator** `--strict-types str int float bool` makes Pydantic models reject numeric strings and fractional integers; lax coercion would let Python accept requests Go rejects. Model-only generation is used; full server generation is experimental and was not adopted.
- **Orval (Zod)**: `override.zod.strict.body: true` rejects unknown request properties (responses stay lenient); `dateTimeOptions: { offset: true }` accepts RFC 3339 offsets. The generated Fetch client does not expose required header parameters, so the web client passes `Idempotency-Key` through `options.headers` in one place. A custom mutator rejects non-2xx so failures enter TanStack Query's error state.
- **oapi-codegen**: `nullable-type: true` was tried and not adopted (it makes required-nullable response fields clumsy and adds a dependency). Generated Go carries types, not constraints, so range, enum, required, length and unknown-field rules live in handwritten validation. The geometry union stays raw JSON until `AsPolygon`/`AsMultiPolygon`.
- **sqlc**: an `INSERT ... SELECT` with parameters needs `sqlc.arg(name)::type` casts to get named, typed parameters. Python uses sqlc-gen-better-python (WASM plugin pinned by URL and sha256 in `contracts/db/sqlc.yaml`) with asyncpg.
- **PostGIS**: default `ST_AsGeoJSON` precision (9 decimals) can collapse sub-metre polygons, so queries use 15. The area limit (1 m² to 10,000 km² on the geography) is a database CHECK.

## Integration pitfalls found by running the stack

- The official Postgres image starts a temporary init server on the Unix socket only. A default `pg_isready` healthcheck passes against it and `migrate` then fails with "connection refused". The healthcheck uses TCP (`-h 127.0.0.1`).
- PowerShell reads `-v` as `-Verbose` through a script with `[Parameter]` attributes, so `down -v` silently kept the volume. Use `--volumes`.
- nginx overwrites `X-Request-Id` unless told to forward the client's, and answers bodies over 1 MiB with an HTML 413 where the contract specifies problem JSON.
- FastAPI 0.165 wraps included routers, so `app.routes` no longer exposes per-route methods; the 405 `Allow` header is computed from the router's own routes.
- MUI's default warning orange fails WCAG AA contrast on white (3.1:1), and unnamed loading spinners fail `aria-progressbar-name`; both found by an axe scan.
