"""Executing one claimed job.

Rules this module enforces (contracts/README.md, "Jobs are at-least-once with fenced leases"):

* No database transaction (and no pooled connection) is held while the provider is called.
* The lease is extended while work is in progress; losing it cancels the work.
* The result is published in ONE transaction: provenance, both artifacts, then completion, all
  fenced by the lease token. Any fenced write that affects 0 rows rolls the whole publication back.
* Retryable provider failures return the job to the queue with a back-off until `max_attempts`;
  every other failure ends the job at once. Failure messages are fixed safe strings.
"""

import asyncio
import hashlib
import json
from collections.abc import Awaitable
from dataclasses import dataclass
from datetime import timedelta
from uuid import UUID

import asyncpg
import structlog

from sitewatch.config import Settings
from sitewatch.generated.db import artifacts as artifact_queries
from sitewatch.generated.db import comparisons as comparison_queries
from sitewatch.generated.db import jobs as job_queries
from sitewatch.generated.db import scenes as scene_queries
from sitewatch.generated.db import sites as site_queries
from sitewatch.generated.db.jobs import ClaimNextJobRow
from sitewatch.geometry import bounding_box
from sitewatch.logs import get_logger
from sitewatch.providers.base import ProviderError, RenderedImage, RenderRequest
from sitewatch.runtime import Runtime
from sitewatch.storage import StorageError, artifact_key

_log = get_logger("sitewatch.worker")
_TRANSIENT = (
    ConnectionError,
    TimeoutError,
    OSError,
    asyncpg.PostgresConnectionError,
    asyncpg.InterfaceError,
)

SUCCEEDED = "succeeded"
RETRY_SCHEDULED = "retry_scheduled"
FAILED = "failed"
LEASE_LOST = "lease_lost"
ABANDONED = "abandoned"  # infrastructure trouble; the lease expires and the job is reclaimed
REQUEUED = "requeued"  # shutdown while working


class LeaseLost(Exception):
    pass


@dataclass(frozen=True, slots=True)
class _Work:
    comparison_id: UUID
    site_name: str
    bounds: tuple[float, float, float, float]
    provenance: dict[str, object]
    before: scene_queries.GetSceneRefRow
    after: scene_queries.GetSceneRefRow


def backoff_seconds(settings: Settings, attempt: int, retry_after: int | None) -> float:
    if settings.worker_retry_backoff_seconds is not None:
        base = settings.worker_retry_backoff_seconds
    elif settings.planet_mode == "fake":
        base = 1.0
    else:
        base = min(5.0 * 2 ** (attempt - 1), 120.0)
    return max(base, float(retry_after or 0))


def _token(claim: ClaimNextJobRow) -> UUID:
    if claim.lease_token is None:
        raise RuntimeError("a claimed job always carries a lease token")
    return claim.lease_token


async def claim_next(rt: Runtime, worker_id: str) -> ClaimNextJobRow | None:
    now = rt.clock()
    async with rt.connection() as conn:
        return await job_queries.claim_next_job(
            conn,
            updated_at=now,
            lease_owner=worker_id,
            lease_expires_at=now + timedelta(seconds=rt.settings.worker_lease_seconds),
        )


async def sweep_expired(rt: Runtime) -> int:
    async with rt.connection() as conn:
        failed = await job_queries.fail_expired_exhausted_jobs(conn, updated_at=rt.clock())
    if failed:
        _log.warning("expired_exhausted_jobs_failed", count=failed)
    return failed


async def _load(rt: Runtime, claim: ClaimNextJobRow) -> _Work:
    async with rt.connection() as conn:
        comparison = await comparison_queries.get_comparison(conn, id_=claim.comparison_id)
        if comparison is None:
            raise RuntimeError("the job's comparison is missing")
        site = await site_queries.get_site(conn, id_=comparison.site_id)
        before = await scene_queries.get_scene_ref(conn, id_=comparison.before_scene_id)
        after = await scene_queries.get_scene_ref(conn, id_=comparison.after_scene_id)
    if site is None or before is None or after is None:
        raise RuntimeError("the comparison references missing rows")
    return _Work(
        comparison_id=comparison.id_,
        site_name=site.name,
        bounds=bounding_box(site.geometry_geojson),
        provenance=json.loads(comparison.provenance),
        before=before,
        after=after,
    )


async def _publish(
    rt: Runtime,
    claim: ClaimNextJobRow,
    work: _Work,
    rendered: dict[str, RenderedImage],
    keys: dict[str, str],
) -> None:
    token = _token(claim)
    now = rt.clock()
    sources: list[str] = []
    for role in ("before", "after"):
        sources += [s for s in rendered[role].source_item_ids if s not in sources]
    provenance = {
        **work.provenance,
        "sourceItemIds": sources,
        "renderedAt": now.strftime("%Y-%m-%dT%H:%M:%S.%fZ"),
    }
    scenes = {"before": work.before, "after": work.after}
    async with rt.connection() as conn, conn.transaction():
        if not await comparison_queries.update_comparison_provenance(
            conn,
            comparison_id=work.comparison_id,
            provenance=json.dumps(provenance),
            lease_token=token,
            now=now,
        ):
            raise LeaseLost
        for role in ("before", "after"):
            image = rendered[role]
            west, south, east, north = image.bounds
            stored = await artifact_queries.upsert_artifact(
                conn,
                comparison_id=work.comparison_id,
                role=role,
                storage_key=keys[role],
                sha256=hashlib.sha256(image.png).hexdigest(),
                media_type="image/png",
                byte_size=len(image.png),
                width=image.width,
                height=image.height,
                bound_west=west,
                bound_south=south,
                bound_east=east,
                bound_north=north,
                acquired_at=scenes[role].acquired_at,
                lease_token=token,
                now=now,
            )
            if stored is None:
                raise LeaseLost
        if not await job_queries.complete_job_succeeded(
            conn, updated_at=now, id_=claim.id_, lease_token=token
        ):
            raise LeaseLost


async def _render_and_publish(rt: Runtime, claim: ClaimNextJobRow, written: list[str]) -> None:
    work = await _load(rt, claim)
    descriptor = rt.provider.descriptor
    rendered: dict[str, RenderedImage] = {}
    for role, scene in (("before", work.before), ("after", work.after)):
        rendered[role] = await rt.provider.render(
            RenderRequest(
                site_name=work.site_name,
                item_id=scene.item_id,
                acquired_at=scene.acquired_at,
                bounds=work.bounds,
                width=descriptor.render_width,
                height=descriptor.render_height,
            )
        )
    keys = {role: artifact_key(work.comparison_id, claim.attempts, role) for role in rendered}
    for role, image in rendered.items():
        await asyncio.to_thread(rt.store.put, keys[role], image.png)
        written.append(keys[role])
    await _publish(rt, claim, work, rendered, keys)


async def _heartbeat(rt: Runtime, claim: ClaimNextJobRow) -> None:
    """Extends the lease until it is lost (returns) or the caller cancels this task."""
    token = _token(claim)
    settings = rt.settings
    while True:
        await asyncio.sleep(settings.worker_heartbeat_seconds)
        now = rt.clock()
        try:
            async with rt.connection() as conn:
                extended = await job_queries.extend_job_lease(
                    conn,
                    updated_at=now,
                    id_=claim.id_,
                    lease_expires_at=now + timedelta(seconds=settings.worker_lease_seconds),
                    lease_token=token,
                )
        except _TRANSIENT:
            _log.warning("lease_extension_failed")
            continue
        if not extended:
            return


async def _with_lease(rt: Runtime, claim: ClaimNextJobRow, work: Awaitable[None]) -> None:
    task = asyncio.ensure_future(work)
    heartbeat = asyncio.ensure_future(_heartbeat(rt, claim))
    try:
        await asyncio.wait({task, heartbeat}, return_when=asyncio.FIRST_COMPLETED)
        if not task.done():
            task.cancel()
            await asyncio.gather(task, return_exceptions=True)
            raise LeaseLost
        task.result()
    finally:
        for pending in (task, heartbeat):
            if not pending.done():
                pending.cancel()
        await asyncio.gather(task, heartbeat, return_exceptions=True)


async def _finish(rt: Runtime, claim: ClaimNextJobRow, err: ProviderError) -> str:
    token = _token(claim)
    now = rt.clock()
    async with rt.connection() as conn:
        if err.retryable and claim.attempts < claim.max_attempts:
            delay = backoff_seconds(rt.settings, claim.attempts, err.retry_after)
            changed = await job_queries.schedule_job_retry(
                conn,
                updated_at=now,
                id_=claim.id_,
                run_after=now + timedelta(seconds=delay),
                lease_token=token,
            )
            outcome = RETRY_SCHEDULED
        else:
            changed = await job_queries.fail_job(
                conn,
                updated_at=now,
                id_=claim.id_,
                failure_code=err.code,
                failure_message=err.message,
                failure_retryable=err.retryable,
                lease_token=token,
            )
            outcome = FAILED
    if not changed:
        _log.warning("lease_lost_before_outcome", code=err.code)
        return LEASE_LOST
    _log.info("job_outcome", outcome=outcome, failure_code=err.code, attempt=claim.attempts)
    return outcome


def _cleanup(rt: Runtime, written: list[str]) -> None:
    for key in written:
        try:
            rt.store.delete(key)
        except (StorageError, OSError):
            _log.warning("artifact_cleanup_failed")


async def _requeue_for_shutdown(rt: Runtime, claim: ClaimNextJobRow) -> None:
    """Return interrupted work to the queue now instead of waiting for the lease to expire."""
    if claim.attempts >= claim.max_attempts:
        return  # the periodic sweep fails it once the lease expires
    now = rt.clock()
    try:
        async with rt.connection() as conn:
            await job_queries.schedule_job_retry(
                conn, updated_at=now, id_=claim.id_, run_after=now, lease_token=_token(claim)
            )
    except _TRANSIENT:
        _log.warning("requeue_on_shutdown_failed")


async def process_job(rt: Runtime, claim: ClaimNextJobRow) -> str:
    """Runs a claimed job to an outcome; never leaves the database mid-transaction."""
    structlog.contextvars.bind_contextvars(job_id=str(claim.id_), attempt=claim.attempts)
    written: list[str] = []
    try:
        _log.info("job_started", comparison_id=str(claim.comparison_id))
        await _with_lease(rt, claim, _render_and_publish(rt, claim, written))
        _log.info("job_outcome", outcome=SUCCEEDED, attempt=claim.attempts)
        return SUCCEEDED
    except LeaseLost:
        _cleanup(rt, written)
        _log.warning("lease_lost", attempt=claim.attempts)
        return LEASE_LOST
    except ProviderError as err:
        _cleanup(rt, written)
        return await _finish(rt, claim, err)
    except asyncio.CancelledError:
        _cleanup(rt, written)
        await asyncio.shield(_requeue_for_shutdown(rt, claim))
        _log.info("job_outcome", outcome=REQUEUED)
        raise
    except StorageError:
        _cleanup(rt, written)
        return await _finish(rt, claim, ProviderError("artifact_failed"))
    except _TRANSIENT:
        _cleanup(rt, written)
        _log.warning("job_abandoned_infrastructure_error", exc_info=True)
        return ABANDONED
    except Exception:
        _cleanup(rt, written)
        _log.error("job_failed_unexpectedly", exc_info=True)
        return await _finish(rt, claim, ProviderError("internal_error"))
    finally:
        structlog.contextvars.unbind_contextvars("job_id", "attempt")
