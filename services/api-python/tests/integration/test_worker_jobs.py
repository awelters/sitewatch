"""Job state machine on real PostgreSQL: leases, fencing, retries, recovery, publication."""

import asyncio
import dataclasses
from datetime import timedelta
from pathlib import Path
from typing import Any
from uuid import UUID

import asyncpg
import httpx
import pytest
import pytest_asyncio

from sitewatch.generated.db import artifacts as artifact_queries
from sitewatch.generated.db import jobs as job_queries
from sitewatch.providers.base import ProviderError
from sitewatch.providers.fake import FakeProvider
from sitewatch.runtime import Runtime, utcnow
from sitewatch.worker import jobs as worker_jobs
from sitewatch.worker.jobs import (
    ABANDONED,
    FAILED,
    LEASE_LOST,
    RETRY_SCHEDULED,
    SUCCEEDED,
    claim_next,
    process_job,
    sweep_expired,
)
from sitewatch.worker.runner import run_worker
from support import ManualClock, database_now, queued_comparison, run_next_job

pytestmark = pytest.mark.db
FIXTURES = Path(__file__).resolve().parents[4] / "fixtures" / "planet"


class GatedProvider:
    """Wraps the fake provider; render() waits at a gate so a test can act mid-job."""

    def __init__(self, inner: FakeProvider, runtime: Runtime, database_url: str) -> None:
        self.inner = inner
        self.runtime = runtime
        self.database_url = database_url
        self.entered = asyncio.Event()
        self.release = asyncio.Event()
        self.fail_with: ProviderError | None = None
        self.cancelled = False
        self.connections_in_use: list[int] = []
        self.idle_in_transaction: list[int] = []

    @property
    def descriptor(self) -> Any:
        return self.inner.descriptor

    async def search(self, query: Any) -> Any:
        return await self.inner.search(query)

    async def render(self, request: Any) -> Any:
        pool = self.runtime.pool
        self.connections_in_use.append(pool.get_size() - pool.get_idle_size())
        observer = await asyncpg.connect(self.database_url)
        try:
            self.idle_in_transaction.append(
                await observer.fetchval(
                    "SELECT count(*) FROM pg_stat_activity WHERE datname = current_database()"
                    " AND state LIKE 'idle in transaction%'"
                )
            )
        finally:
            await observer.close()
        self.entered.set()
        try:
            await self.release.wait()
        except asyncio.CancelledError:
            self.cancelled = True
            raise
        if self.fail_with is not None:
            raise self.fail_with
        return await self.inner.render(request)

    async def aclose(self) -> None:
        return None


@pytest_asyncio.fixture
async def clock(runtime: Runtime) -> ManualClock:
    manual = ManualClock(await database_now(runtime))
    runtime.clock = manual
    return manual


@pytest.fixture
def gated(runtime: Runtime, database_url: str) -> GatedProvider:
    provider = GatedProvider(FakeProvider(FIXTURES), runtime, database_url)
    runtime.provider = provider  # type: ignore[assignment]
    return provider


async def job(rt: Runtime, job_id: str) -> asyncpg.Record:
    async with rt.connection() as conn:
        row = await conn.fetchrow("SELECT * FROM jobs WHERE id = $1::uuid", job_id)
    assert row is not None
    return row


async def artifact_rows(rt: Runtime) -> list[asyncpg.Record]:
    async with rt.connection() as conn:
        return list(await conn.fetch("SELECT * FROM artifacts ORDER BY role DESC"))


def stored_files(rt: Runtime) -> list[str]:
    return sorted(p.relative_to(rt.store.root).as_posix() for p in rt.store.root.rglob("*.png"))


async def wait_for(predicate: Any, limit: float = 15.0) -> None:
    deadline = asyncio.get_running_loop().time() + limit
    while not await predicate():
        assert asyncio.get_running_loop().time() < deadline, "timed out"
        await asyncio.sleep(0.05)


# -- the success path -----------------------------------------------------------------------------


async def test_queued_to_running_to_succeeded(client: httpx.AsyncClient, runtime: Runtime) -> None:
    accepted = await queued_comparison(client)
    queued = await job(runtime, accepted["jobId"])
    assert (queued["state"], queued["attempts"], queued["lease_token"]) == ("queued", 0, None)

    claim = await claim_next(runtime, "worker-a")
    assert claim is not None and str(claim.id_) == accepted["jobId"]
    assert (claim.state, claim.attempts, claim.lease_owner) == ("running", 1, "worker-a")
    running = await job(runtime, accepted["jobId"])
    assert running["lease_token"] == claim.lease_token and running["started_at"] is not None

    assert await process_job(runtime, claim) == SUCCEEDED
    done = await job(runtime, accepted["jobId"])
    assert done["state"] == "succeeded"
    assert (done["lease_owner"], done["lease_token"], done["lease_expires_at"]) == (
        None,
        None,
        None,
    )
    assert done["finished_at"] is not None and done["failure_code"] is None
    keys = [r["storage_key"] for r in await artifact_rows(runtime)]
    assert keys == [
        f"comparisons/{accepted['comparisonId']}/attempt-1/before.png",
        f"comparisons/{accepted['comparisonId']}/attempt-1/after.png",
    ]
    assert stored_files(runtime) == sorted(keys)
    assert await claim_next(runtime, "worker-a") is None


@pytest.mark.parametrize(
    ("name", "code"),
    [
        ("fake-outcome:processing-failed", "processing_failed"),
        ("fake-outcome:render-denied", "upstream_denied"),
    ],
)
async def test_non_retryable_failures_end_the_job_at_once(
    client: httpx.AsyncClient, runtime: Runtime, name: str, code: str
) -> None:
    accepted = await queued_comparison(client, name)
    assert await run_next_job(runtime) == FAILED
    row = await job(runtime, accepted["jobId"])
    assert (row["state"], row["attempts"], row["failure_code"], row["failure_retryable"]) == (
        "failed",
        1,
        code,
        False,
    )
    assert row["lease_token"] is None and row["finished_at"] is not None
    assert "fake-outcome" not in row["failure_message"]
    assert await artifact_rows(runtime) == [] and stored_files(runtime) == []
    comparison = (await client.get(f"/comparisons/{accepted['comparisonId']}")).json()
    assert comparison["artifacts"] == [] and comparison["provenance"]["renderedAt"] is None
    api_job = (await client.get(f"/jobs/{accepted['jobId']}")).json()
    assert api_job["failure"]["code"] == code and api_job["failure"]["retryable"] is False
    assert api_job["comparisonUrl"] is None and api_job["nextAttemptAt"] is None


@pytest.mark.parametrize(
    ("name", "code"),
    [
        ("fake-outcome:render-timeout", "upstream_timeout"),
        ("fake-outcome:render-rate-limited", "upstream_rate_limited"),
    ],
)
async def test_retryable_failures_back_off_then_exhaust_the_attempts(
    client: httpx.AsyncClient, runtime: Runtime, clock: ManualClock, name: str, code: str
) -> None:
    accepted = await queued_comparison(client, name)
    for attempt in (1, 2):
        assert await run_next_job(runtime) == RETRY_SCHEDULED
        row = await job(runtime, accepted["jobId"])
        assert (row["state"], row["attempts"], row["lease_token"]) == ("queued", attempt, None)
        assert (row["run_after"] - clock.current).total_seconds() == pytest.approx(1.0)
        assert await claim_next(runtime, "w") is None, "not claimable before the back-off ends"
        clock.advance(0.9)
        assert await claim_next(runtime, "w") is None
        clock.advance(0.2)
    assert await run_next_job(runtime) == FAILED
    row = await job(runtime, accepted["jobId"])
    assert (row["state"], row["attempts"], row["max_attempts"]) == ("failed", 3, 3)
    assert (row["failure_code"], row["failure_retryable"]) == (code, True)
    assert await claim_next(runtime, "w") is None
    assert stored_files(runtime) == [] and await artifact_rows(runtime) == []


# -- fencing, expiry and recovery -----------------------------------------------------------------


async def test_a_stale_worker_cannot_complete_after_another_worker_took_over(
    client: httpx.AsyncClient, runtime: Runtime, clock: ManualClock, gated: GatedProvider
) -> None:
    accepted = await queued_comparison(client)
    claim_a = await claim_next(runtime, "worker-a")
    assert claim_a is not None
    stale = asyncio.create_task(process_job(runtime, claim_a))
    await asyncio.wait_for(gated.entered.wait(), 10)

    clock.advance(31)  # worker A's 30 s lease expires while it is still "working"
    runtime_b = dataclasses.replace(runtime, provider=FakeProvider(FIXTURES))
    claim_b = await claim_next(runtime_b, "worker-b")
    assert claim_b is not None and claim_b.id_ == claim_a.id_
    assert claim_b.attempts == 2 and claim_b.lease_token != claim_a.lease_token
    assert await process_job(runtime_b, claim_b) == SUCCEEDED

    gated.release.set()  # A wakes up and tries to publish with its old token
    assert await asyncio.wait_for(stale, 10) == LEASE_LOST

    row = await job(runtime, accepted["jobId"])
    assert (row["state"], row["attempts"]) == ("succeeded", 2)
    keys = [r["storage_key"] for r in await artifact_rows(runtime)]
    assert all("/attempt-2/" in k for k in keys) and len(keys) == 2
    assert stored_files(runtime) == sorted(keys), "the stale attempt's files were cleaned up"
    comparison = (await client.get(f"/comparisons/{accepted['comparisonId']}")).json()
    assert [a["role"] for a in comparison["artifacts"]] == ["before", "after"]


async def test_a_stale_worker_cannot_extend_retry_or_fail_the_job(
    client: httpx.AsyncClient, runtime: Runtime, clock: ManualClock
) -> None:
    accepted = await queued_comparison(client)
    claim_a = await claim_next(runtime, "same-label")
    assert claim_a is not None and claim_a.lease_token is not None
    clock.advance(31)
    claim_b = await claim_next(runtime, "same-label")  # even the same owner label is fenced
    assert claim_b is not None and claim_b.lease_token != claim_a.lease_token
    now = clock()
    async with runtime.connection() as conn:
        args: dict[str, Any] = {
            "updated_at": now,
            "id_": claim_a.id_,
            "lease_token": claim_a.lease_token,
        }
        later = now + timedelta(seconds=60)
        assert await job_queries.extend_job_lease(conn, lease_expires_at=later, **args) == 0
        assert await job_queries.schedule_job_retry(conn, run_after=now, **args) == 0
        assert (
            await job_queries.fail_job(
                conn,
                failure_code="internal_error",
                failure_message="x",
                failure_retryable=False,
                **args,
            )
            == 0
        )
        assert await job_queries.complete_job_succeeded(conn, **args) == 0
    row = await job(runtime, accepted["jobId"])
    assert (row["state"], row["lease_token"]) == ("running", claim_b.lease_token)


async def test_a_stale_workers_provider_failure_does_not_touch_the_new_owners_job(
    client: httpx.AsyncClient, runtime: Runtime, clock: ManualClock, gated: GatedProvider
) -> None:
    accepted = await queued_comparison(client)
    claim_a = await claim_next(runtime, "worker-a")
    assert claim_a is not None
    gated.fail_with = ProviderError("upstream_denied")
    stale = asyncio.create_task(process_job(runtime, claim_a))
    await asyncio.wait_for(gated.entered.wait(), 10)
    clock.advance(31)
    claim_b = await claim_next(runtime, "worker-b")
    assert claim_b is not None
    gated.release.set()
    assert await asyncio.wait_for(stale, 10) == LEASE_LOST
    row = await job(runtime, accepted["jobId"])
    assert (row["state"], row["lease_token"], row["failure_code"]) == (
        "running",
        claim_b.lease_token,
        None,
    )


async def test_a_lease_that_expires_because_the_worker_exited_is_reclaimed(
    client: httpx.AsyncClient, runtime: Runtime, clock: ManualClock
) -> None:
    accepted = await queued_comparison(client)
    dead = await claim_next(runtime, "worker-that-exits")
    assert dead is not None  # ... and the process vanishes here, mid-job
    assert await claim_next(runtime, "worker-b") is None, "a live lease is never stolen"
    clock.advance(29)
    assert await claim_next(runtime, "worker-b") is None
    clock.advance(2)

    assert await run_next_job(runtime, "worker-b") == SUCCEEDED
    row = await job(runtime, accepted["jobId"])
    assert (row["state"], row["attempts"]) == ("succeeded", 2)
    assert all("/attempt-2/" in r["storage_key"] for r in await artifact_rows(runtime))


async def test_a_retry_overwrites_partial_artifacts_without_changing_their_ids(
    client: httpx.AsyncClient, runtime: Runtime, clock: ManualClock
) -> None:
    accepted = await queued_comparison(client)
    first = await claim_next(runtime, "worker-a")
    assert first is not None and first.lease_token is not None
    async with runtime.connection() as conn:
        for role in ("before", "after"):
            row = await artifact_queries.upsert_artifact(
                conn,
                comparison_id=UUID(accepted["comparisonId"]),
                role=role,
                storage_key=f"comparisons/{accepted['comparisonId']}/attempt-1/{role}.png",
                sha256="1" * 64,
                media_type="image/png",
                byte_size=1,
                width=1,
                height=1,
                bound_west=0,
                bound_south=0,
                bound_east=1,
                bound_north=1,
                acquired_at=clock(),
                lease_token=first.lease_token,
                now=clock(),
            )
            assert row is not None
    partial = {r["role"]: r["id"] for r in await artifact_rows(runtime)}
    assert (await client.get(f"/comparisons/{accepted['comparisonId']}")).json()["artifacts"] == []

    clock.advance(31)
    assert await run_next_job(runtime, "worker-b") == SUCCEEDED
    final = {r["role"]: (r["id"], r["storage_key"]) for r in await artifact_rows(runtime)}
    assert {role: ident for role, (ident, _) in final.items()} == partial
    assert all("/attempt-2/" in key for _, key in final.values())


async def test_an_expired_lease_on_the_final_attempt_is_failed_by_the_sweep(
    client: httpx.AsyncClient, runtime: Runtime, clock: ManualClock
) -> None:
    accepted = await queued_comparison(client)
    for attempt in (1, 2, 3):
        claim = await claim_next(runtime, f"crashing-{attempt}")
        assert claim is not None and claim.attempts == attempt
        clock.advance(31)
    assert await claim_next(runtime, "w") is None, "attempts are exhausted; nothing to claim"
    assert (await job(runtime, accepted["jobId"]))["state"] == "running"
    assert await sweep_expired(runtime) == 1
    row = await job(runtime, accepted["jobId"])
    assert (row["state"], row["attempts"], row["failure_code"], row["failure_retryable"]) == (
        "failed",
        3,
        "internal_error",
        True,
    )
    assert await sweep_expired(runtime) == 0
    api_job = (await client.get(f"/jobs/{accepted['jobId']}")).json()
    assert api_job["state"] == "failed" and api_job["failure"]["code"] == "internal_error"


async def test_the_sweep_leaves_live_and_non_final_leases_alone(
    client: httpx.AsyncClient, runtime: Runtime, clock: ManualClock
) -> None:
    accepted = await queued_comparison(client)
    assert await claim_next(runtime, "w") is not None
    assert await sweep_expired(runtime) == 0
    clock.advance(31)
    assert await sweep_expired(runtime) == 0, "attempt 1 of 3 is reclaimable, not failed"
    assert (await job(runtime, accepted["jobId"]))["state"] == "running"


async def test_concurrent_claims_give_each_job_to_exactly_one_worker(
    client: httpx.AsyncClient, runtime: Runtime
) -> None:
    await queued_comparison(client, "one", "claim-race-0001")
    claims = await asyncio.gather(*(claim_next(runtime, f"w{n}") for n in range(8)))
    assert len([c for c in claims if c is not None]) == 1

    for n in range(4):
        await queued_comparison(client, f"more-{n}", f"claim-race-1{n:03}")
    claims = await asyncio.gather(*(claim_next(runtime, f"w{n}") for n in range(8)))
    won = [c for c in claims if c is not None]
    assert len(won) == 4 and len({c.id_ for c in won}) == 4


# -- publication is all or nothing ----------------------------------------------------------------


async def test_when_completion_is_refused_nothing_of_the_publication_survives(
    client: httpx.AsyncClient, runtime: Runtime, monkeypatch: pytest.MonkeyPatch
) -> None:
    accepted = await queued_comparison(client)

    async def refuse(*_: Any, **__: Any) -> int:
        return 0

    monkeypatch.setattr(worker_jobs.job_queries, "complete_job_succeeded", refuse)
    assert await run_next_job(runtime) == LEASE_LOST
    assert await artifact_rows(runtime) == []
    comparison = (await client.get(f"/comparisons/{accepted['comparisonId']}")).json()
    assert comparison["provenance"]["renderedAt"] is None and comparison["artifacts"] == []
    assert (await job(runtime, accepted["jobId"]))["state"] == "running"
    assert stored_files(runtime) == [], "files written for the lost attempt are removed"


async def test_a_failure_after_the_first_artifact_rolls_back_provenance_and_artifacts(
    client: httpx.AsyncClient, runtime: Runtime, monkeypatch: pytest.MonkeyPatch
) -> None:
    accepted = await queued_comparison(client)
    real = artifact_queries.upsert_artifact

    async def second_one_breaks(conn: Any, **kwargs: Any) -> Any:
        if kwargs["role"] == "after":
            raise RuntimeError("disk on fire")
        return await real(conn, **kwargs)

    monkeypatch.setattr(worker_jobs.artifact_queries, "upsert_artifact", second_one_breaks)
    assert await run_next_job(runtime) == FAILED
    assert await artifact_rows(runtime) == []
    comparison = (await client.get(f"/comparisons/{accepted['comparisonId']}")).json()
    assert comparison["provenance"]["renderedAt"] is None
    row = await job(runtime, accepted["jobId"])
    assert (row["state"], row["failure_code"], row["failure_retryable"]) == (
        "failed",
        "internal_error",
        False,
    )
    assert "disk on fire" not in row["failure_message"]
    assert stored_files(runtime) == []


async def test_a_database_outage_during_the_job_leaves_it_to_lease_expiry(
    client: httpx.AsyncClient, runtime: Runtime, clock: ManualClock, monkeypatch: pytest.MonkeyPatch
) -> None:
    accepted = await queued_comparison(client)

    async def unreachable(*_: Any, **__: Any) -> Any:
        raise asyncpg.PostgresConnectionError("connection lost")

    monkeypatch.setattr(worker_jobs.comparison_queries, "update_comparison_provenance", unreachable)
    assert await run_next_job(runtime) == ABANDONED
    assert (await job(runtime, accepted["jobId"]))["state"] == "running"
    monkeypatch.undo()
    clock.advance(31)
    assert await run_next_job(runtime) == SUCCEEDED


# -- connections, heartbeats, shutdown ------------------------------------------------------------


async def test_no_connection_or_transaction_is_held_while_the_provider_is_called(
    client: httpx.AsyncClient, runtime: Runtime, gated: GatedProvider
) -> None:
    await queued_comparison(client)
    claim = await claim_next(runtime, "w")
    assert claim is not None
    task = asyncio.create_task(process_job(runtime, claim))
    await asyncio.wait_for(gated.entered.wait(), 10)
    assert gated.connections_in_use == [0]
    assert gated.idle_in_transaction == [0]
    gated.release.set()
    assert await asyncio.wait_for(task, 10) == SUCCEEDED


async def test_the_heartbeat_keeps_a_slow_job_alive_past_its_original_lease(
    client: httpx.AsyncClient, runtime: Runtime
) -> None:
    runtime.settings.worker_lease_seconds = 1.0
    runtime.settings.worker_heartbeat_seconds = 0.2
    runtime.clock = utcnow

    class Slow(FakeProvider):
        async def render(self, request: Any) -> Any:
            await asyncio.sleep(1.2)
            return await super().render(request)

    runtime.provider = Slow(FIXTURES)
    accepted = await queued_comparison(client)
    assert await run_next_job(runtime) == SUCCEEDED
    assert (await job(runtime, accepted["jobId"]))["state"] == "succeeded"


async def test_losing_the_lease_cancels_the_work_in_progress(
    client: httpx.AsyncClient, runtime: Runtime, clock: ManualClock, gated: GatedProvider
) -> None:
    runtime.settings.worker_heartbeat_seconds = 0.05
    accepted = await queued_comparison(client)
    claim_a = await claim_next(runtime, "worker-a")
    assert claim_a is not None
    stale = asyncio.create_task(process_job(runtime, claim_a))
    await asyncio.wait_for(gated.entered.wait(), 10)
    clock.advance(31)
    # SKIP LOCKED may pass over the row while A's heartbeat statement still holds it; B polls again.
    claim_b = None
    for _ in range(100):
        claim_b = await claim_next(runtime, "worker-b")
        if claim_b is not None:
            break
        await asyncio.sleep(0.05)
    assert claim_b is not None
    assert await asyncio.wait_for(stale, 10) == LEASE_LOST  # the gate was never released
    assert gated.cancelled
    assert (await job(runtime, accepted["jobId"]))["state"] == "running"


async def test_a_shutdown_during_a_job_puts_it_back_in_the_queue(
    client: httpx.AsyncClient, runtime: Runtime, gated: GatedProvider
) -> None:
    runtime.settings.worker_shutdown_grace_seconds = 0.2
    runtime.clock = utcnow
    accepted = await queued_comparison(client)
    stop = asyncio.Event()
    worker = asyncio.create_task(run_worker(runtime, stop, "worker-a"))
    await asyncio.wait_for(gated.entered.wait(), 10)
    stop.set()
    await asyncio.wait_for(worker, 10)
    row = await job(runtime, accepted["jobId"])
    assert (row["state"], row["attempts"], row["lease_token"]) == ("queued", 1, None)
    assert stored_files(runtime) == []
    assert gated.cancelled


async def test_a_shutdown_lets_a_job_that_finishes_within_the_grace_period_complete(
    client: httpx.AsyncClient, runtime: Runtime, gated: GatedProvider
) -> None:
    runtime.settings.worker_shutdown_grace_seconds = 10
    runtime.clock = utcnow
    accepted = await queued_comparison(client)
    stop = asyncio.Event()
    worker = asyncio.create_task(run_worker(runtime, stop, "worker-a"))
    await asyncio.wait_for(gated.entered.wait(), 10)
    stop.set()
    await asyncio.sleep(0.2)
    assert not worker.done(), "the worker waits for the running job"
    gated.release.set()
    await asyncio.wait_for(worker, 10)
    assert (await job(runtime, accepted["jobId"]))["state"] == "succeeded"


async def test_the_worker_loop_processes_queued_work_and_sweeps_exhausted_jobs(
    client: httpx.AsyncClient, runtime: Runtime
) -> None:
    runtime.settings.worker_sweep_interval_seconds = 0.2
    first = await queued_comparison(client, "loop-1", "loop-key-00001")
    second = await queued_comparison(client, "fake-outcome:processing-failed", "loop-key-00002")
    doomed = await queued_comparison(client, "loop-3", "loop-key-00003")
    async with runtime.connection() as conn:  # an exhausted job whose worker died long ago
        await conn.execute(
            "UPDATE jobs SET state = 'running', attempts = max_attempts, lease_owner = 'gone',"
            " lease_token = gen_random_uuid(), lease_expires_at = now() - interval '1 hour',"
            " started_at = now() WHERE id = $1::uuid",
            doomed["jobId"],
        )

    stop = asyncio.Event()
    worker = asyncio.create_task(run_worker(runtime, stop, "loop-worker"))

    async def finished() -> bool:
        states = [(await job(runtime, c["jobId"]))["state"] for c in (first, second, doomed)]
        return states == ["succeeded", "failed", "failed"]

    try:
        await wait_for(finished)
    finally:
        stop.set()
        await asyncio.wait_for(worker, 10)
    assert (await job(runtime, doomed["jobId"]))["failure_code"] == "internal_error"
