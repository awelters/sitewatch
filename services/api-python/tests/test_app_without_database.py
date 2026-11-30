"""HTTP behaviour that needs no database: errors, request ids, limits, outage handling."""

import time
from collections.abc import AsyncIterator
from pathlib import Path
from typing import Any

import httpx
import pytest
import pytest_asyncio
from fastapi import FastAPI

from sitewatch.api.app import create_app
from sitewatch.config import Settings
from sitewatch.generated.api_models import Problem, Readiness
from sitewatch.providers.fake import FakeProvider
from sitewatch.runtime import Runtime, create_pool
from sitewatch.storage import ArtifactStore

FIXTURES = Path(__file__).resolve().parents[3] / "fixtures" / "planet"
POLY = {"type": "Polygon", "coordinates": [[[0, 0], [1, 0], [1, 1], [0, 0]]]}


@pytest_asyncio.fixture
async def dead_app(tmp_path: Path) -> AsyncIterator[FastAPI]:
    """An application whose database is unreachable (nothing listens on port 1)."""
    settings = Settings(
        database_url="postgresql://nobody:never@127.0.0.1:1/none",
        db_connect_timeout_seconds=0.5,
        db_acquire_timeout_seconds=0.5,
        readiness_timeout_seconds=1.0,
        artifact_dir=str(tmp_path),
        fixtures_dir=str(FIXTURES),
    )
    runtime = Runtime(
        settings=settings,
        pool=await create_pool(settings, application_name="test"),
        provider=FakeProvider(FIXTURES),
        store=ArtifactStore(tmp_path),
    )
    app = create_app(settings, runtime=runtime)
    async with app.router.lifespan_context(app):
        yield app
    await runtime.aclose()


@pytest_asyncio.fixture
async def client(dead_app: FastAPI) -> AsyncIterator[httpx.AsyncClient]:
    transport = httpx.ASGITransport(app=dead_app, raise_app_exceptions=False)
    async with httpx.AsyncClient(transport=transport, base_url="http://sitewatch.test") as http:
        yield http


def problem_of(response: httpx.Response, status: int, code: str) -> dict[str, Any]:
    assert response.status_code == status, response.text
    assert response.headers["content-type"].startswith("application/problem+json")
    body: dict[str, Any] = response.json()
    Problem.model_validate(body)
    assert body["status"] == status
    assert body["code"] == code
    assert response.headers["x-request-id"] == body["requestId"]
    return body


def pointers(body: dict[str, Any]) -> list[str]:
    return [e["pointer"] for e in body.get("errors", [])]


async def test_liveness_does_not_touch_the_database_or_the_provider(
    client: httpx.AsyncClient,
) -> None:
    response = await client.get("/health/live")
    assert response.status_code == 200
    assert response.json() == {"status": "ok"}
    assert response.headers["content-type"] == "application/json"


async def test_readiness_reports_an_unreachable_database_within_its_timeout(
    client: httpx.AsyncClient,
) -> None:
    began = time.monotonic()
    response = await client.get("/health/ready")
    assert time.monotonic() - began < 3
    assert response.status_code == 503
    assert response.headers["cache-control"] == "no-store"
    body = Readiness.model_validate(response.json())
    assert (body.status.value, body.database.value) == ("not_ready", "unavailable")
    assert body.schemaVersion is None
    assert body.requiredSchemaVersion == 3


async def test_a_database_outage_is_a_503_unavailable_problem_with_a_retry_hint(
    client: httpx.AsyncClient,
) -> None:
    response = await client.get("/sites")
    body = problem_of(response, 503, "unavailable")
    assert response.headers["retry-after"] == "5"
    assert body["retryAfterSeconds"] == 5
    assert "nobody" not in response.text
    assert "never" not in response.text


async def test_request_ids_are_echoed_when_valid_and_replaced_otherwise(
    client: httpx.AsyncClient,
) -> None:
    echoed = await client.get("/nope", headers={"X-Request-Id": "req-abc_123.X"})
    assert problem_of(echoed, 404, "not_found")["requestId"] == "req-abc_123.X"
    for bad in ("short", "has space in it", "x" * 129, "bad/char/here"):
        replaced = await client.get("/nope", headers={"X-Request-Id": bad})
        assert problem_of(replaced, 404, "not_found")["requestId"] != bad
    twice = await client.get(
        "/nope", headers=[("X-Request-Id", "aaaaaaaa"), ("X-Request-Id", "bbbbbbbb")]
    )
    assert problem_of(twice, 404, "not_found")["requestId"] not in {"aaaaaaaa", "bbbbbbbb"}
    ok = await client.get("/health/live", headers={"X-Request-Id": "req-12345678"})
    assert ok.headers["x-request-id"] == "req-12345678"


async def test_unknown_paths_and_methods_are_problems_and_no_framework_docs_exist(
    client: httpx.AsyncClient,
) -> None:
    problem_of(await client.get("/sites/"), 404, "not_found")
    problem_of(await client.get("/openapi.json"), 404, "not_found")
    problem_of(await client.get("/docs"), 404, "not_found")
    response = await client.delete("/sites")
    problem_of(response, 405, "validation_failed")
    assert "GET" in response.headers["allow"]


async def test_malformed_path_ids_are_400s_naming_the_parameter(client: httpx.AsyncClient) -> None:
    for path, name in [
        ("/sites/not-a-uuid", "siteId"),
        ("/jobs/xyz", "jobId"),
        ("/comparisons/xyz", "comparisonId"),
        ("/comparisons/xyz/reviews", "comparisonId"),
        ("/artifacts/xyz", "artifactId"),
    ]:
        assert pointers(problem_of(await client.get(path), 400, "validation_failed")) == [name]


async def test_query_parameters_are_validated_before_any_database_work(
    client: httpx.AsyncClient,
) -> None:
    for query, pointer in [
        ("limit=0", "limit"),
        ("limit=101", "limit"),
        ("limit=x", "limit"),
        ("cursor=garbage", "cursor"),
    ]:
        body = problem_of(await client.get(f"/sites?{query}"), 400, "validation_failed")
        assert pointers(body) == [pointer]


@pytest.mark.parametrize("raw", [b"", b"{", b"[]", b"null", b"\xff", b'{"a":NaN}'])
async def test_bad_bodies_are_400_without_pointers(client: httpx.AsyncClient, raw: bytes) -> None:
    response = await client.post(
        "/sites", content=raw, headers={"content-type": "application/json"}
    )
    assert pointers(problem_of(response, 400, "validation_failed")) == []


async def test_site_validation_pointers_and_api_layer_geometry_rules(
    client: httpx.AsyncClient,
) -> None:
    cases: list[tuple[dict[str, Any], str]] = [
        ({"geometry": POLY}, "/name"),
        ({"name": "x", "owner": 1, "geometry": POLY}, "/owner"),
        (
            {
                "name": "x",
                "geometry": {"type": "Polygon", "coordinates": [[[0, 0], [1, 0], [1, 1], [0, 1]]]},
            },
            "/geometry/coordinates/0",
        ),
        (
            {
                "name": "x",
                "geometry": {
                    "type": "Polygon",
                    "coordinates": [[[190, 10], [191, 10], [191, 11], [190, 10]]],
                },
            },
            "/geometry/coordinates/0/0",
        ),
        (
            {
                "name": "x",
                "geometry": {
                    "type": "Polygon",
                    "coordinates": [[[179.95, 10], [-179.95, 10], [-179.95, 10.05], [179.95, 10]]],
                },
            },
            "/geometry/coordinates/0",
        ),
        ({"name": "a\x00b", "geometry": POLY}, "/name"),
    ]
    for body, pointer in cases:
        response = await client.post("/sites", json=body)
        assert pointer in pointers(problem_of(response, 400, "validation_failed")), body


async def test_more_than_5000_positions_is_rejected_before_the_database(
    client: httpx.AsyncClient,
) -> None:
    ring = [[0.0, 0.0]] * 999 + [[0.0, 0.0]]
    geometry = {"type": "MultiPolygon", "coordinates": [[ring]] * 6}
    response = await client.post("/sites", json={"name": "x", "geometry": geometry})
    assert "/geometry" in pointers(problem_of(response, 400, "validation_failed"))


async def test_a_body_over_one_mebibyte_is_a_400_even_when_it_is_mostly_padding(
    client: httpx.AsyncClient,
) -> None:
    padded = {"name": "x", "geometry": POLY, "padding": "a" * 1_500_000}
    problem_of(await client.post("/sites", json=padded), 400, "validation_failed")

    async def chunks() -> AsyncIterator[bytes]:
        for _ in range(24):
            yield b"x" * 65536

    chunked = await client.post(
        "/sites", content=chunks(), headers={"content-type": "application/json"}
    )
    problem_of(chunked, 400, "validation_failed")


async def test_comparison_headers_are_checked_first(client: httpx.AsyncClient) -> None:
    body = {"siteId": "x", "beforeSceneId": "y", "afterSceneId": "z"}
    assert pointers(
        problem_of(await client.post("/comparisons", json=body), 400, "validation_failed")
    ) == ["Idempotency-Key"]
    duplicated = await client.post(
        "/comparisons",
        json=body,
        headers=[("Idempotency-Key", "dup-key-0001"), ("Idempotency-Key", "dup-key-0002")],
    )
    assert pointers(problem_of(duplicated, 400, "validation_failed")) == ["Idempotency-Key"]
    good_key = await client.post(
        "/comparisons", json=body, headers={"Idempotency-Key": "key-00000001"}
    )
    assert {"/siteId", "/beforeSceneId", "/afterSceneId"} <= set(
        pointers(problem_of(good_key, 400, "validation_failed"))
    )


async def test_search_and_review_bodies_are_validated_before_the_site_lookup(
    client: httpx.AsyncClient,
) -> None:
    site = "00000000-0000-4000-8000-000000000001"
    bad_search = await client.post(
        f"/sites/{site}/scene-searches",
        json={"startTime": "2022-10-31T00:00:00Z", "endTime": "2022-05-01T00:00:00Z"},
    )
    assert pointers(problem_of(bad_search, 400, "validation_failed")) == ["/endTime"]
    too_long = await client.post(
        f"/sites/{site}/scene-searches",
        json={"startTime": "2022-01-01T00:00:00Z", "endTime": "2023-01-03T00:00:00Z"},
    )
    assert pointers(problem_of(too_long, 400, "validation_failed")) == ["/endTime"]
    bad_review = await client.post(f"/comparisons/{site}/reviews", json={"decision": "approved"})
    assert pointers(problem_of(bad_review, 400, "validation_failed")) == ["/decision"]


async def test_an_unexpected_error_is_a_safe_500_with_the_request_id(
    client: httpx.AsyncClient, monkeypatch: pytest.MonkeyPatch
) -> None:
    async def boom(*_: object) -> None:
        raise RuntimeError("password=hunter2 in a stack trace")

    monkeypatch.setattr("sitewatch.api.routes.sites.list_sites", boom)
    response = await client.get("/sites", headers={"X-Request-Id": "req-boom-0001"})
    body = problem_of(response, 500, "internal_error")
    assert body["requestId"] == "req-boom-0001"
    assert "hunter2" not in response.text
    assert "RuntimeError" not in response.text
