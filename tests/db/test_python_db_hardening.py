"""Hardening tests for the database contract (Python side, GENERATED queries).

They cover what the first contract pass left unproven: lease fencing and expiry, fenced and
all-or-nothing result publication, idempotency under concurrent duplicates, concurrent job claims,
paging through every review, the constraints added by migration 00003, and the geometry rules that
live in the database. Concurrency tests use SEPARATE connections: tests that share one connection
prove nothing about races.
"""

from __future__ import annotations

import asyncio
import datetime as dt
import json
import uuid
from typing import TYPE_CHECKING

import asyncpg
import pytest
from conftest import DatabaseFactory, goose
from sitewatch.generated.db import artifacts, comparisons, jobs, reviews, scenes, sites
from test_python_db_contract import FOOT, HASH, make_site, publish_result, seed_workflow

if TYPE_CHECKING:
    Conn = asyncpg.Connection[asyncpg.Record]


def square(west: float, south: float, size_lon: float, size_lat: float) -> str:
    east, north = west + size_lon, south + size_lat
    ring = [[west, south], [east, south], [east, north], [west, north], [west, south]]
    return json.dumps({"type": "Polygon", "coordinates": [ring]})


def now_utc() -> dt.datetime:
    # One minute ahead of the database clock, because a new job is claimable from its run_after.
    return dt.datetime.now(dt.UTC).replace(microsecond=0) + dt.timedelta(minutes=1)


async def claim(
    db: Conn, at: dt.datetime, owner: str = "w1", seconds: int = 30
) -> jobs.ClaimNextJobRow:
    row = await jobs.claim_next_job(
        db, updated_at=at, lease_owner=owner, lease_expires_at=at + dt.timedelta(seconds=seconds)
    )
    assert row is not None and row.lease_token is not None
    return row


# --- lease fencing -------------------------------------------------------------------------------


async def test_an_expired_lease_cannot_mutate_the_job_before_it_is_reclaimed(db: Conn) -> None:
    _, _, comparison_id, job_id = await seed_workflow(db, "key-expired1")
    t0 = now_utc()
    mine = await claim(db, t0, "w1", 30)
    token = mine.lease_token
    assert token is not None
    expired = t0 + dt.timedelta(seconds=31)  # nobody has reclaimed it yet

    assert (
        await jobs.extend_job_lease(
            db,
            updated_at=expired,
            id_=job_id,
            lease_expires_at=expired + dt.timedelta(seconds=30),
            lease_token=token,
        )
        == 0
    )
    assert (
        await jobs.complete_job_succeeded(db, updated_at=expired, id_=job_id, lease_token=token)
        == 0
    )
    assert (
        await jobs.schedule_job_retry(
            db, updated_at=expired, id_=job_id, run_after=expired, lease_token=token
        )
        == 0
    )
    assert (
        await jobs.fail_job(
            db,
            updated_at=expired,
            id_=job_id,
            failure_code="internal_error",
            failure_message="x",
            failure_retryable=True,
            lease_token=token,
        )
        == 0
    )
    assert (
        await comparisons.update_comparison_provenance(
            db,
            comparison_id=comparison_id,
            provenance='{"renderedAt":"2026-11-25T12:30:00Z"}',
            lease_token=token,
            now=expired,
        )
        == 0
    )
    # While the lease is still valid the same calls succeed (extend as the control).
    assert (
        await jobs.extend_job_lease(
            db,
            updated_at=t0 + dt.timedelta(seconds=10),
            id_=job_id,
            lease_expires_at=t0 + dt.timedelta(seconds=40),
            lease_token=token,
        )
        == 1
    )


async def test_a_reused_owner_label_does_not_revive_a_stale_claim(db: Conn) -> None:
    _, _, comparison_id, job_id = await seed_workflow(db, "key-ownerreuse")
    t0 = now_utc()
    first = await claim(db, t0, "worker-1", 30)
    t1 = t0 + dt.timedelta(minutes=5)
    second = await claim(db, t1, "worker-1", 30)  # same label, new claim
    assert second.attempts == 2
    assert first.lease_token != second.lease_token
    old, current = first.lease_token, second.lease_token
    assert old is not None and current is not None

    assert (
        await artifacts.upsert_artifact(
            db,
            **{  # type: ignore[arg-type]
                "comparison_id": comparison_id,
                "role": "before",
                "storage_key": "stale/before.png",
                "sha256": "b" * 64,
                "media_type": "image/png",
                "byte_size": 10,
                "width": 8,
                "height": 8,
                "bound_west": -93.305,
                "bound_south": 44.947,
                "bound_east": -93.295,
                "bound_north": 44.953,
                "acquired_at": t0,
            },
            lease_token=old,
            now=t1,
        )
        is None
    )
    assert await jobs.complete_job_succeeded(db, updated_at=t1, id_=job_id, lease_token=old) == 0
    await publish_result(db, comparison_id, current, t1)
    assert (
        await jobs.complete_job_succeeded(db, updated_at=t1, id_=job_id, lease_token=current) == 1
    )
    # A stale worker can no longer overwrite the published result.
    assert (
        await comparisons.update_comparison_provenance(
            db,
            comparison_id=comparison_id,
            provenance='{"renderedAt":"2030-01-01T00:00:00Z"}',
            lease_token=old,
            now=t1,
        )
        == 0
    )


async def test_success_requires_both_artifacts_and_a_render_time(db: Conn) -> None:
    _, _, comparison_id, job_id = await seed_workflow(db, "key-needboth")
    t0 = now_utc()
    token = (await claim(db, t0)).lease_token
    assert token is not None
    done = dict(updated_at=t0, id_=job_id, lease_token=token)
    assert await jobs.complete_job_succeeded(db, **done) == 0  # nothing published

    assert (
        await comparisons.update_comparison_provenance(
            db,
            comparison_id=comparison_id,
            provenance='{"renderedAt":"2026-11-25T12:30:00Z"}',
            lease_token=token,
            now=t0,
        )
        == 1
    )
    assert await jobs.complete_job_succeeded(db, **done) == 0  # provenance but no artifacts
    await publish_result(db, comparison_id, token, t0)
    assert await jobs.complete_job_succeeded(db, **done) == 1


# --- reviews -------------------------------------------------------------------------------------


async def test_every_review_is_reachable_by_paging_newest_first(db: Conn) -> None:
    _, _, comparison_id, _ = await seed_workflow(db, "key-manyreviews")
    created = []
    for i in range(130):
        row = await reviews.create_review(
            db, comparison_id=comparison_id, decision="uncertain", note=f"n{i}", actor_label="x"
        )
        assert row is not None
        created.append(row)
    assert await reviews.count_reviews_for_comparison(db, comparison_id=comparison_id) == 130

    seen: list[uuid.UUID] = []
    page = list(
        await reviews.list_reviews_for_comparison(db, comparison_id=comparison_id, limit=50)
    )
    while page:
        seen += [r.id_ for r in page]
        page = list(
            await reviews.list_reviews_for_comparison_before(
                db, comparison_id=comparison_id, seq=page[-1].seq, limit=50
            )
        )
    assert seen == [r.id_ for r in reversed(created)]  # all 130, strictly newest first


# --- idempotency and concurrency (separate connections) -----------------------------------------


async def post_comparison(
    url: str, key: str, site_id: uuid.UUID, before: uuid.UUID, after: uuid.UUID
) -> tuple[str, uuid.UUID]:
    """One request as a service would run it. Returns ("created"|"replayed", comparison id)."""
    conn = await asyncpg.connect(url)
    try:
        tx = conn.transaction()
        await tx.start()
        row = await comparisons.create_comparison(
            conn,
            site_id=site_id,
            before_scene_id=before,
            after_scene_id=after,
            idempotency_key=key,
            request_hash=HASH,
            data_mode="synthetic_demo",
            render_parameters="{}",
            provenance="{}",
        )
        if row is not None:
            created_job = await jobs.create_job(
                conn, comparison_id=row.id_, max_attempts=3, run_after=now_utc()
            )
            assert created_job is not None
            await tx.commit()
            return "created", row.id_
        await tx.rollback()
        found = await comparisons.get_comparison_by_idempotency_key(conn, idempotency_key=key)
        assert found is not None and found.request_hash == HASH
        return "replayed", found.comparison_id
    finally:
        await conn.close()


async def test_concurrent_duplicate_requests_create_exactly_one_comparison_and_job(
    make_database: DatabaseFactory,
) -> None:
    db, url = await make_database()
    site = await make_site(db, "dup", FOOT)
    refs = []
    for item, minute in (("b", 1), ("a", 2)):
        ref = await scenes.upsert_scene_ref(
            db,
            provider="synthetic",
            collection="demo",
            item_id=item,
            acquired_at=dt.datetime(2026, 1, 1, 0, minute, tzinfo=dt.UTC),
            cloud_cover_percent=None,
            geojson=FOOT,
            metadata="{}",
        )
        assert ref is not None
        refs.append(ref.id_)

    results = await asyncio.gather(
        *(post_comparison(url, "key-concurrent", site.id_, refs[0], refs[1]) for _ in range(12))
    )
    assert sorted(kind for kind, _ in results).count("created") == 1
    assert len({cid for _, cid in results}) == 1  # everyone saw the same comparison
    assert await db.fetchval("SELECT count(*) FROM comparisons") == 1
    assert await db.fetchval("SELECT count(*) FROM jobs") == 1


async def test_concurrent_workers_claim_each_job_exactly_once(
    make_database: DatabaseFactory,
) -> None:
    db, url = await make_database()
    expected = set()
    for i in range(15):
        _, _, _, job_id = await seed_workflow(db, f"key-claim-{i:04d}")
        expected.add(job_id)
    t0 = now_utc() + dt.timedelta(minutes=1)

    async def worker(name: str) -> list[uuid.UUID]:
        conn = await asyncpg.connect(url)
        got: list[uuid.UUID] = []
        try:
            while True:
                row = await jobs.claim_next_job(
                    conn,
                    updated_at=t0,
                    lease_owner=name,
                    lease_expires_at=t0 + dt.timedelta(minutes=5),
                )
                if row is None:
                    return got
                assert row.attempts == 1
                got.append(row.id_)
        finally:
            await conn.close()

    claimed = await asyncio.gather(*(worker(f"w{i}") for i in range(6)))
    flat = [job for batch in claimed for job in batch]
    assert len(flat) == len(set(flat)) == 15  # none lost, none claimed twice
    assert set(flat) == expected


async def test_a_failure_creating_the_job_rolls_back_the_comparison(db: Conn) -> None:
    site = await make_site(db, "atomic", FOOT)
    refs = []
    for item, minute in (("b", 1), ("a", 2)):
        ref = await scenes.upsert_scene_ref(
            db,
            provider="synthetic",
            collection="demo",
            item_id=item,
            acquired_at=dt.datetime(2026, 1, 1, 0, minute, tzinfo=dt.UTC),
            cloud_cover_percent=None,
            geojson=FOOT,
            metadata="{}",
        )
        assert ref is not None
        refs.append(ref.id_)
    tx = db.transaction()
    await tx.start()
    created = await comparisons.create_comparison(
        db,
        site_id=site.id_,
        before_scene_id=refs[0],
        after_scene_id=refs[1],
        idempotency_key="key-atomic-1",
        request_hash=HASH,
        data_mode="synthetic_demo",
        render_parameters="{}",
        provenance="{}",
    )
    assert created is not None
    with pytest.raises(asyncpg.CheckViolationError):  # max_attempts out of range
        await jobs.create_job(db, comparison_id=created.id_, max_attempts=0, run_after=now_utc())
    await tx.rollback()
    assert await db.fetchval("SELECT count(*) FROM comparisons") == 0
    assert await db.fetchval("SELECT count(*) FROM jobs") == 0


# --- constraints ---------------------------------------------------------------------------------


async def test_job_and_key_constraints_reject_inconsistent_rows(db: Conn) -> None:
    _, _, comparison_id, job_id = await seed_workflow(db, "key-constraints")
    with pytest.raises(asyncpg.CheckViolationError):  # attempts above max_attempts
        await db.execute("UPDATE jobs SET attempts = 4 WHERE id = $1", job_id)
    with pytest.raises(asyncpg.CheckViolationError):  # partial failure data on a queued job
        await db.execute("UPDATE jobs SET failure_code = 'internal_error' WHERE id = $1", job_id)
    with pytest.raises(asyncpg.CheckViolationError):  # lease owner without a token
        await db.execute(
            "UPDATE jobs SET state='running', lease_owner='w', lease_expires_at=now() WHERE id=$1",
            job_id,
        )
    with pytest.raises(asyncpg.CheckViolationError):  # key outside the API's character set
        await db.execute(
            "UPDATE comparisons SET idempotency_key = 'has space key' WHERE id = $1", comparison_id
        )


async def test_scene_refs_keep_identity_facts_but_refresh_cloud_and_metadata(db: Conn) -> None:
    first = await scenes.upsert_scene_ref(
        db,
        provider="p",
        collection="c",
        item_id="i",
        acquired_at=now_utc(),
        cloud_cover_percent=None,
        geojson=FOOT,
        metadata="{}",
    )
    assert first is not None
    moved = '{"type":"Polygon","coordinates":[[[10,10],[11,10],[11,11],[10,11],[10,10]]]}'
    again = await scenes.upsert_scene_ref(
        db,
        provider="p",
        collection="c",
        item_id="i",
        acquired_at=first.acquired_at + dt.timedelta(days=9),
        cloud_cover_percent=None,
        geojson=moved,
        metadata='{"refreshed":true}',
    )
    assert again is not None and again.id_ == first.id_
    assert again.acquired_at == first.acquired_at  # not rewritten
    assert json.loads(again.footprint_geojson) == json.loads(first.footprint_geojson)
    assert json.loads(again.metadata) == {"refreshed": True}


async def test_scene_must_intersect_the_site_to_be_eligible(db: Conn) -> None:
    site = await make_site(db, "elig", FOOT)
    near = await scenes.upsert_scene_ref(
        db,
        provider="p",
        collection="c",
        item_id="near",
        acquired_at=now_utc(),
        cloud_cover_percent=None,
        geojson=FOOT,
        metadata="{}",
    )
    far = await scenes.upsert_scene_ref(
        db,
        provider="p",
        collection="c",
        item_id="far",
        acquired_at=now_utc(),
        cloud_cover_percent=None,
        geojson='{"type":"Polygon","coordinates":[[[10,10],[11,10],[11,11],[10,11],[10,10]]]}',
        metadata="{}",
    )
    assert near is not None and far is not None
    assert await scenes.scene_ref_intersects_site(db, scene_id=near.id_, site_id=site.id_) is True
    assert await scenes.scene_ref_intersects_site(db, scene_id=far.id_, site_id=site.id_) is False
    assert (
        await scenes.scene_ref_intersects_site(db, scene_id=uuid.uuid4(), site_id=site.id_) is False
    )


# --- geometry rules that live in the database ---------------------------------------------------


async def test_a_tiny_valid_polygon_survives_a_round_trip_at_full_precision(db: Conn) -> None:
    poly = square(-93.305123456789, 44.947123456789, 0.00002, 0.00002)  # about 2 m on a side
    row = await sites.create_site(db, name="tiny", description=None, geojson=poly)
    assert row is not None and 1 <= row.area_square_meters < 10
    out = json.loads(row.geometry_geojson)["coordinates"][0][0]
    sent = json.loads(poly)["coordinates"][0]
    assert len(out) == len(sent) == 5
    for got, want in zip(out, sent, strict=True):
        # The default 9 decimals would be off by up to 5e-10, which is a quarter of this polygon.
        assert got == pytest.approx(want, abs=1e-12)


async def test_area_limits_are_enforced_by_the_database(db: Conn) -> None:
    with pytest.raises(asyncpg.CheckViolationError, match="sites_area_range"):
        await sites.create_site(
            db, name="sub-metre", description=None, geojson=square(0, 0, 4e-6, 4e-6)
        )
    ok = await sites.create_site(
        db, name="9.8k", description=None, geojson=square(0, 0, 0.89, 0.89)
    )
    assert ok is not None and ok.area_square_meters < 1e10
    with pytest.raises(asyncpg.CheckViolationError, match="sites_area_range"):
        await sites.create_site(
            db, name="10.3k", description=None, geojson=square(0, 0, 0.91, 0.91)
        )


async def test_valid_edge_cases_the_api_must_also_accept(db: Conn) -> None:
    on_180 = '{"type":"Polygon","coordinates":[[[179.99,10],[180,10],[180,10.01],[179.99,10.01],[179.99,10]]]}'
    assert await sites.create_site(db, name="x", description=None, geojson=on_180) is not None
    pole = '{"type":"Polygon","coordinates":[[[0,89.9],[0.1,89.9],[0.1,90],[0,90],[0,89.9]]]}'
    assert await sites.create_site(db, name="p", description=None, geojson=pole) is not None
    cw = '{"type":"Polygon","coordinates":[[[0,0],[0,0.01],[0.01,0.01],[0.01,0],[0,0]]]}'
    clockwise = await sites.create_site(db, name="cw", description=None, geojson=cw)
    assert clockwise is not None
    assert json.loads(clockwise.geometry_geojson)["coordinates"][0][0][:3] == [
        [0, 0],
        [0, 0.01],
        [0.01, 0.01],
    ]  # winding and vertex order are preserved as submitted


async def test_scene_footprints_have_no_site_area_limit(db: Conn) -> None:
    big = square(-120, 30, 5, 5)  # roughly 300,000 km2
    row = await scenes.upsert_scene_ref(
        db,
        provider="p",
        collection="c",
        item_id="big",
        acquired_at=now_utc(),
        cloud_cover_percent=None,
        geojson=big,
        metadata="{}",
    )
    assert row is not None  # a provider footprint is not an AOI


# --- migration 00003 ----------------------------------------------------------------------------


async def test_migration_00003_backfills_review_order_and_lease_tokens_and_goes_down(
    make_database: DatabaseFactory,
) -> None:
    conn, url = await make_database(2)
    site_id = await conn.fetchval(
        "INSERT INTO sites (name, geom) VALUES ('s', ST_Multi(ST_GeomFromGeoJSON($1))) RETURNING id",
        FOOT,
    )
    scene_ids = [
        await conn.fetchval(
            """INSERT INTO scene_refs (provider, collection, item_id, acquired_at, footprint)
               VALUES ('p','c',$1, now(), ST_Multi(ST_GeomFromGeoJSON($2))) RETURNING id""",
            item,
            FOOT,
        )
        for item in ("a", "b")
    ]
    comparison_id = await conn.fetchval(
        """INSERT INTO comparisons (site_id, before_scene_id, after_scene_id, idempotency_key,
               request_hash, data_mode, render_parameters, provenance)
           VALUES ($1,$2,$3,'key-upgrade1',$4,'synthetic_demo','{}','{}') RETURNING id""",
        site_id,
        scene_ids[0],
        scene_ids[1],
        HASH,
    )
    await conn.execute(
        """INSERT INTO jobs (comparison_id, state, attempts, lease_owner, lease_expires_at, started_at)
           VALUES ($1,'running',1,'w1', now() + interval '1 hour', now())""",
        comparison_id,
    )
    base = dt.datetime(2026, 1, 1, tzinfo=dt.UTC)
    # Inserted out of time order: created_at, not insertion order, defines history at level 2.
    for minutes, note in ((5, "third"), (1, "first"), (3, "second")):
        await conn.execute(
            """INSERT INTO reviews (comparison_id, decision, note, actor_label, created_at)
               VALUES ($1,'uncertain',$2,'x',$3)""",
            comparison_id,
            note,
            base + dt.timedelta(minutes=minutes),
        )

    goose(url, "up")
    rows = await conn.fetch("SELECT note FROM reviews ORDER BY seq")
    assert [r["note"] for r in rows] == ["first", "second", "third"]
    assert await conn.fetchval("SELECT lease_token IS NOT NULL FROM jobs") is True
    new = await reviews.create_review(
        conn, comparison_id=comparison_id, decision="uncertain", note="fourth", actor_label="x"
    )
    assert new is not None and new.seq > 3  # the sequence continues after the backfill
    with pytest.raises(asyncpg.ObjectNotInPrerequisiteStateError):  # trigger is active again
        await conn.execute("UPDATE reviews SET note = 'edited'")

    goose(url, "down")  # back to level 2; rows survive, the new column is gone
    assert await conn.fetchval("SELECT count(*) FROM reviews") == 4
    assert (
        await conn.fetchval(
            "SELECT count(*) FROM information_schema.columns WHERE table_name='reviews' AND column_name='seq'"
        )
        == 0
    )
    goose(url, "up")
