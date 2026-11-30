# SiteWatch Python API and worker

`pyproject.toml` and `uv.lock` are the dependency authority. `requirements.txt` and `requirements-dev.txt` are generated from the lockfile; do not edit them by hand.

Regenerate after changing dependencies (from this directory):

```sh
uv lock
uv export --locked --no-dev --no-emit-project --format requirements.txt --output-file requirements.txt
uv export --locked --no-emit-project --format requirements.txt --output-file requirements-dev.txt
```

Install with plain pip (activate the venv first, or use the explicit interpreter path):

```sh
python -m venv .venv
python -m pip install -r requirements-dev.txt   # or requirements.txt for runtime only
python -m pip install --no-deps -e .
python -m sitewatch api        # HTTP API on 127.0.0.1:8000
python -m sitewatch worker     # durable job worker
```

PowerShell without activation: `.venv\Scripts\python.exe -m pip ...`. macOS/Linux: `.venv/bin/python -m pip ...`.

Checks: `python -m ruff check .`, `python -m ruff format --check .`, `python -m mypy`, `python -m pytest`
(coverage excludes generated code; the PostGIS integration tests use Testcontainers and skip with a
message when Docker is unavailable). The shared black-box API cases run against a live stack with
`python scripts/run_shared_cases.py`.

Layout: `src/sitewatch/api` (thin FastAPI routes), `service` (business rules, only generated queries),
`providers` (fake and Planet Sandbox), `worker` (job processing), `generated` (never edit).
Configuration, launch commands, leases/retries, readiness, artifact storage and known limitations are
in [OPERATIONS.md](OPERATIONS.md).
