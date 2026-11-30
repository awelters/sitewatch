"""Sites: create, read, list."""

from collections.abc import Sequence
from typing import Any
from uuid import UUID

import asyncpg

from sitewatch.cursors import InvalidCursor, decode_time_id, encode_time_id
from sitewatch.errors import field_error, not_found
from sitewatch.generated import api_models as m
from sitewatch.generated.db import comparisons as comparison_queries
from sitewatch.generated.db import sites as site_queries
from sitewatch.geometry import check_geometry, map_database_geometry_error, to_geojson_text
from sitewatch.runtime import Runtime
from sitewatch.service.mappers import SiteRow, site_fields, site_model
from sitewatch.validation import clean_text

SITES_CURSOR = "sites"
RECENT_COMPARISONS = 10


async def create_site(rt: Runtime, body: m.SiteCreate, document: dict[str, Any]) -> m.Site:
    name = clean_text(body.name, "/name")
    description = clean_text(body.description, "/description")
    geometry: dict[str, Any] = document["geometry"]
    check_geometry(geometry)
    async with rt.connection() as conn:
        try:
            row = await site_queries.create_site(
                conn, name=str(name), description=description, geojson=to_geojson_text(geometry)
            )
        except asyncpg.PostgresError as err:
            mapped = map_database_geometry_error(err)
            if mapped is not None:
                raise mapped from err
            raise
    if row is None:
        raise RuntimeError("CreateSite returned no row")
    return site_model(row)


async def get_site(rt: Runtime, site_id: UUID) -> m.SiteDetail:
    async with rt.connection() as conn:
        row = await site_queries.get_site(conn, id_=site_id)
        if row is None:
            raise not_found("The site")
        recent = await comparison_queries.list_recent_comparisons_for_site(
            conn, site_id=site_id, limit=RECENT_COMPARISONS
        )
    return m.SiteDetail.model_validate(
        {
            **site_fields(row),
            "recentComparisons": [
                {
                    "id": c.id_,
                    "siteId": c.site_id,
                    "jobId": c.job_id,
                    "dataMode": c.data_mode,
                    "beforeAcquiredAt": c.before_acquired_at,
                    "afterAcquiredAt": c.after_acquired_at,
                    "createdAt": c.created_at,
                }
                for c in recent
            ],
        }
    )


def _site_page(rows: Sequence[SiteRow], limit: int) -> m.SiteList:
    page = rows[:limit]
    next_cursor = (
        encode_time_id(SITES_CURSOR, "", page[-1].created_at, page[-1].id_)
        if len(rows) > limit
        else None
    )
    return m.SiteList.model_validate(
        {"items": [site_fields(r) for r in page], "nextCursor": next_cursor}
    )


async def list_sites(rt: Runtime, limit: int, cursor: str | None) -> m.SiteList:
    if cursor is None:
        async with rt.connection() as conn:
            return _site_page(await site_queries.list_sites(conn, limit=limit + 1), limit)
    try:
        created_at, site_id = decode_time_id(cursor, SITES_CURSOR, "")
    except InvalidCursor as err:
        raise field_error("cursor", f"cursor is invalid: {err}") from None
    async with rt.connection() as conn:
        rows = await site_queries.list_sites_after(
            conn, created_at=created_at, id_=site_id, limit=limit + 1
        )
    return _site_page(rows, limit)
