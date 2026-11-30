"""Helpers shared by the integration tests."""

from datetime import UTC, datetime, timedelta
from typing import Any

import httpx

from sitewatch.runtime import Runtime
from sitewatch.worker.jobs import claim_next, process_job

SQUARE = [
    [-93.305, 44.947],
    [-93.295, 44.947],
    [-93.295, 44.953],
    [-93.305, 44.953],
    [-93.305, 44.947],
]
FAR_SQUARE = [[10.0, 10.0], [10.01, 10.0], [10.01, 10.01], [10.0, 10.01], [10.0, 10.0]]
FULL_INTERVAL = {"startTime": "2022-05-01T00:00:00Z", "endTime": "2022-10-31T23:59:59Z"}


def polygon(ring: list[list[float]] | None = None) -> dict[str, Any]:
    return {"type": "Polygon", "coordinates": [ring or SQUARE]}


class ManualClock:
    """A clock the test moves by hand, so lease expiry and back-off need no sleeping."""

    def __init__(self, start: datetime) -> None:
        self.current = start

    def __call__(self) -> datetime:
        return self.current

    def advance(self, seconds: float) -> None:
        self.current += timedelta(seconds=seconds)


async def database_now(rt: Runtime) -> datetime:
    """The database clock plus a minute, so a manual clock starting here is past any default."""
    async with rt.connection() as conn:
        value: datetime = await conn.fetchval("SELECT now()")
    return value.astimezone(UTC) + timedelta(seconds=60)


async def make_site(
    client: httpx.AsyncClient, name: str = "site", ring: list[list[float]] | None = None
) -> dict[str, Any]:
    response = await client.post("/sites", json={"name": name, "geometry": polygon(ring)})
    assert response.status_code == 201, response.text
    body: dict[str, Any] = response.json()
    return body


async def search(client: httpx.AsyncClient, site_id: str, **extra: Any) -> dict[str, Any]:
    response = await client.post(
        f"/sites/{site_id}/scene-searches", json={**FULL_INTERVAL, **extra}
    )
    assert response.status_code == 200, response.text
    body: dict[str, Any] = response.json()
    return body


async def request_comparison(
    client: httpx.AsyncClient, site_id: str, before: str, after: str, key: str
) -> httpx.Response:
    return await client.post(
        "/comparisons",
        headers={"Idempotency-Key": key},
        json={"siteId": site_id, "beforeSceneId": before, "afterSceneId": after},
    )


async def queued_comparison(
    client: httpx.AsyncClient, name: str = "site", key: str = "key-00000001"
) -> dict[str, Any]:
    """A site, a search and an accepted comparison; returns the accepted body plus the site id."""
    site = await make_site(client, name)
    items = (await search(client, site["id"]))["items"]
    response = await request_comparison(client, site["id"], items[0]["id"], items[-1]["id"], key)
    assert response.status_code == 202, response.text
    return {**response.json(), "siteId": site["id"], "scenes": items}


async def run_next_job(rt: Runtime, worker: str = "test-worker") -> str | None:
    claim = await claim_next(rt, worker)
    return None if claim is None else await process_job(rt, claim)
