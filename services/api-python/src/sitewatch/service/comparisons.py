"""Comparisons, their jobs and their artifacts."""

import asyncio
import hashlib
import json
from typing import Any
from uuid import UUID

from sitewatch.errors import ApiError, FieldIssue, internal_error, not_found, validation_failed
from sitewatch.generated import api_models as m
from sitewatch.generated.api_models import ProblemCode
from sitewatch.generated.db import artifacts as artifact_queries
from sitewatch.generated.db import comparisons as comparison_queries
from sitewatch.generated.db import jobs as job_queries
from sitewatch.generated.db import reviews as review_queries
from sitewatch.generated.db import scenes as scene_queries
from sitewatch.generated.db import sites as site_queries
from sitewatch.logs import get_logger
from sitewatch.providers.base import ProviderDescriptor
from sitewatch.runtime import Runtime
from sitewatch.service.mappers import artifact_model, job_model, review_model, scene_model
from sitewatch.storage import StorageError

REVIEWS_ON_COMPARISON = 20
_log = get_logger("sitewatch.comparisons")


class _Replay(Exception):
    pass


def request_hash(site_id: UUID, before_id: UUID, after_id: UUID) -> str:
    """SHA-256 of the canonical request: keys in this order, lowercase hyphenated UUIDs, compact."""
    canonical = json.dumps(
        {"siteId": str(site_id), "beforeSceneId": str(before_id), "afterSceneId": str(after_id)},
        separators=(",", ":"),
    )
    return hashlib.sha256(canonical.encode()).hexdigest()


def initial_provenance(
    descriptor: ProviderDescriptor, before_item_id: str, after_item_id: str
) -> dict[str, Any]:
    return {
        "dataMode": descriptor.data_mode,
        "provider": descriptor.name,
        "collection": descriptor.collection,
        "attribution": descriptor.attribution,
        "license": descriptor.license,
        "mosaicking": descriptor.mosaicking,
        "sourceItemIds": [before_item_id, after_item_id],
        "renderedAt": None,
    }


def render_parameters(descriptor: ProviderDescriptor) -> dict[str, Any]:
    return {
        "width": descriptor.render_width,
        "height": descriptor.render_height,
        "bandCombination": "true_color",
    }


def _accepted(job_id: UUID, comparison_id: UUID, state: str) -> m.JobAccepted:
    return m.JobAccepted.model_validate(
        {
            "jobId": job_id,
            "comparisonId": comparison_id,
            "state": state,
            "jobUrl": f"/jobs/{job_id}",
        }
    )


async def create_comparison(
    rt: Runtime, idempotency_key: str, request: m.ComparisonCreate
) -> m.JobAccepted:
    descriptor = rt.provider.descriptor
    site_id, before_id, after_id = request.siteId, request.beforeSceneId, request.afterSceneId
    async with rt.connection() as conn:
        if await site_queries.get_site(conn, id_=site_id) is None:
            raise not_found("The site")
        before = await scene_queries.get_scene_ref(conn, id_=before_id)
        if before is None:
            raise not_found("beforeSceneId")
        after = await scene_queries.get_scene_ref(conn, id_=after_id)
        if after is None:
            raise not_found("afterSceneId")

        issues: list[FieldIssue] = []
        if before_id == after_id:
            issues.append(FieldIssue("/afterSceneId", "the two scenes must be different"))
        elif before.acquired_at >= after.acquired_at:
            issues.append(
                FieldIssue(
                    "/beforeSceneId",
                    "beforeSceneId must be acquired strictly earlier than afterSceneId",
                )
            )
        for pointer, scene in (("/beforeSceneId", before), ("/afterSceneId", after)):
            if (scene.provider, scene.collection) != (descriptor.name, descriptor.collection):
                issues.append(
                    FieldIssue(
                        pointer, "the scene belongs to a different data source than this server"
                    )
                )
            elif not await scene_queries.scene_ref_intersects_site(
                conn, scene_id=scene.id_, site_id=site_id
            ):
                issues.append(
                    FieldIssue(pointer, "the scene footprint does not intersect the site")
                )
        if issues:
            raise validation_failed(*issues)

        digest = request_hash(site_id, before_id, after_id)
        try:
            async with conn.transaction():
                created = await comparison_queries.create_comparison(
                    conn,
                    site_id=site_id,
                    before_scene_id=before_id,
                    after_scene_id=after_id,
                    idempotency_key=idempotency_key,
                    request_hash=digest,
                    data_mode=descriptor.data_mode,
                    render_parameters=json.dumps(render_parameters(descriptor)),
                    provenance=json.dumps(
                        initial_provenance(descriptor, before.item_id, after.item_id)
                    ),
                )
                if created is None:
                    raise _Replay  # nothing was written; roll back and read the existing work
                job = await job_queries.create_job(
                    conn,
                    comparison_id=created.id_,
                    max_attempts=rt.settings.job_max_attempts,
                    run_after=rt.clock(),
                )
                if job is None:
                    raise RuntimeError("CreateJob returned no row")
            return _accepted(job.id_, created.id_, job.state)
        except _Replay:
            pass

        existing = await comparison_queries.get_comparison_by_idempotency_key(
            conn, idempotency_key=idempotency_key
        )
    if existing is None:
        raise RuntimeError("an idempotency key conflict left no comparison behind")
    if existing.request_hash != digest:
        raise ApiError(
            409,
            ProblemCode.idempotency_conflict,
            "This Idempotency-Key was already used with a different request.",
        )
    return _accepted(existing.job_id, existing.comparison_id, existing.state)


async def get_job(rt: Runtime, job_id: UUID) -> m.Job:
    async with rt.connection() as conn:
        row = await job_queries.get_job(conn, id_=job_id)
    if row is None:
        raise not_found("The job")
    return job_model(row)


async def get_comparison(rt: Runtime, comparison_id: UUID) -> m.Comparison:
    # One snapshot, so provenance, artifacts and reviews cannot straddle a job's publication.
    async with (
        rt.connection() as conn,
        conn.transaction(isolation="repeatable_read", readonly=True),
    ):
        row = await comparison_queries.get_comparison(conn, id_=comparison_id)
        if row is None:
            raise not_found("The comparison")
        before = await scene_queries.get_scene_ref(conn, id_=row.before_scene_id)
        after = await scene_queries.get_scene_ref(conn, id_=row.after_scene_id)
        if before is None or after is None:
            raise RuntimeError("a comparison references a missing scene")
        artifacts = await artifact_queries.list_artifacts_for_comparison(
            conn, comparison_id=comparison_id
        )
        reviews = await review_queries.list_reviews_for_comparison(
            conn, comparison_id=comparison_id, limit=REVIEWS_ON_COMPARISON
        )
        review_count = await review_queries.count_reviews_for_comparison(
            conn, comparison_id=comparison_id
        )
    return m.Comparison.model_validate(
        {
            "id": row.id_,
            "siteId": row.site_id,
            "jobId": row.job_id,
            "dataMode": row.data_mode,
            "beforeScene": scene_model(before),
            "afterScene": scene_model(after),
            "renderParameters": json.loads(row.render_parameters),
            "provenance": json.loads(row.provenance),
            "artifacts": [artifact_model(a) for a in artifacts],
            "reviews": [review_model(r) for r in reviews],
            "reviewCount": review_count or 0,
            "createdAt": row.created_at,
        }
    )


async def read_artifact(rt: Runtime, artifact_id: UUID) -> tuple[bytes, str]:
    """The image bytes and their SHA-256 for an artifact of a succeeded job."""
    async with rt.connection() as conn:
        row = await artifact_queries.get_artifact(conn, id_=artifact_id)
    if row is None:
        raise not_found("The artifact")
    try:
        data = await asyncio.to_thread(rt.store.read, row.storage_key)
    except StorageError:
        raise not_found("The artifact content") from None
    if hashlib.sha256(data).hexdigest() != row.sha256:
        _log.error("artifact_digest_mismatch", artifact_id=str(artifact_id))
        raise internal_error()
    return data, row.sha256
