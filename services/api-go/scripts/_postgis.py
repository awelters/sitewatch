"""Throwaway PostGIS helpers shared by the Go service scripts (standard library only).

A container is started from the image pinned in tools/versions.json under a RANDOM name and is
always removed again. Migrations are applied with the `goose` binary (the single migration owner).
"""

from __future__ import annotations

import json
import secrets
import shutil
import subprocess
import time
from pathlib import Path

SERVICE_DIR = Path(__file__).resolve().parents[1]
ROOT = SERVICE_DIR.parents[1]
MIGRATIONS = ROOT / "contracts" / "db" / "migrations"
USER = "sitewatch"
PASSWORD = "sitewatch-test"


def docker(*args: str, check: bool = True) -> subprocess.CompletedProcess[str]:
    return subprocess.run(  # noqa: S603
        ["docker", *args], check=check, capture_output=True, text=True
    )


class PostGIS:
    """A disposable PostGIS server. Use as a context manager."""

    def __init__(self) -> None:
        versions = json.loads((ROOT / "tools" / "versions.json").read_text(encoding="utf-8"))
        self.image: str = versions["images"]["postgis"]["ref"]
        self.name = "sw-go-" + secrets.token_hex(4)
        self.port = 0

    def __enter__(self) -> PostGIS:
        docker(
            "run", "-d", "--rm", "--name", self.name,
            "-e", f"POSTGRES_USER={USER}", "-e", f"POSTGRES_PASSWORD={PASSWORD}",
            "-e", "POSTGRES_DB=postgres", "-p", "127.0.0.1::5432", self.image,
        )  # fmt: skip
        try:
            mapping = docker("port", self.name, "5432/tcp").stdout.split()[0]
            self.port = int(mapping.rsplit(":", 1)[1])
            self._wait()
        except BaseException:
            docker("rm", "-f", self.name, check=False)
            raise
        return self

    def __exit__(self, *_: object) -> None:
        docker("rm", "-f", self.name, check=False)

    def _wait(self) -> None:
        deadline = time.monotonic() + 120
        while time.monotonic() < deadline:
            logs = docker("logs", self.name, check=False)
            ready = "init process complete" in (logs.stdout + logs.stderr)
            if ready and self.psql("postgres", "SELECT 1", check=False).returncode == 0:
                return
            time.sleep(1)
        raise SystemExit("PostGIS did not become ready")

    def psql(self, database: str, sql: str, check: bool = True) -> subprocess.CompletedProcess[str]:
        return docker(
            "exec", self.name, "psql", "-U", USER, "-d", database, "-v", "ON_ERROR_STOP=1", "-c", sql,
            check=check,
        )  # fmt: skip

    def url(self, database: str = "postgres") -> str:
        return f"postgres://{USER}:{PASSWORD}@127.0.0.1:{self.port}/{database}?sslmode=disable"

    def new_database(self, migrate: bool = True) -> str:
        """Creates a fresh database (migrated to the latest Goose version) and returns its URL."""
        name = "sw_" + secrets.token_hex(4)
        self.psql("postgres", f"CREATE DATABASE {name}")
        url = self.url(name)
        if migrate:
            migrate_to_latest(url)
        return url


def migrate_to_latest(url: str) -> None:
    goose = shutil.which("goose")
    if not goose:
        raise SystemExit("the goose binary (v3.30.1) must be on PATH")
    subprocess.run([goose, "-dir", str(MIGRATIONS), "postgres", url, "up"], check=True)  # noqa: S603
    out = subprocess.run(  # noqa: S603
        [goose, "-dir", str(MIGRATIONS), "postgres", url, "version"],
        check=True, capture_output=True, text=True,
    )  # fmt: skip
    print((out.stdout + out.stderr).strip(), flush=True)
