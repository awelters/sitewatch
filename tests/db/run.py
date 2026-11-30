#!/usr/bin/env python3
"""Run the PostGIS-backed database contract tests for both languages.

Starts the PostGIS image pinned in compose.yaml (amd64), then:
  1. Go    : go test ./internal/db/            (generated sqlc/pgx queries)
  2. Python: pytest tests/db                   (generated sqlc-gen-better-python/asyncpg queries)
  3. Cross : Go writes -> Python reads, then Python writes -> Go reads, on one migrated database

Needs: a container engine (`docker`), `goose` v3.30.1 and `go` on PATH, and the Python venv with
the project installed (run this file with that interpreter). No credentials; fake data only.
Exit code is 0 only if every step passed. The container is always removed.
"""

from __future__ import annotations

import os
import re
import secrets
import shutil
import socket
import subprocess
import sys
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
GO_DIR = ROOT / "services" / "api-go"
CONTAINER = "sitewatch-db-contract-tests"
RESULTS: list[tuple[str, bool]] = []


def run(
    label: str, cmd: list[str], *, cwd: Path, env: dict[str, str], must_contain: str | None = None
) -> bool:
    print(f"\n=== {label}\n$ {' '.join(cmd)}", flush=True)
    proc = subprocess.run(cmd, cwd=cwd, env=env, capture_output=True, text=True)
    output = proc.stdout + proc.stderr
    print(output[-3000:] if len(output) > 3000 else output, flush=True)
    ok = proc.returncode == 0 and (must_contain is None or must_contain in output)
    if proc.returncode == 0 and not ok:
        print(f"!! expected {must_contain!r} in the output (a skipped test is not a pass)")
    RESULTS.append((label, ok))
    return ok


def docker(*args: str, check: bool = True) -> str:
    proc = subprocess.run(["docker", *args], capture_output=True, text=True)
    if check and proc.returncode != 0:
        raise RuntimeError(f"docker {' '.join(args)} failed: {proc.stderr.strip()}")
    return proc.stdout.strip()


def pinned_image() -> str:
    text = (ROOT / "compose.yaml").read_text(encoding="utf-8")
    match = re.search(r"^\s*image:\s*(postgis/postgis:\S+)", text, re.MULTILINE)
    if not match:
        raise RuntimeError("could not find the PostGIS image in compose.yaml")
    return match.group(1)


def free_port() -> int:
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return int(s.getsockname()[1])


def wait_ready() -> None:
    for _ in range(80):
        time.sleep(2)
        logs = subprocess.run(["docker", "logs", CONTAINER], capture_output=True, text=True)
        ready = subprocess.run(
            ["docker", "exec", CONTAINER, "pg_isready", "-U", "postgres", "-d", "postgres"],
            capture_output=True,
        )
        if (
            "PostgreSQL init process complete" in logs.stdout + logs.stderr
            and ready.returncode == 0
        ):
            time.sleep(1)
            return
    raise RuntimeError("PostGIS did not become ready")


def main() -> int:
    for tool in ("docker", "goose", "go"):
        if not shutil.which(tool):
            print(f"missing required tool on PATH: {tool}", file=sys.stderr)
            return 2

    password = secrets.token_hex(12)
    port = free_port()
    image = pinned_image()
    docker("rm", "-f", CONTAINER, check=False)
    print(f"starting {image} on 127.0.0.1:{port}", flush=True)
    try:
        docker(
            "run",
            "-d",
            "--platform",
            "linux/amd64",
            "--name",
            CONTAINER,
            "-p",
            f"127.0.0.1:{port}:5432",
            "-e",
            f"POSTGRES_PASSWORD={password}",
            image,
        )
        wait_ready()
        admin = f"postgres://postgres:{password}@127.0.0.1:{port}/postgres?sslmode=disable"
        env = {**os.environ, "SITEWATCH_TEST_DATABASE_URL": admin}
        py = [
            sys.executable,
            "-m",
            "pytest",
            "-c",
            "tests/db/pytest.ini",
            "-q",
            "-p",
            "no:cacheprovider",
        ]

        run(
            "go: db contract",
            ["go", "test", "./internal/db/", "-count=1", "-v"],
            cwd=GO_DIR,
            env=env,
            must_contain="--- PASS: TestSiteRoundTrip",
        )
        run(
            "python: db contract",
            [*py, "tests/db/test_python_db_contract.py", "tests/db/test_python_db_hardening.py"],
            cwd=ROOT,
            env=env,
            must_contain=" passed",
        )

        # Cross-language: one migrated database shared by both languages.
        docker("exec", CONTAINER, "psql", "-U", "postgres", "-c", "CREATE DATABASE xlang")
        xurl = f"postgres://postgres:{password}@127.0.0.1:{port}/xlang?sslmode=disable"
        run(
            "xlang: goose up",
            [
                "goose",
                "-dir",
                str(ROOT / "contracts" / "db" / "migrations"),
                "postgres",
                xurl,
                "up",
            ],
            cwd=ROOT,
            env=env,
        )
        for phase, label, cmd, cwd, token in (
            (
                "go-write",
                "xlang: Go writes",
                ["go", "test", "./internal/db/", "-run", "^TestXLangGoWrite$", "-count=1", "-v"],
                GO_DIR,
                "--- PASS: TestXLangGoWrite",
            ),
            (
                "python-read",
                "xlang: Python reads Go's rows",
                [*py, "tests/db/test_cross_language.py"],
                ROOT,
                "1 passed",
            ),
            (
                "python-write",
                "xlang: Python writes",
                [*py, "tests/db/test_cross_language.py"],
                ROOT,
                "1 passed",
            ),
            (
                "go-read",
                "xlang: Go reads Python's rows",
                ["go", "test", "./internal/db/", "-run", "^TestXLangGoRead$", "-count=1", "-v"],
                GO_DIR,
                "--- PASS: TestXLangGoRead",
            ),
        ):
            xenv = {**env, "SITEWATCH_XLANG_PHASE": phase, "SITEWATCH_XLANG_DATABASE_URL": xurl}
            if not run(label, cmd, cwd=cwd, env=xenv, must_contain=token):
                break
    finally:
        docker("rm", "-f", CONTAINER, check=False)

    print("\n=== summary")
    for label, ok in RESULTS:
        print(f"{'PASS' if ok else 'FAIL'}  {label}")
    return 0 if RESULTS and all(ok for _, ok in RESULTS) else 1


if __name__ == "__main__":
    raise SystemExit(main())
