"""Sites through the real stack (ASGI -> asyncpg -> PostGIS): constraints, nulls, paging."""

import asyncio
from typing import Any

import httpx
import pytest

from sitewatch.runtime import Runtime
from support import FAR_SQUARE, SQUARE, make_site, polygon

pytestmark = pytest.mark.db


async def site_count(rt: Runtime) -> int:
    async with rt.connection() as conn:
        count: int = await conn.fetchval("SELECT count(*) FROM sites")
    return count


def error_pointers(response: httpx.Response) -> list[str]:
    assert response.headers["content-type"].startswith("application/problem+json")
    return [e["pointer"] for e in response.json().get("errors", [])]


async def test_create_and_read_round_trips_geometry_as_a_multipolygon(
    client: httpx.AsyncClient,
) -> None:
    created = await client.post("/sites", json={"name": "alpha", "geometry": polygon()})
    assert created.status_code == 201
    site = created.json()
    assert created.headers["location"] == f"/sites/{site['id']}"
    assert site["areaSquareMeters"] > 0
    assert site["createdAt"].endswith("Z")
    assert site["geometry"] == {"type": "MultiPolygon", "coordinates": [[SQUARE]]}

    detail = await client.get(f"/sites/{site['id']}")
    assert detail.status_code == 200
    assert detail.json()["recentComparisons"] == []
    assert {k: v for k, v in detail.json().items() if k != "recentComparisons"} == site


@pytest.mark.parametrize(
    ("extra", "expected"),
    [
        ({}, None),
        ({"description": None}, None),
        ({"description": ""}, ""),
        ({"description": "hi"}, "hi"),
    ],
)
async def test_description_is_optional_nullable_and_an_empty_string_is_a_value(
    client: httpx.AsyncClient, extra: dict[str, Any], expected: str | None
) -> None:
    response = await client.post("/sites", json={"name": "d", "geometry": polygon(), **extra})
    assert response.status_code == 201
    body = response.json()
    assert "description" in body and body["description"] == expected
    assert (await client.get(f"/sites/{body['id']}")).json()["description"] == expected


async def test_names_count_characters_not_bytes(client: httpx.AsyncClient) -> None:
    assert (
        await client.post("/sites", json={"name": "é" * 120, "geometry": polygon()})
    ).status_code == 201
    assert (
        await client.post("/sites", json={"name": "é" * 121, "geometry": polygon()})
    ).status_code == 400


async def test_geometry_is_stored_and_returned_with_full_precision_and_winding(
    client: httpx.AsyncClient,
) -> None:
    ring = [
        [-93.305123456789, 44.947123456789],
        [-93.305123456789, 44.947143456789],
        [-93.305103456789, 44.947143456789],
        [-93.305103456789, 44.947123456789],
        [-93.305123456789, 44.947123456789],
    ]
    site = await make_site(client, "tiny-cw", ring)
    assert site["geometry"]["coordinates"][0][0] == ring
    assert site["areaSquareMeters"] >= 1


async def test_a_multipolygon_with_a_hole_keeps_both_rings(client: httpx.AsyncClient) -> None:
    outer = [[-93.2, 44.9], [-93.18, 44.9], [-93.18, 44.92], [-93.2, 44.92], [-93.2, 44.9]]
    hole = [
        [-93.195, 44.905],
        [-93.185, 44.905],
        [-93.185, 44.915],
        [-93.195, 44.915],
        [-93.195, 44.905],
    ]
    geometry = {"type": "MultiPolygon", "coordinates": [[outer, hole]]}
    response = await client.post("/sites", json={"name": "holed", "geometry": geometry})
    assert response.status_code == 201
    assert response.json()["geometry"]["coordinates"][0][1] == hole


async def test_boundary_vertices_on_180_and_the_pole_are_valid(client: httpx.AsyncClient) -> None:
    for ring in (
        [[179.99, 10], [180, 10], [180, 10.01], [179.99, 10.01], [179.99, 10]],
        [[0, 89.9], [0.1, 89.9], [0.1, 90], [0, 90], [0, 89.9]],
    ):
        await make_site(client, "edge", ring)


@pytest.mark.parametrize(
    ("label", "ring"),
    [
        (
            "self-intersecting bowtie",
            [[-93.3, 44.9], [-93.29, 44.91], [-93.29, 44.9], [-93.3, 44.91], [-93.3, 44.9]],
        ),
        ("area above 10,000 km2", [[0, 0], [2, 0], [2, 2], [0, 2], [0, 0]]),
        (
            "area below one square metre",
            [[0, 0], [0.000004, 0], [0.000004, 0.000004], [0, 0.000004], [0, 0]],
        ),
        ("zero area", [[0, 0], [1, 0], [2, 0], [0, 0]]),
    ],
)
async def test_the_database_checks_reject_geometry_the_api_layer_cannot_judge(
    client: httpx.AsyncClient, runtime: Runtime, label: str, ring: list[list[float]]
) -> None:
    response = await client.post("/sites", json={"name": label, "geometry": polygon(ring)})
    assert response.status_code == 400, label
    assert error_pointers(response) == ["/geometry"]
    assert await site_count(runtime) == 0, "a rejected site leaves nothing behind"


async def test_a_hole_outside_its_exterior_is_rejected_by_postgis(
    client: httpx.AsyncClient, runtime: Runtime
) -> None:
    outer = [[0, 0], [0.01, 0], [0.01, 0.01], [0, 0.01], [0, 0]]
    outside = [[1, 1], [1.001, 1], [1.001, 1.001], [1, 1.001], [1, 1]]
    geometry = {"type": "Polygon", "coordinates": [outer, outside]}
    response = await client.post("/sites", json={"name": "bad hole", "geometry": geometry})
    assert response.status_code == 400
    assert error_pointers(response) == ["/geometry"]
    assert await site_count(runtime) == 0


async def test_the_area_limits_are_inclusive_of_the_documented_range(
    client: httpx.AsyncClient,
) -> None:
    assert (
        await client.post(
            "/sites",
            json={
                "name": "9k",
                "geometry": polygon([[0, 0], [0.89, 0], [0.89, 0.89], [0, 0.89], [0, 0]]),
            },
        )
    ).status_code == 201
    assert (
        await client.post(
            "/sites",
            json={
                "name": "10k+",
                "geometry": polygon([[0, 0], [0.91, 0], [0.91, 0.91], [0, 0.91], [0, 0]]),
            },
        )
    ).status_code == 400


async def test_text_postgres_cannot_store_is_a_400_not_a_500(
    client: httpx.AsyncClient, runtime: Runtime
) -> None:
    nul = await client.post("/sites", json={"name": "a\x00b", "geometry": polygon()})
    assert nul.status_code == 400 and error_pointers(nul) == ["/name"]
    surrogate = await client.post(
        "/sites",
        content=b'{"name": "lone \\ud800", "geometry": {"type": "Polygon",'
        b' "coordinates": [[[0,0],[1,0],[1,1],[0,0]]]}}',
        headers={"content-type": "application/json"},
    )
    assert surrogate.status_code == 400 and error_pointers(surrogate) == []
    assert await site_count(runtime) == 0


async def test_listing_pages_newest_first_with_opaque_cursors(client: httpx.AsyncClient) -> None:
    ids = [(await make_site(client, f"page-{n}"))["id"] for n in range(5)]
    first = (await client.get("/sites?limit=2")).json()
    assert [s["id"] for s in first["items"]] == ids[:-3:-1]
    assert first["nextCursor"]
    second = (await client.get(f"/sites?limit=2&cursor={first['nextCursor']}")).json()
    assert [s["id"] for s in second["items"]] == [ids[2], ids[1]]
    last = (await client.get(f"/sites?limit=2&cursor={second['nextCursor']}")).json()
    assert [s["id"] for s in last["items"]] == [ids[0]]
    assert last["nextCursor"] is None
    exact = (await client.get("/sites?limit=5")).json()
    assert len(exact["items"]) == 5 and exact["nextCursor"] is None


async def test_an_empty_list_is_an_array_and_a_foreign_cursor_is_rejected(
    client: httpx.AsyncClient,
) -> None:
    assert (await client.get("/sites")).json() == {"items": [], "nextCursor": None}
    await make_site(client, "one")
    review_cursor = "eyJrIjoicmV2aWV3cyIsImIiOiJ4IiwicCI6WzNdfQ"
    for cursor in ("garbage", review_cursor):
        response = await client.get(f"/sites?cursor={cursor}")
        assert response.status_code == 400 and error_pointers(response) == ["cursor"]


async def test_concurrent_creates_all_succeed_with_distinct_ids(client: httpx.AsyncClient) -> None:
    responses = await asyncio.gather(
        *(
            client.post("/sites", json={"name": f"par-{n}", "geometry": polygon(FAR_SQUARE)})
            for n in range(12)
        )
    )
    assert {r.status_code for r in responses} == {201}
    assert len({r.json()["id"] for r in responses}) == 12


async def test_getting_an_unknown_site_is_a_404_problem(client: httpx.AsyncClient) -> None:
    response = await client.get("/sites/00000000-0000-4000-8000-000000000001")
    assert response.status_code == 404
    assert response.json()["code"] == "not_found"


async def test_readiness_needs_the_current_schema_version(
    client: httpx.AsyncClient, runtime: Runtime
) -> None:
    ready = await client.get("/health/ready")
    assert ready.status_code == 200
    assert ready.json() == {
        "status": "ready",
        "database": "ok",
        "schemaVersion": 3,
        "requiredSchemaVersion": 3,
    }
    async with runtime.connection() as conn:
        await conn.execute("UPDATE goose_db_version SET is_applied = false WHERE version_id = 3")
    stale = await client.get("/health/ready")
    assert stale.status_code == 503
    assert stale.json() == {
        "status": "not_ready",
        "database": "ok",
        "schemaVersion": 2,
        "requiredSchemaVersion": 3,
    }
    async with runtime.connection() as conn:
        await conn.execute("DROP TABLE goose_db_version")
    unmigrated = await client.get("/health/ready")
    assert unmigrated.status_code == 503
    assert unmigrated.json()["schemaVersion"] == 0
