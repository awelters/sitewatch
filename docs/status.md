# Status: what was verified, what was not, and what is next

A snapshot, not a guarantee. Commands are in [development.md](development.md). The `check` figures are from the most recent full run (2026-11-30); the Compose, browser and live runs were done on 2026-11-29. All on Windows 11, Docker 29.9 on Rancher Desktop, amd64.

## Verified by running it

| Area | Result |
| --- | --- |
| `scripts\check.ps1` (full) | Passed: codegen regenerates with **no diff**; web check, typecheck, **181 tests**, build; Python ruff, mypy, **305 tests** (95% coverage); schema cases **64**; HTTP-case static checks **167**; Go vet, golangci-lint **0 issues**, `go test`; probe, fixture and Compose-preflight tests; credential scan (0 findings); PostGIS suites for Go, Python and cross-language; Go service tests against PostGIS |
| Compose, both backends, from an empty database volume | Healthy; shared API cases **177 passed** through the nginx proxy; **6 Playwright flows passed** (happy path with review and reload, server-side geometry rejection, provider denial, failed job, worker downtime and recovery, accessibility scan) |
| Python versus Go differential run | 169 requests, 4 differences (see [architecture.md](architecture.md)) |
| Dependency audits | `pip-audit`, `govulncheck`, `npm audit`: no findings |
| Request-id correlation, artifact access | A client `X-Request-Id` survives the proxy and appears in the API log; unknown, malformed and traversal-shaped artifact ids return problem JSON; a real artifact is served with its digest as `ETag` |
| Live Planet Sandbox | Run once by hand with the Go backend: search over the probe box, two renders, a recorded review ([live-demo.md](live-demo.md)). No automated test calls Planet |

## Not verified

- **CI runners.** `.github/workflows/ci.yml` and its setup action exist; Linux results are not recorded here. Check the latest run.
- **Linux, macOS, Apple Silicon, arm64.** Only Windows was exercised. The PostGIS image is amd64 only. The POSIX scripts were syntax-checked, and `scripts/e2e.sh` ran once under Git Bash on Windows, which is not Linux.
- **A hard kill mid-job.** Recovery is demonstrated by stopping the worker. Lease expiry, fencing and reclaim are tested at the SQL and service level with a controllable clock, not by killing a container during a render.
- **The Python live path**, render georeferencing against a known feature, and trial expiry or credits.
- **Go `-race` on Windows** (no cgo); run in the pinned Linux Go image only.
- **Screen readers, manual keyboard audit, non-Chromium browsers, image vulnerability scanning, performance under load.** The accessibility check is an automated axe subset.

## Known limitations

- Single user, no authentication, one worker, local artifact storage.
- The contract has no clear-coverage-over-the-site metric; only whole-scene cloud cover, which the Sandbox collection does not report.
- A live search covers at most 10 pages of 100 scenes and is rejected beyond that.
- The Orval client does not generate the `Idempotency-Key` header argument; the web client passes it through `options.headers`.
- `fake-outcome:missing-artifacts` is a mock-only trigger (browser mocks), not a backend one.
- The web bundle is one 894 kB chunk.

## Possible next steps

1. Confirm CI is green on Linux and fix whatever the runners reveal.
2. A container-level hard-kill recovery test (for example with a deliberately slow fake render).
3. Align error pointers for pathological site bodies, or specify them as best-effort in the contract.
4. A pixel-level clear-coverage metric in the contract.
5. Authentication and per-user sites; object storage for artifacts; several workers with a fairness policy.
6. Route-level code splitting; generated `Idempotency-Key` support in the client.
