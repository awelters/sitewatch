"""Process-wide dependencies shared by the API and the worker."""

import asyncio
from collections.abc import AsyncIterator, Callable
from contextlib import asynccontextmanager
from dataclasses import dataclass
from datetime import UTC, datetime

import asyncpg
import httpx

from sitewatch.config import Settings
from sitewatch.providers.base import ImageryProvider
from sitewatch.providers.fake import FakeProvider
from sitewatch.providers.planet import PlanetSandboxProvider, load_credentials
from sitewatch.storage import ArtifactStore

type Pool = asyncpg.Pool[asyncpg.Record]
type Connection = (
    asyncpg.Connection[asyncpg.Record] | asyncpg.pool.PoolConnectionProxy[asyncpg.Record]
)
type Clock = Callable[[], datetime]


def utcnow() -> datetime:
    return datetime.now(UTC)


class ConfigurationError(Exception):
    pass


def build_provider(settings: Settings) -> ImageryProvider:
    if settings.planet_mode == "fake":
        return FakeProvider(settings.resolve_fixtures_dir())
    if not settings.planet_credentials_file:
        raise ConfigurationError(
            "SITEWATCH_PLANET_MODE=live needs SITEWATCH_PLANET_CREDENTIALS_FILE "
            "(a JSON file outside the repository)"
        )
    client = httpx.AsyncClient(
        timeout=httpx.Timeout(30.0, connect=5.0),
        limits=httpx.Limits(max_connections=4),
        follow_redirects=False,
    )
    return PlanetSandboxProvider(
        client,
        load_credentials(settings.planet_credentials_file),
        render_pixels=settings.live_render_pixels,
        max_pages=settings.live_max_search_pages,
    )


@dataclass
class Runtime:
    settings: Settings
    pool: Pool
    provider: ImageryProvider
    store: ArtifactStore
    clock: Clock = utcnow

    @asynccontextmanager
    async def connection(self) -> AsyncIterator[Connection]:
        async with self.pool.acquire(timeout=self.settings.db_acquire_timeout_seconds) as conn:
            yield conn

    async def aclose(self) -> None:
        await self.provider.aclose()
        try:
            await asyncio.wait_for(self.pool.close(), timeout=10)
        except TimeoutError:
            self.pool.terminate()


async def create_pool(settings: Settings, *, application_name: str) -> Pool:
    # min_size=0: the process starts (and liveness answers) while the database is still down.
    return await asyncpg.create_pool(
        dsn=settings.database_url,
        min_size=0,
        max_size=settings.db_pool_max_size,
        timeout=settings.db_connect_timeout_seconds,
        command_timeout=settings.db_command_timeout_seconds,
        server_settings={"application_name": application_name},
    )


async def create_runtime(
    settings: Settings,
    *,
    application_name: str,
    provider: ImageryProvider | None = None,
    clock: Clock = utcnow,
) -> Runtime:
    active_provider = provider or build_provider(settings)  # fail on bad config before any pool
    return Runtime(
        settings=settings,
        pool=await create_pool(settings, application_name=application_name),
        provider=active_provider,
        store=ArtifactStore(settings.artifact_dir),
        clock=clock,
    )
