# Discussion guide

A short walkthrough and a set of questions for a technical conversation about the project. Everything shown is synthetic by default and labelled as such.

## Seven-minute walkthrough

Start the stack beforehand (`scripts\compose.ps1 python up --build -d --wait`) and keep [screenshots/](screenshots) open as a fallback.

| Time | Say and show |
| --- | --- |
| 0:00-1:00 **The problem** | A reviewer watches sites over time. They find imagery for a site, compare two dates, and record a judgement that survives a refresh. It is a review aid, not a change detector. Point at the "Demo data, not satellite imagery" banner |
| 1:00-2:30 **The flow** | Create a site (Fill in example), search scenes ("Unknown" cloud cover is not 0%), pick scene 0001 before and 0005 after, start the comparison, watch *Queued, Running, Succeeded*. Show both images, bounds, provenance and attribution. Add a review and reload |
| 2:30-3:45 **Boundaries** | Open `contracts/api/` and one query in `contracts/db/queries/`. They are the sources of truth; Go, Python and the TypeScript client are generated from them or checked against them (`node tools/codegen/generate.mjs --check`). Row models and API models are separate on purpose |
| 3:45-5:15 **A design tradeoff** | Jobs in PostgreSQL instead of a queue: fenced leases, one publication transaction, idempotency keys. Cost: polling, one worker, a database that is also a scheduler. Benefit: crash recovery and replay behavior you can test with SQL and a fake clock |
| 5:15-6:15 **A failure and recovery** | Create a site named `fake-outcome:processing-failed` to show a visible failure code. Then `docker compose --profile python stop worker-python`, start a comparison, show it stays Queued, restart the worker and watch it finish |
| 6:15-7:00 **Interchangeability and evidence** | `scripts\compose.ps1 python down`, then `go up`: same data, same UI, same shared tests. Show the parity section of [architecture.md](architecture.md) and [status.md](status.md), including what was not verified |

For a live comparison with real imagery, see [live-demo.md](live-demo.md). Keep observed image differences separate from claims about their cause: seasonality, viewing geometry, clouds, shadows and processing all change an image.

## Questions worth discussing

1. Why is the OpenAPI file authoritative, and how is drift detected?
2. Why Python first? What does the Go version compare fairly, and what does it not?
3. What code is generated, and where do validation, authorization, transactions and business rules live?
4. How do you show that a Python SQL generator handles PostGIS rather than just emitting files?
5. How do SRID, coordinate order, map projection and area units affect correctness?
6. What happens if the worker crashes after a provider render but before committing its result?
7. How are 429s, empty results, expired credentials and missing quality metadata handled?
8. Why are images outside PostgreSQL while their references and provenance are inside?
9. Which state belongs in the URL, component state, Redux and TanStack Query?
10. What would change for authenticated users, several workers, cloud hosting and object storage?
11. How were AI-assisted contributions constrained and reviewed? Which mistakes did the shared tests catch (for example Python accepting inputs Go rejected)?
12. What would you remove if the delivery time were cut in half?

Keep any performance comparison evidence-based: development experience, generated-code ergonomics, start-up behavior, memory, and latency under the same workload. Do not attribute database or network latency to the implementation language without controlling the workload.
