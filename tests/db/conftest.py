"""Fixtures for the PostGIS-backed database contract tests (Python side).

tests/db/run.py starts the pinned PostGIS image and sets SITEWATCH_TEST_DATABASE_URL (an admin URL).
Each test gets its own database, migrated by the real Goose CLI (the single migration owner).
Without the variable the tests skip with an explicit message; SQLite is never a substitute.
"""

from __future__ import annotations

import json
import os
import secrets
import shutil
import subprocess
from collections.abc import AsyncIterator, Awaitable, Callable
from pathlib import Path
from urllib.parse import urlsplit, urlunsplit

import asyncpg
import pytest
import pytest_asyncio

ROOT = Path(__file__).resolve().parents[2]
MIGRATIONS = ROOT / "contracts" / "db" / "migrations"
FIXTURES = ROOT / "fixtures" / "planet"
ADMIN_URL_ENV = "SITEWATCH_TEST_DATABASE_URL"

DatabaseFactory = Callable[..., Awaitable[tuple["asyncpg.Connection[asyncpg.Record]", str]]]


def admin_url() -> str:
    url = os.environ.get(ADMIN_URL_ENV)
    if not url:
        pytest.skip(f"{ADMIN_URL_ENV} is not set; run tests/db/run.py to start PostGIS")
    return url


def with_database(url: str, name: str) -> str:
    parts = urlsplit(url)
    return urlunsplit((parts.scheme, parts.netloc, f"/{name}", parts.query, parts.fragment))


def goose(url: str, *args: str) -> None:
    exe = shutil.which("goose")
    assert exe, "the goose binary (v3.30.1) must be on PATH"
    subprocess.run(
        [exe, "-dir", str(MIGRATIONS), "postgres", url, *args],
        check=True,
        capture_output=True,
        text=True,
    )


def site_fixtures() -> dict[str, dict[str, object]]:
    doc = json.loads((FIXTURES / "sites.json").read_text(encoding="utf-8"))
    return {s["id"]: s for s in doc["sites"]}


@pytest_asyncio.fixture
async def make_database() -> AsyncIterator[DatabaseFactory]:
    """Async factory: `conn, url = await make_database(up_to=None)` (None = all migrations)."""
    admin = await asyncpg.connect(admin_url())
    created: list[str] = []
    conns: list[asyncpg.Connection[asyncpg.Record]] = []

    async def factory(up_to: int | None = None) -> tuple[asyncpg.Connection[asyncpg.Record], str]:
        name = "p_" + secrets.token_hex(6)
        await admin.execute(f"CREATE DATABASE {name}")
        created.append(name)
        url = with_database(admin_url(), name)
        if up_to is None:
            goose(url, "up")
        else:
            goose(url, "up-to", str(up_to))
        conn = await asyncpg.connect(url)
        conns.append(conn)
        return conn, url

    try:
        yield factory
    finally:
        for c in conns:
            await c.close()
        for name in created:
            await admin.execute(f"DROP DATABASE IF EXISTS {name} WITH (FORCE)")
        await admin.close()


@pytest_asyncio.fixture
async def db(make_database: DatabaseFactory) -> asyncpg.Connection[asyncpg.Record]:
    conn, _ = await make_database()
    return conn
