"""Database contract tests through the GENERATED Python query code (sqlc-gen-better-python + asyncpg).

They mirror services/api-go/internal/db/contract_test.go against the same migrations and the same
named SQL, on a real PostGIS server. A passing run means the generated Python path handles the
spatial, nullable, numeric, JSON, transaction and no-row cases for this project's workload.
"""

from __future__ import annotations

import datetime as dt
import decimal
import json
import uuid
from typing import TYPE_CHECKING

import asyncpg
import pytest
from conftest import DatabaseFactory, goose, site_fixtures
from sitewatch.generated.db import (
    artifacts,
    comparisons,
    health,
    jobs,
    reviews,
    scenes,
    sites,
)

POLY = '{"type":"Polygon","coordinates":[[[-93.3,44.9],[-93.29,44.9],[-93.29,44.91],[-93.3,44.91],[-93.3,44.9]]]}'
FOOT = '{"type":"Polygon","coordinates":[[[-93.31,44.94],[-93.29,44.94],[-93.29,44.96],[-93.31,44.96],[-93.31,44.94]]]}'
HASH = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
if TYPE_CHECKING:
    Conn = asyncpg.Connection[asyncpg.Record]


def at(sec: int) -> dt.datetime:
    return dt.datetime(2026, 11, 25, 12, 0, sec, tzinfo=dt.UTC)


async def make_site(conn: Conn, name: str = "s", geojson: str = POLY) -> sites.CreateSiteRow:
    row = await sites.create_site(conn, name=name, description=None, geojson=geojson)
    assert row is not None
    return row


async def test_site_round_trip_preserves_order_srid_and_area(db: Conn) -> None:
    fx = site_fixtures()["polygon-valid"]
    row = await make_site(db, str(fx["name"]), json.dumps(fx["geometry"]))

    geometry = json.loads(row.geometry_geojson)
    assert geometry["type"] == "MultiPolygon"  # a Polygon is stored as a one-polygon MultiPolygon
    assert geometry["coordinates"][0][0][0] == [-93.305, 44.947]  # longitude first
    assert row.description is None
    assert 500_000 < row.area_square_meters < 600_000
    assert await db.fetchval("SELECT ST_SRID(geom) FROM sites WHERE id = $1", row.id_) == 4326


async def test_invalid_and_unsupported_geometry_is_rejected_by_the_database(db: Conn) -> None:
    fixtures = site_fixtures()
    for fid in ("polygon-self-intersecting", "polygon-out-of-range"):
        with pytest.raises(asyncpg.CheckViolationError):
            await sites.create_site(
                db, name=fid, description=None, geojson=json.dumps(fixtures[fid]["geometry"])
            )
    for fid in ("polygon-unclosed-ring", "polygon-3d"):
        with pytest.raises(asyncpg.PostgresError):
            await sites.create_site(
                db, name=fid, description=None, geojson=json.dumps(fixtures[fid]["geometry"])
            )

    # Documented boundary: antimeridian-spanning rings are valid planar polygons and a small one passes
    # the database's area rule, so only the API's edge rule (|delta longitude| > 180) rejects it. The
    # larger fixture ring is rejected by the area CHECK instead (it is about 12,000 km2).
    small_anti = '{"type":"Polygon","coordinates":[[[179.95,10],[-179.95,10],[-179.95,10.05],[179.95,10.05],[179.95,10]]]}'
    assert (
        await sites.create_site(db, name="anti", description=None, geojson=small_anti) is not None
    )
    anti = fixtures["polygon-antimeridian"]["geometry"]
    with pytest.raises(asyncpg.CheckViolationError, match="sites_area_range"):
        await sites.create_site(db, name="anti-big", description=None, geojson=json.dumps(anti))


async def test_polygon_hole_and_spatial_predicate(db: Conn) -> None:
    holed = site_fixtures()["multipolygon-with-hole"]
    site = await make_site(db, str(holed["name"]), json.dumps(holed["geometry"]))

    in_hole = '{"type":"Polygon","coordinates":[[[-93.192,44.908],[-93.188,44.908],[-93.188,44.912],[-93.192,44.912],[-93.192,44.908]]]}'
    assert list(await sites.list_sites_intersecting_geometry(db, geojson=in_hole, limit=10)) == []

    on_solid = '{"type":"Polygon","coordinates":[[[-93.199,44.901],[-93.197,44.901],[-93.197,44.903],[-93.199,44.903],[-93.199,44.901]]]}'
    hit = await sites.list_sites_intersecting_geometry(db, geojson=on_solid, limit=10)
    assert [r.id_ for r in hit] == [site.id_]

    point = '{"type":"Point","coordinates":[-93.165,44.905]}'
    assert len(await sites.list_sites_intersecting_geometry(db, geojson=point, limit=10)) == 1


async def test_no_row_and_empty_list(db: Conn) -> None:
    assert await sites.get_site(db, id_=uuid.uuid4()) is None  # no row -> None, not an exception
    result = await sites.list_sites(db, limit=10)
    assert list(result) == []


async def test_keyset_pagination_is_stable_and_complete(db: Conn) -> None:
    ids = {(await make_site(db)).id_ for _ in range(5)}
    seen: list[uuid.UUID] = []
    page = list(await sites.list_sites(db, limit=2))
    while page:
        seen += [r.id_ for r in page]
        last = page[-1]
        page = list(
            await sites.list_sites_after(db, created_at=last.created_at, id_=last.id_, limit=2)
        )
    assert len(seen) == 5 and len(set(seen)) == 5
    assert set(seen) == ids


async def test_transaction_rollback_leaves_nothing_behind(db: Conn) -> None:
    tx = db.transaction()
    await tx.start()
    row = await make_site(db, "rolled-back")
    assert await sites.get_site(db, id_=row.id_) is not None  # visible inside the transaction
    await tx.rollback()
    assert await sites.get_site(db, id_=row.id_) is None  # same connection as the generated queries


async def test_scene_ref_nullable_numeric_json_and_upsert(db: Conn) -> None:
    first = await scenes.upsert_scene_ref(
        db,
        provider="synthetic",
        collection="demo",
        item_id="a",
        acquired_at=at(0),
        cloud_cover_percent=decimal.Decimal("33.33"),
        geojson=FOOT,
        metadata='{"n":1,"nested":{"b":[1,2]}}',
    )
    assert first is not None
    assert first.cloud_cover_percent == decimal.Decimal("33.33")  # exact, no float error
    assert json.loads(first.metadata) == {"n": 1, "nested": {"b": [1, 2]}}

    again = await scenes.upsert_scene_ref(
        db,
        provider="synthetic",
        collection="demo",
        item_id="a",
        acquired_at=at(0),
        cloud_cover_percent=None,
        geojson=FOOT,
        metadata="{}",
    )
    assert again is not None and again.id_ == first.id_
    assert again.cloud_cover_percent is None  # NULL, never 0

    with pytest.raises(asyncpg.CheckViolationError):  # metadata must be a JSON object
        await scenes.upsert_scene_ref(
            db,
            provider="synthetic",
            collection="demo",
            item_id="b",
            acquired_at=at(1),
            cloud_cover_percent=None,
            geojson=FOOT,
            metadata="[1,2]",
        )
    with pytest.raises(asyncpg.CheckViolationError):  # out of 0..100
        await scenes.upsert_scene_ref(
            db,
            provider="synthetic",
            collection="demo",
            item_id="c",
            acquired_at=at(2),
            cloud_cover_percent=decimal.Decimal("100.01"),
            geojson=FOOT,
            metadata="{}",
        )


async def seed_workflow(db: Conn, key: str) -> tuple[uuid.UUID, uuid.UUID, uuid.UUID, uuid.UUID]:
    site = await make_site(db, f"wf-{key}", FOOT)
    refs = []
    for item, sec in ((f"before-{key}", 1), (f"after-{key}", 2)):
        ref = await scenes.upsert_scene_ref(
            db,
            provider="synthetic",
            collection="demo",
            item_id=item,
            acquired_at=at(sec),
            cloud_cover_percent=None,
            geojson=FOOT,
            metadata="{}",
        )
        assert ref is not None
        refs.append(ref.id_)
    comparison = await comparisons.create_comparison(
        db,
        site_id=site.id_,
        before_scene_id=refs[0],
        after_scene_id=refs[1],
        idempotency_key=key,
        request_hash=HASH,
        data_mode="synthetic_demo",
        render_parameters='{"width":128,"height":128,"bandCombination":"true_color"}',
        provenance='{"renderedAt":null}',
    )
    assert comparison is not None
    job = await jobs.create_job(
        db, comparison_id=comparison.id_, max_attempts=3, run_after=dt.datetime.now(dt.UTC)
    )
    assert job is not None
    return site.id_, refs[0], comparison.id_, job.id_


async def test_comparison_and_job_are_atomic_and_idempotent(db: Conn) -> None:
    site_id, before, comparison_id, job_id = await seed_workflow(db, "key-aaaaaaaa")
    found = await comparisons.get_comparison_by_idempotency_key(db, idempotency_key="key-aaaaaaaa")
    assert found is not None
    assert (found.comparison_id, found.job_id, found.state) == (comparison_id, job_id, "queued")

    with_same_key = (
        await comparisons.create_comparison(  # a replay inserts nothing (ON CONFLICT DO NOTHING)
            db,
            site_id=site_id,
            before_scene_id=before,
            after_scene_id=uuid.uuid4(),
            idempotency_key="key-aaaaaaaa",
            request_hash=HASH,
            data_mode="synthetic_demo",
            render_parameters="{}",
            provenance="{}",
        )
    )
    assert with_same_key is None
    assert await db.fetchval("SELECT count(*) FROM comparisons") == 1
    assert await db.fetchval("SELECT count(*) FROM jobs") == 1

    tx = db.transaction()
    await tx.start()
    await comparisons.create_comparison(
        db,
        site_id=site_id,
        before_scene_id=before,
        after_scene_id=await _other_scene(db, before),
        idempotency_key="key-bbbbbbbb",
        request_hash=HASH,
        data_mode="synthetic_demo",
        render_parameters="{}",
        provenance="{}",
    )
    await tx.rollback()
    assert (
        await comparisons.get_comparison_by_idempotency_key(db, idempotency_key="key-bbbbbbbb")
        is None
    )

    with pytest.raises(asyncpg.CheckViolationError):  # identical before/after
        await comparisons.create_comparison(
            db,
            site_id=site_id,
            before_scene_id=before,
            after_scene_id=before,
            idempotency_key="key-cccccccc",
            request_hash=HASH,
            data_mode="synthetic_demo",
            render_parameters="{}",
            provenance="{}",
        )

    recent = await comparisons.list_recent_comparisons_for_site(db, site_id=site_id, limit=10)
    assert len(recent) == 1 and recent[0].before_acquired_at < recent[0].after_acquired_at


async def _other_scene(db: Conn, not_this: uuid.UUID) -> uuid.UUID:
    row = await db.fetchrow("SELECT id FROM scene_refs WHERE id <> $1 LIMIT 1", not_this)
    assert row is not None
    return uuid.UUID(str(row["id"]))


RENDERED = '{"renderedAt":"2026-11-25T12:30:00Z"}'


def artifact_args(comparison_id: uuid.UUID, role: str) -> dict[str, object]:
    return {
        "comparison_id": comparison_id,
        "role": role,
        "storage_key": f"{comparison_id}/{role}.png",
        "sha256": "a" * 64,
        "media_type": "image/png",
        "byte_size": 100,
        "width": 128,
        "height": 128,
        "bound_west": -93.305,
        "bound_south": 44.947,
        "bound_east": -93.295,
        "bound_north": 44.953,
        "acquired_at": at(1),
    }


async def publish_result(
    db: Conn, comparison_id: uuid.UUID, token: uuid.UUID, now: dt.datetime
) -> None:
    """What a worker does inside one transaction before it completes the job."""
    updated = await comparisons.update_comparison_provenance(
        db, comparison_id=comparison_id, provenance=RENDERED, lease_token=token, now=now
    )
    assert updated == 1
    for role in ("before", "after"):
        row = await artifacts.upsert_artifact(
            db,
            **artifact_args(comparison_id, role),
            lease_token=token,
            now=now,  # type: ignore[arg-type]
        )
        assert row is not None


async def test_job_lease_claim_retry_and_stale_completion(db: Conn) -> None:
    _, _, comparison_id, job_id = await seed_workflow(db, "key-jobsjobs")
    now = dt.datetime.now(dt.UTC).replace(microsecond=0)
    claim_at = now + dt.timedelta(minutes=1)
    lease = claim_at + dt.timedelta(seconds=30)

    assert (
        await jobs.claim_next_job(
            db, updated_at=now - dt.timedelta(hours=1), lease_owner="w1", lease_expires_at=lease
        )
        is None
    )
    claimed = await jobs.claim_next_job(
        db, updated_at=claim_at, lease_owner="w1", lease_expires_at=lease
    )
    assert claimed is not None and claimed.id_ == job_id and claimed.attempts == 1
    assert claimed.lease_token is not None
    assert (
        await jobs.claim_next_job(
            db,
            updated_at=claim_at + dt.timedelta(seconds=10),
            lease_owner="w2",
            lease_expires_at=lease,
        )
        is None
    )

    later = lease + dt.timedelta(minutes=1)
    reclaimed = await jobs.claim_next_job(
        db, updated_at=later, lease_owner="w2", lease_expires_at=later + dt.timedelta(seconds=30)
    )
    assert reclaimed is not None and reclaimed.attempts == 2  # at-least-once
    assert reclaimed.lease_token is not None and reclaimed.lease_token != claimed.lease_token

    # The first holder's token is stale after reclamation.
    assert (
        await jobs.complete_job_succeeded(
            db, updated_at=later, id_=job_id, lease_token=claimed.lease_token
        )
        == 0
    )
    # Even the current holder cannot complete before the result is published.
    assert (
        await jobs.complete_job_succeeded(
            db, updated_at=later, id_=job_id, lease_token=reclaimed.lease_token
        )
        == 0
    )
    await publish_result(db, comparison_id, reclaimed.lease_token, later)
    assert (
        await jobs.complete_job_succeeded(
            db, updated_at=later, id_=job_id, lease_token=reclaimed.lease_token
        )
        == 1
    )
    job = await jobs.get_job(db, id_=job_id)
    assert (
        job is not None
        and job.state == "succeeded"
        and job.finished_at is not None
        and job.failure_code is None
    )


async def test_job_failure_and_exhausted_lease(db: Conn) -> None:
    _, _, _, job_id = await seed_workflow(db, "key-failfail")
    now = dt.datetime.now(dt.UTC).replace(microsecond=0)
    for attempt in (1, 2, 3):
        t = now + dt.timedelta(hours=attempt)
        claimed = await jobs.claim_next_job(
            db, updated_at=t, lease_owner="w1", lease_expires_at=t + dt.timedelta(seconds=1)
        )
        assert claimed is not None and claimed.attempts == attempt
        if attempt < 3:
            assert (
                await jobs.schedule_job_retry(
                    db,
                    updated_at=t,
                    id_=job_id,
                    run_after=t + dt.timedelta(minutes=1),
                    lease_token=claimed.lease_token,
                )
                == 1
            )
    after = now + dt.timedelta(hours=10)
    assert (
        await jobs.claim_next_job(db, updated_at=after, lease_owner="w1", lease_expires_at=after)
        is None
    )
    assert await jobs.fail_expired_exhausted_jobs(db, updated_at=after) == 1
    job = await jobs.get_job(db, id_=job_id)
    assert job is not None and job.state == "failed" and job.failure_code == "internal_error"
    with pytest.raises(asyncpg.CheckViolationError):
        await db.execute("UPDATE jobs SET failure_code = NULL WHERE id = $1", job_id)


async def test_artifact_upsert_is_fenced_retry_safe_constrained_and_published_on_success(
    db: Conn,
) -> None:
    _, _, comparison_id, job_id = await seed_workflow(db, "key-artifact")
    now = dt.datetime.now(dt.UTC).replace(microsecond=0) + dt.timedelta(minutes=1)
    claimed = await jobs.claim_next_job(
        db, updated_at=now, lease_owner="w1", lease_expires_at=now + dt.timedelta(seconds=30)
    )
    assert claimed is not None and claimed.lease_token is not None
    token = claimed.lease_token
    base = artifact_args(comparison_id, "before")

    first = await artifacts.upsert_artifact(db, **base, lease_token=token, now=now)  # type: ignore[arg-type]
    assert first is not None and first.crs == "EPSG:4326"
    second = await artifacts.upsert_artifact(
        db,
        **{**base, "byte_size": 200},  # type: ignore[arg-type]
        lease_token=token,
        now=now,
    )
    assert second is not None and second.id_ == first.id_ and second.byte_size == 200
    with pytest.raises(asyncpg.CheckViolationError):  # west >= east
        await artifacts.upsert_artifact(
            db,
            **{
                **artifact_args(comparison_id, "after"),
                "bound_west": -93.295,
                "bound_east": -93.305,
            },  # type: ignore[arg-type]
            lease_token=token,
            now=now,
        )

    # Fenced: another token, an expired lease, or no running job writes nothing and gets no row.
    assert (
        await artifacts.upsert_artifact(db, **base, lease_token=uuid.uuid4(), now=now)  # type: ignore[arg-type]
        is None
    )
    assert (
        await artifacts.upsert_artifact(
            db,
            **base,  # type: ignore[arg-type]
            lease_token=token,
            now=now + dt.timedelta(seconds=31),
        )
        is None
    )

    # Not visible until the job has succeeded.
    assert len(await artifacts.list_artifacts_for_comparison(db, comparison_id=comparison_id)) == 0
    assert await artifacts.get_artifact(db, id_=first.id_) is None
    await publish_result(db, comparison_id, token, now)
    assert await jobs.complete_job_succeeded(db, updated_at=now, id_=job_id, lease_token=token) == 1
    listed = await artifacts.list_artifacts_for_comparison(db, comparison_id=comparison_id)
    assert [a.role for a in listed] == ["before", "after"]
    assert (await artifacts.get_artifact(db, id_=first.id_)) is not None
    # Published results are immutable: the job is no longer running, so even the old token fails.
    assert (
        await artifacts.upsert_artifact(
            db, **{**base, "byte_size": 999}, lease_token=token, now=now
        )  # type: ignore[arg-type]
        is None
    )


async def test_reviews_are_append_only_and_ordered(db: Conn) -> None:
    _, _, comparison_id, _ = await seed_workflow(db, "key-reviews")
    r1 = await reviews.create_review(
        db,
        comparison_id=comparison_id,
        decision="change_observed",
        note="south-west",
        actor_label="local-demo-user",
    )
    r2 = await reviews.create_review(
        db,
        comparison_id=comparison_id,
        decision="uncertain",
        note=None,
        actor_label="local-demo-user",
    )
    assert r1 is not None and r2 is not None and r2.note is None
    listed = await reviews.list_reviews_for_comparison(db, comparison_id=comparison_id, limit=100)
    assert [r.id_ for r in listed] == [r2.id_, r1.id_]  # newest first
    assert r2.seq > r1.seq

    with pytest.raises(asyncpg.ObjectNotInPrerequisiteStateError):
        await db.execute("UPDATE reviews SET note = 'edited' WHERE id = $1", r1.id_)
    with pytest.raises(asyncpg.ObjectNotInPrerequisiteStateError):
        await db.execute("DELETE FROM reviews WHERE id = $1", r1.id_)
    with pytest.raises(asyncpg.CheckViolationError):
        await reviews.create_review(
            db, comparison_id=comparison_id, decision="approved", note=None, actor_label="x"
        )


async def test_schema_version_for_readiness(make_database: DatabaseFactory) -> None:
    full, _ = await make_database()
    assert await health.get_schema_version(full) == 3
    level1, _ = await make_database(1)
    assert await health.get_schema_version(level1) == 1


async def test_migration_upgrade_preserves_existing_rows_and_down_recovers(
    make_database: DatabaseFactory,
) -> None:
    conn, url = await make_database(1)
    site_id = await conn.fetchval(
        """INSERT INTO sites (name, geom) VALUES ('seeded-at-level-1',
           ST_Multi(ST_GeomFromGeoJSON('{"type":"Polygon","coordinates":[[[-93.305,44.947],[-93.295,44.947],[-93.295,44.953],[-93.305,44.953],[-93.305,44.947]]]}')))
           RETURNING id"""
    )
    goose(url, "up-to", "2")
    got = await sites.get_site(conn, id_=site_id)
    assert got is not None and got.name == "seeded-at-level-1"
    assert got.description is None  # new nullable column is NULL for existing rows
    assert got.area_square_meters > 500_000  # generated column backfilled

    goose(url, "down")  # controlled development recovery keeps the data
    assert (
        await conn.fetchval("SELECT name FROM sites WHERE id = $1", site_id) == "seeded-at-level-1"
    )
    goose(url, "up")
