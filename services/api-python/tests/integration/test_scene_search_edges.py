"""Scene-search edge cases that need a scripted provider: ties, bad footprints, limits, outages."""

import json
from datetime import datetime
from decimal import Decimal
from pathlib import Path
from typing import Any

import httpx
import pytest

from sitewatch.providers.base import (
    ProviderError,
    SceneCandidate,
    SearchQuery,
    TooManyScenes,
)
from sitewatch.providers.fake import FakeProvider
from sitewatch.runtime import Runtime
from support import FULL_INTERVAL, make_site

pytestmark = pytest.mark.db
FIXTURES = Path(__file__).resolve().parents[4] / "fixtures" / "planet"
BOX = [[-93.31, 44.94], [-93.29, 44.94], [-93.29, 44.96], [-93.31, 44.96], [-93.31, 44.94]]
BOWTIE = [[-93.3, 44.9], [-93.29, 44.91], [-93.29, 44.9], [-93.3, 44.91], [-93.3, 44.9]]


def candidate(
    item: str,
    when: str = "2022-07-01T12:00:00Z",
    cloud: str | None = None,
    ring: list[list[float]] | None = None,
) -> SceneCandidate:
    footprint = {"type": "MultiPolygon", "coordinates": [[ring or BOX]]}
    return SceneCandidate(
        item_id=item,
        acquired_at=datetime.fromisoformat(when.replace("Z", "+00:00")),
        cloud_cover_percent=None if cloud is None else Decimal(cloud),
        footprint_geojson=json.dumps(footprint),
    )


class Scripted(FakeProvider):
    def __init__(self, outcome: list[SceneCandidate] | Exception) -> None:
        super().__init__(FIXTURES)
        self.outcome = outcome

    async def search(self, query: SearchQuery) -> list[SceneCandidate]:
        if isinstance(self.outcome, Exception):
            raise self.outcome
        return self.outcome


async def run_search(
    client: httpx.AsyncClient, runtime: Runtime, outcome: Any, **extra: Any
) -> httpx.Response:
    runtime.provider = Scripted(outcome)
    site = await make_site(client)
    return await client.post(f"/sites/{site['id']}/scene-searches", json={**FULL_INTERVAL, **extra})


async def test_an_invalid_provider_footprint_is_skipped_not_fatal(
    client: httpx.AsyncClient, runtime: Runtime
) -> None:
    degenerate = [[0.0, 0.0], [1.0, 1.0], [0.0, 0.0]]  # PostGIS refuses to parse a 3-point ring
    response = await run_search(
        client,
        runtime,
        [
            candidate("bad", ring=BOWTIE),
            candidate("degenerate", ring=degenerate),
            candidate("good", "2022-07-02T00:00:00Z"),
        ],
    )
    assert response.status_code == 200
    assert [i["itemId"] for i in response.json()["items"]] == ["good"]
    async with runtime.connection() as conn:
        assert await conn.fetchval("SELECT count(*) FROM scene_refs") == 1


async def test_scenes_acquired_at_the_same_instant_page_by_id_without_loss_or_repeats(
    client: httpx.AsyncClient, runtime: Runtime
) -> None:
    runtime.provider = Scripted([candidate(f"tie-{n}") for n in range(5)])
    site = await make_site(client)
    seen: list[str] = []
    cursor: str | None = None
    while True:
        body: dict[str, Any] = {**FULL_INTERVAL, "limit": 2}
        if cursor:
            body["cursor"] = cursor
        page = (await client.post(f"/sites/{site['id']}/scene-searches", json=body)).json()
        seen += [i["id"] for i in page["items"]]
        cursor = page["nextCursor"]
        if cursor is None:
            break
    assert len(seen) == 5 and len(set(seen)) == 5
    assert seen == sorted(seen), "ties are ordered by id"


async def test_the_service_applies_the_interval_and_cloud_ceiling_to_any_provider(
    client: httpx.AsyncClient, runtime: Runtime
) -> None:
    outcome = [
        candidate("clear", cloud="10"),
        candidate("cloudy", cloud="30"),
        candidate("unknown"),
        candidate("early", "2021-01-01T00:00:00Z"),
        candidate("late", "2023-01-01T00:00:00Z"),
    ]
    response = await run_search(client, runtime, outcome, maxCloudCover=20)
    assert sorted(i["itemId"] for i in response.json()["items"]) == ["clear", "unknown"]


async def test_a_provider_that_has_too_many_scenes_asks_for_a_narrower_interval(
    client: httpx.AsyncClient, runtime: Runtime
) -> None:
    response = await run_search(client, runtime, TooManyScenes())
    assert response.status_code == 400
    assert [e["pointer"] for e in response.json()["errors"]] == ["/endTime"]


async def test_an_unavailable_provider_is_a_503_with_a_retry_hint(
    client: httpx.AsyncClient, runtime: Runtime
) -> None:
    response = await run_search(client, runtime, ProviderError("upstream_unavailable"))
    assert response.status_code == 503
    assert response.json()["code"] == "upstream_unavailable"
    assert response.headers["retry-after"] == "5"
