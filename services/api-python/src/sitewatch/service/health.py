"""Readiness: database reachability and migration level. Never calls the imagery provider."""

import asyncio

import asyncpg

from sitewatch.config import REQUIRED_SCHEMA_VERSION
from sitewatch.generated import api_models as m
from sitewatch.generated.db import health as health_queries
from sitewatch.runtime import Runtime


def _readiness(status: str, database: str, version: int | None) -> m.Readiness:
    return m.Readiness.model_validate(
        {
            "status": status,
            "database": database,
            "schemaVersion": version,
            "requiredSchemaVersion": REQUIRED_SCHEMA_VERSION,
        }
    )


async def schema_version(rt: Runtime) -> int:
    async with asyncio.timeout(rt.settings.readiness_timeout_seconds):
        async with rt.connection() as conn:
            try:
                return await health_queries.get_schema_version(conn) or 0
            except asyncpg.UndefinedTableError:
                return 0  # reachable, but no migration has ever been applied


async def check_readiness(rt: Runtime) -> m.Readiness:
    try:
        version = await schema_version(rt)
    except (TimeoutError, OSError, asyncpg.PostgresError, asyncpg.InterfaceError):
        return _readiness("not_ready", "unavailable", None)
    ready = version >= REQUIRED_SCHEMA_VERSION
    return _readiness("ready" if ready else "not_ready", "ok", version)
