# Repository guidance

Read `AGENTS.md` first, then `docs/architecture.md` and `contracts/README.md`.

This is a contract-first React, Python, Go and PostgreSQL/PostGIS project. The OpenAPI and SQL contracts under `contracts/` are authoritative; generated files are derived and must not be hand-edited. Use synthetic fixtures by default, and keep live credentials out of prompts, agent-accessible environments, source control, browser code and logs. Report commands you ran and what they printed.
