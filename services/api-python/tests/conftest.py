"""Shared fixtures. Database tests run against REAL PostgreSQL/PostGIS, never a substitute.

By default a PostGIS container is started with Testcontainers (random container name, the image
pinned in tools/versions.json, removed at the end of the session). Set SITEWATCH_TEST_DATABASE_URL
(an admin URL, as tests/db does) to use an existing server instead. When Docker is unavailable the
database tests skip with an explicit message. Migrations are applied by the real `goose` binary to
one template database; every test then gets its own database cloned from it.
"""

import asyncio
import json
import os
import secrets
import shutil
import subprocess
from collections.abc import AsyncIterator, Callable, Iterator
from pathlib import Path
from urllib.parse import urlsplit, urlunsplit

import asyncpg
import httpx
import pytest
import pytest_asyncio
from fastapi import FastAPI

# Ryuk needs the Docker socket mounted into a helper container, which does not work under every
# engine; the session fixture below stops its container itself.
os.environ.setdefault("TESTCONTAINERS_RYUK_DISABLED", "true")

from sitewatch.api.app import create_app  # noqa: E402
from sitewatch.config import Settings  # noqa: E402
from sitewatch.providers.fake import FakeProvider  # noqa: E402
from sitewatch.runtime import Runtime, create_pool  # noqa: E402
from sitewatch.storage import ArtifactStore  # noqa: E402

ROOT = Path(__file__).resolve().parents[3]
MIGRATIONS = ROOT / "contracts" / "db" / "migrations"
FIXTURES = ROOT / "fixtures" / "planet"
ADMIN_URL_ENV = "SITEWATCH_TEST_DATABASE_URL"
TEMPLATE = "sw_template"


def _replace_database(url: str, name: str) -> str:
    parts = urlsplit(url)
    return urlunsplit((parts.scheme, parts.netloc, f"/{name}", parts.query, parts.fragment))


async def _execute(url: str, sql: str) -> None:
    conn = await asyncpg.connect(url)
    try:
        await conn.execute(sql)
    finally:
        await conn.close()


def _goose(url: str) -> None:
    exe = shutil.which("goose")
    assert exe, "the goose binary (v3.30.1) must be on PATH"
    subprocess.run(
        [exe, "-dir", str(MIGRATIONS), "postgres", url, "up"],
        check=True,
        capture_output=True,
        text=True,
    )


def _postgis_image() -> str:
    versions = json.loads((ROOT / "tools" / "versions.json").read_text(encoding="utf-8"))
    return str(versions["images"]["postgis"]["ref"])


async def _wait_until_connectable(url: str) -> None:
    for _ in range(60):
        try:
            await _execute(url, "SELECT 1")
            return
        except (OSError, asyncpg.PostgresError):
            await asyncio.sleep(1)
    raise RuntimeError("PostGIS did not become connectable")


@pytest.fixture(scope="session")
def postgres_admin_url() -> Iterator[str]:
    configured = os.environ.get(ADMIN_URL_ENV)
    if configured:
        yield configured
        return
    try:
        import docker

        docker.from_env().ping()
    except Exception as err:  # noqa: BLE001
        pytest.skip(f"Docker is unavailable ({type(err).__name__}); start it to run the DB tests")
    from testcontainers.community.postgres import PostgresContainer

    container = PostgresContainer(
        _postgis_image(),
        username="sitewatch",
        password="sitewatch-test",
        dbname="postgres",
        driver=None,
    )
    container.start()
    try:
        url = container.get_connection_url()
        asyncio.run(_wait_until_connectable(url))
        yield url
    finally:
        container.stop()


@pytest.fixture(scope="session")
def migrated_template(postgres_admin_url: str) -> str:
    asyncio.run(_execute(postgres_admin_url, f"DROP DATABASE IF EXISTS {TEMPLATE} WITH (FORCE)"))
    asyncio.run(_execute(postgres_admin_url, f"CREATE DATABASE {TEMPLATE}"))
    _goose(_replace_database(postgres_admin_url, TEMPLATE))
    return TEMPLATE


@pytest.fixture
def make_database(postgres_admin_url: str, migrated_template: str) -> Iterator[Callable[[], str]]:
    created: list[str] = []

    def factory() -> str:
        name = "t_" + secrets.token_hex(6)
        asyncio.run(
            _execute(postgres_admin_url, f"CREATE DATABASE {name} TEMPLATE {migrated_template}")
        )
        created.append(name)
        return _replace_database(postgres_admin_url, name)

    yield factory
    for name in created:
        asyncio.run(_execute(postgres_admin_url, f"DROP DATABASE IF EXISTS {name} WITH (FORCE)"))


@pytest.fixture
def database_url(make_database: Callable[[], str]) -> str:
    return make_database()


@pytest.fixture
def settings(database_url: str, tmp_path: Path) -> Settings:
    return Settings(
        database_url=database_url,
        artifact_dir=str(tmp_path / "artifacts"),
        planet_mode="fake",
        fixtures_dir=str(FIXTURES),
        worker_poll_interval_seconds=0.05,
        worker_lease_seconds=30,
        worker_heartbeat_seconds=10,
    )


@pytest_asyncio.fixture
async def runtime(settings: Settings) -> AsyncIterator[Runtime]:
    rt = Runtime(
        settings=settings,
        pool=await create_pool(settings, application_name="sitewatch-test"),
        provider=FakeProvider(FIXTURES),
        store=ArtifactStore(settings.artifact_dir),
    )
    try:
        yield rt
    finally:
        await rt.aclose()


@pytest_asyncio.fixture
async def app(runtime: Runtime, settings: Settings) -> AsyncIterator[FastAPI]:
    application = create_app(settings, runtime=runtime)
    async with application.router.lifespan_context(application):
        yield application


@pytest_asyncio.fixture
async def client(app: FastAPI) -> AsyncIterator[httpx.AsyncClient]:
    transport = httpx.ASGITransport(app=app)
    async with httpx.AsyncClient(transport=transport, base_url="http://sitewatch.test") as http:
        yield http
