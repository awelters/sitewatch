#!/usr/bin/env python3
"""Preflight for the Compose wrappers: exactly one backend, fake mode only.

Compose profile names alone do not guarantee exclusivity (COMPOSE_PROFILES, SITEWATCH_BACKEND and
a stack left running from the other backend can all select a second one), so this checks the
configuration Compose would actually use and what is already running. Standard library only.

    python scripts/compose_preflight.py python|go [compose args...]

Exits 0 when safe to continue, 1 with a reason otherwise.
"""

from __future__ import annotations

import json
import os
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
BACKENDS = ("python", "go")
STARTING = {"up", "start", "restart", "create", "run"}


def compose(*args: str) -> str:
    result = subprocess.run(
        ["docker", "compose", "--project-directory", str(ROOT), *args],
        capture_output=True,
        text=True,
        check=False,
    )
    if result.returncode != 0:
        raise SystemExit(f"preflight: docker compose {' '.join(args)} failed:\n{result.stderr.strip()}")
    return result.stdout


def check(backend: str, compose_args: list[str], env: dict[str, str]) -> list[str]:
    problems: list[str] = []
    other = next(b for b in BACKENDS if b != backend)

    profiles = {p for p in env.get("COMPOSE_PROFILES", "").split(",") if p}
    if set(BACKENDS) <= profiles:
        problems.append("COMPOSE_PROFILES selects both python and go; select exactly one backend")
    elif other in profiles:
        problems.append(f"COMPOSE_PROFILES selects {other!r} but {backend!r} was requested")
    chosen = env.get("SITEWATCH_BACKEND")
    if chosen and chosen != backend:
        problems.append(f"SITEWATCH_BACKEND={chosen!r} disagrees with the requested backend {backend!r}")

    mode = env.get("SITEWATCH_PLANET_MODE", "fake")
    if mode != "fake":
        problems.append(
            f"SITEWATCH_PLANET_MODE={mode!r}: Compose runs fake mode only. Live mode is a human-run, "
            "local step outside Compose (docs/live-demo.md); credentials are never passed to containers"
        )
    if env.get("CI") and mode != "fake":
        problems.append("live mode must never be selected in CI")
    if problems:
        return problems

    config = json.loads(compose("--profile", backend, "config", "--format", "json"))
    services = config.get("services", {})
    apis = sorted(n for n in services if n.startswith("api-"))
    workers = sorted(n for n in services if n.startswith("worker-"))
    if apis != [f"api-{backend}"] or workers != [f"worker-{backend}"]:
        problems.append(f"expected exactly api-{backend} and worker-{backend}; the configuration activates {apis + workers}")

    first = next((a for a in compose_args if not a.startswith("-")), "")
    if first in STARTING:
        running = compose("--profile", "python", "--profile", "go", "ps", "--all", "--format", "json")
        for line in filter(None, (ln.strip() for ln in running.splitlines())):
            entries = json.loads(line)
            for entry in entries if isinstance(entries, list) else [entries]:
                service = entry.get("Service", "")
                if service.endswith(f"-{other}") and service.split("-")[0] in ("api", "worker"):
                    problems.append(
                        f"{service} already exists ({entry.get('State')}); stop the {other} stack first: "
                        f"docker compose --profile {other} down"
                    )
    return problems


def main(argv: list[str]) -> int:
    if not argv or argv[0] not in BACKENDS:
        print("usage: compose_preflight.py python|go [compose args...]", file=sys.stderr)
        return 2
    problems = check(argv[0], argv[1:], dict(os.environ))
    for problem in problems:
        print(f"preflight: {problem}", file=sys.stderr)
    return 1 if problems else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
