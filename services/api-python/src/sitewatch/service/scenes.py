"""Scene search: ask the provider, remember scene references, page oldest first."""

import json
from datetime import UTC, datetime, timedelta
from uuid import UUID

import asyncpg

from sitewatch.cursors import InvalidCursor, decode_time_id, encode_time_id
from sitewatch.errors import ApiError, field_error, not_found
from sitewatch.generated import api_models as m
from sitewatch.generated.api_models import ProblemCode
from sitewatch.generated.db import scenes as scene_queries
from sitewatch.generated.db import sites as site_queries
from sitewatch.logs import get_logger
from sitewatch.providers.base import ProviderError, SceneCandidate, SearchQuery, TooManyScenes
from sitewatch.runtime import Connection, Runtime
from sitewatch.service.mappers import scene_model

SEARCH_CURSOR = "scene-search"
MAX_INTERVAL = timedelta(days=366)
_log = get_logger("sitewatch.scenes")


class _NotIntersecting(Exception):
    pass


def provider_api_error(err: ProviderError) -> ApiError:
    if err.code == "upstream_denied":
        return ApiError(502, ProblemCode.upstream_denied, err.message)
    if err.code == "upstream_rate_limited":
        return ApiError(
            429, ProblemCode.upstream_rate_limited, err.message, retry_after=err.retry_after
        )
    if err.code == "upstream_timeout":
        return ApiError(504, ProblemCode.upstream_timeout, err.message)
    return ApiError(
        503, ProblemCode.upstream_unavailable, err.message, retry_after=err.retry_after or 5
    )


def search_binding(
    site_id: UUID, start: datetime, end: datetime, max_cloud_cover: float | None
) -> str:
    return json.dumps(
        [
            str(site_id),
            start.astimezone(UTC).isoformat(),
            end.astimezone(UTC).isoformat(),
            max_cloud_cover,
        ]
    )


async def _remember_one(
    conn: Connection, rt: Runtime, site_id: UUID, candidate: SceneCandidate
) -> scene_queries.UpsertSceneRefRow | None:
    """Stores the scene and keeps it only if its footprint intersects the site (savepoint)."""
    descriptor = rt.provider.descriptor
    try:
        async with conn.transaction():
            row = await scene_queries.upsert_scene_ref(
                conn,
                provider=descriptor.name,
                collection=descriptor.collection,
                item_id=candidate.item_id,
                acquired_at=candidate.acquired_at,
                cloud_cover_percent=candidate.cloud_cover_percent,
                geojson=candidate.footprint_geojson,
                metadata=json.dumps(candidate.metadata),
            )
            if row is None or not await scene_queries.scene_ref_intersects_site(
                conn, scene_id=row.id_, site_id=site_id
            ):
                raise _NotIntersecting
            return row
    except _NotIntersecting:
        return None
    except asyncpg.PostgresError as err:
        # Provider data, not user input: a footprint PostGIS cannot parse or accept is skipped.
        if not isinstance(err, asyncpg.CheckViolationError | asyncpg.DataError) and (
            err.sqlstate != "XX000"
        ):
            raise
        _log.warning("scene_footprint_rejected", item_id=candidate.item_id)
        return None


async def search_scenes(
    rt: Runtime, site_id: UUID, request: m.SceneSearchRequest
) -> m.SceneSearchResult:
    start = request.startTime.astimezone(UTC)
    end = request.endTime.astimezone(UTC)
    if end <= start:
        raise field_error("/endTime", "endTime must be after startTime")
    if end - start > MAX_INTERVAL:
        raise field_error("/endTime", "the search interval may span at most 366 days")
    limit = request.limit if request.limit is not None else 20
    binding = search_binding(site_id, start, end, request.maxCloudCover)
    after: tuple[datetime, UUID] | None = None
    if request.cursor is not None:
        try:
            after = decode_time_id(request.cursor, SEARCH_CURSOR, binding)
        except InvalidCursor as err:
            raise field_error("/cursor", f"cursor is invalid: {err}") from None

    async with rt.connection() as conn:
        site = await site_queries.get_site(conn, id_=site_id)
    if site is None:
        raise not_found("The site")

    searched_at = rt.clock()
    try:
        candidates = await rt.provider.search(
            SearchQuery(
                site_name=site.name,
                geometry_geojson=site.geometry_geojson,
                start=start,
                end=end,
            )
        )
    except ProviderError as err:
        raise provider_api_error(err) from None
    except TooManyScenes:
        raise field_error(
            "/endTime", "the interval contains too many scenes; narrow the interval"
        ) from None

    ceiling = request.maxCloudCover
    wanted = sorted(
        (
            c
            for c in candidates
            if start <= c.acquired_at <= end
            and (
                ceiling is None or c.cloud_cover_percent is None or c.cloud_cover_percent <= ceiling
            )
        ),
        key=lambda c: c.acquired_at,
    )
    if after is not None:
        wanted = [c for c in wanted if c.acquired_at >= after[0]]

    kept: list[scene_queries.UpsertSceneRefRow] = []
    async with rt.connection() as conn, conn.transaction():
        index = 0
        while index < len(wanted) and len(kept) <= limit:
            end_of_group = index
            while (
                end_of_group < len(wanted)
                and wanted[end_of_group].acquired_at == wanted[index].acquired_at
            ):
                end_of_group += 1
            group = []
            for candidate in wanted[index:end_of_group]:
                row = await _remember_one(conn, rt, site_id, candidate)
                if row is not None and (after is None or (row.acquired_at, row.id_) > after):
                    group.append(row)
            kept.extend(sorted(group, key=lambda r: (r.acquired_at, r.id_)))
            index = end_of_group

    page = kept[:limit]
    next_cursor = (
        encode_time_id(SEARCH_CURSOR, binding, page[-1].acquired_at, page[-1].id_)
        if len(kept) > limit
        else None
    )
    return m.SceneSearchResult.model_validate(
        {
            "dataMode": rt.provider.descriptor.data_mode,
            "searchedAt": searched_at,
            "items": [scene_model(r) for r in page],
            "nextCursor": next_cursor,
        }
    )
