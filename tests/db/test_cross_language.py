"""Cross-language round trip, driven by tests/db/run.py.

    go-write -> python-read, then python-write -> go-read, on one migrated database.

SITEWATCH_XLANG_PHASE selects the phase; without it these tests skip. The Go halves live in
services/api-go/internal/db/xlang_test.go and use the same fixtures/db/xlang.json.
"""

from __future__ import annotations

import datetime as dt
import decimal
import json
import os
from typing import TYPE_CHECKING

import asyncpg
import pytest
from conftest import ROOT, site_fixtures
from sitewatch.generated.db import comparisons, jobs, reviews, scenes, sites

if TYPE_CHECKING:
    Conn = asyncpg.Connection[asyncpg.Record]

HASH = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"


def setup(phase: str) -> tuple[str, dict[str, object], dict[str, object]]:
    if os.environ.get("SITEWATCH_XLANG_PHASE") != phase:
        pytest.skip(f"SITEWATCH_XLANG_PHASE != {phase!r} (run via tests/db/run.py)")
    url = os.environ.get("SITEWATCH_XLANG_DATABASE_URL")
    assert url, "SITEWATCH_XLANG_DATABASE_URL must be set"
    fx = json.loads((ROOT / "fixtures" / "db" / "xlang.json").read_text(encoding="utf-8"))
    return url, fx, site_fixtures()[fx["siteFixtureId"]]


def parse_ts(value: str) -> dt.datetime:
    return dt.datetime.fromisoformat(value.replace("Z", "+00:00"))


def wrap_as_multi(polygon: dict[str, object]) -> dict[str, object]:
    assert polygon["type"] == "Polygon"
    return {"type": "MultiPolygon", "coordinates": [polygon["coordinates"]]}


async def test_xlang_python_write() -> None:
    url, fx, site = setup("python-write")
    scene = fx["scene"]
    review = fx["review"]
    assert isinstance(scene, dict) and isinstance(review, dict)
    conn = await asyncpg.connect(url)
    try:
        async with conn.transaction():
            created = await sites.create_site(
                conn, name="xlang-python", description=None, geojson=json.dumps(site["geometry"])
            )
            assert created is not None
            refs = []
            for item, key in (("before", "beforeAcquiredAt"), ("after", "afterAcquiredAt")):
                ref = await scenes.upsert_scene_ref(
                    conn,
                    provider=scene["provider"],
                    collection=scene["collection"],
                    item_id=f"python-{item}",
                    acquired_at=parse_ts(scene[key]),
                    cloud_cover_percent=decimal.Decimal(scene["cloudCoverPercent"]),
                    geojson=json.dumps(scene["footprint"]),
                    metadata=json.dumps(scene["metadata"], ensure_ascii=False),
                )
                assert ref is not None
                refs.append(ref.id_)
            cmp = await comparisons.create_comparison(
                conn,
                site_id=created.id_,
                before_scene_id=refs[0],
                after_scene_id=refs[1],
                idempotency_key="xlang-key-python",
                request_hash=HASH,
                data_mode="synthetic_demo",
                render_parameters='{"width":128,"height":128,"bandCombination":"true_color"}',
                provenance='{"renderedAt":null}',
            )
            assert cmp is not None
            assert (
                await jobs.create_job(
                    conn, comparison_id=cmp.id_, max_attempts=3, run_after=dt.datetime.now(dt.UTC)
                )
                is not None
            )
            assert (
                await reviews.create_review(
                    conn,
                    comparison_id=cmp.id_,
                    decision=review["decision"],
                    note=review["note"],
                    actor_label="local-demo-user",
                )
                is not None
            )
    finally:
        await conn.close()


async def test_xlang_python_read() -> None:
    url, fx, site = setup("python-read")
    scene = fx["scene"]
    review = fx["review"]
    assert isinstance(scene, dict) and isinstance(review, dict)
    conn = await asyncpg.connect(url)
    try:
        by_key = await comparisons.get_comparison_by_idempotency_key(
            conn, idempotency_key="xlang-key-go"
        )
        assert by_key is not None, "the Go-written comparison is visible"
        assert by_key.state == "queued"
        cmp = await comparisons.get_comparison(conn, id_=by_key.comparison_id)
        assert cmp is not None and cmp.job_id == by_key.job_id

        got = await sites.get_site(conn, id_=cmp.site_id)
        assert got is not None and got.name == "xlang-go"
        assert json.loads(got.geometry_geojson) == site["geometry"]  # exact, including the hole
        srid, area = await conn.fetchrow(
            "SELECT ST_SRID(geom), ST_Area(geom::geography) FROM sites WHERE id = $1", got.id_
        )  # type: ignore[misc]
        assert srid == 4326
        assert got.area_square_meters == pytest.approx(area, abs=1e-6)

        ref = await scenes.get_scene_ref(conn, id_=cmp.before_scene_id)
        assert ref is not None
        assert ref.cloud_cover_percent == decimal.Decimal(str(scene["cloudCoverPercent"]))
        assert json.loads(ref.metadata) == scene["metadata"]
        assert ref.acquired_at == parse_ts(str(scene["beforeAcquiredAt"]))
        assert json.loads(ref.footprint_geojson) == wrap_as_multi(scene["footprint"])  # type: ignore[arg-type]

        listed = await reviews.list_reviews_for_comparison(conn, comparison_id=cmp.id_, limit=10)
        assert len(listed) == 1
        assert listed[0].decision == review["decision"]
        assert listed[0].note == review["note"]  # exact Unicode text
    finally:
        await conn.close()
