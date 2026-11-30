"""Scene search, comparison creation (idempotency), jobs, artifacts and reviews end to end."""

import asyncio
import hashlib
from typing import Any

import httpx
import pytest

from sitewatch.generated import api_models as m
from sitewatch.runtime import Runtime
from support import (
    FAR_SQUARE,
    FULL_INTERVAL,
    make_site,
    queued_comparison,
    request_comparison,
    run_next_job,
    search,
)

pytestmark = pytest.mark.db


def pointers(response: httpx.Response) -> list[str]:
    return [e["pointer"] for e in response.json().get("errors", [])]


async def counts(rt: Runtime) -> tuple[int, int]:
    async with rt.connection() as conn:
        comparisons = await conn.fetchval("SELECT count(*) FROM comparisons")
        jobs = await conn.fetchval("SELECT count(*) FROM jobs")
    return int(comparisons), int(jobs)


# -- scene search ---------------------------------------------------------------------------------


async def test_search_returns_intersecting_scenes_oldest_first_with_null_cloud_kept(
    client: httpx.AsyncClient,
) -> None:
    site = await make_site(client)
    result = await search(client, site["id"])
    m.SceneSearchResult.model_validate(result)
    items = result["items"]
    assert [i["itemId"] for i in items] == [f"synthetic-scene-000{n}" for n in range(1, 7)]
    assert items[1]["cloudCoverPercent"] is None
    assert items[3]["cloudCoverPercent"] == 0
    assert result["dataMode"] == "synthetic_demo"
    assert result["nextCursor"] is None


async def test_search_filters_cloud_cover_and_interval(client: httpx.AsyncClient) -> None:
    site = await make_site(client)
    clear = await search(client, site["id"], maxCloudCover=0)
    assert [i["itemId"] for i in clear["items"]] == ["synthetic-scene-0002", "synthetic-scene-0004"]
    narrow = await client.post(
        f"/sites/{site['id']}/scene-searches",
        json={"startTime": "2022-06-01T00:00:00Z", "endTime": "2022-08-31T23:59:59Z"},
    )
    assert len(narrow.json()["items"]) == 3


async def test_a_site_that_intersects_no_footprint_finds_nothing_and_remembers_nothing(
    client: httpx.AsyncClient, runtime: Runtime
) -> None:
    far = await make_site(client, "far", FAR_SQUARE)
    assert (await search(client, far["id"]))["items"] == []
    async with runtime.connection() as conn:
        assert await conn.fetchval("SELECT count(*) FROM scene_refs") == 0


async def test_search_pages_are_stable_and_the_cursor_is_bound_to_the_request(
    client: httpx.AsyncClient,
) -> None:
    site = await make_site(client)
    seen: list[str] = []
    cursor: str | None = None
    while True:
        extra: dict[str, Any] = {"limit": 2, **({"cursor": cursor} if cursor else {})}
        page = await search(client, site["id"], **extra)
        seen += [i["itemId"] for i in page["items"]]
        cursor = page["nextCursor"]
        if cursor is None:
            break
    assert seen == [f"synthetic-scene-000{n}" for n in range(1, 7)]

    first = await search(client, site["id"], limit=2)
    other_filter = await client.post(
        f"/sites/{site['id']}/scene-searches",
        json={**FULL_INTERVAL, "limit": 2, "maxCloudCover": 50, "cursor": first["nextCursor"]},
    )
    assert other_filter.status_code == 400 and pointers(other_filter) == ["/cursor"]
    other_site = await make_site(client, "other")
    elsewhere = await client.post(
        f"/sites/{other_site['id']}/scene-searches",
        json={**FULL_INTERVAL, "limit": 2, "cursor": first["nextCursor"]},
    )
    assert elsewhere.status_code == 400 and pointers(elsewhere) == ["/cursor"]
    garbage = await client.post(
        f"/sites/{site['id']}/scene-searches", json={**FULL_INTERVAL, "cursor": "garbage"}
    )
    assert garbage.status_code == 400 and pointers(garbage) == ["/cursor"]


async def test_searching_twice_returns_the_same_scene_ids(client: httpx.AsyncClient) -> None:
    site = await make_site(client)
    first = await search(client, site["id"])
    second = await search(client, site["id"])
    assert [i["id"] for i in first["items"]] == [i["id"] for i in second["items"]]


async def test_a_later_search_never_rewrites_a_scenes_time_or_footprint(
    client: httpx.AsyncClient, runtime: Runtime
) -> None:
    site = await make_site(client)
    before = (await search(client, site["id"]))["items"][0]
    async with runtime.connection() as conn:
        await conn.execute(
            "UPDATE scene_refs SET cloud_cover_percent = 99 WHERE id = $1::uuid", before["id"]
        )
    again = (await search(client, site["id"]))["items"][0]
    assert (again["acquiredAt"], again["footprint"]) == (before["acquiredAt"], before["footprint"])
    assert again["cloudCoverPercent"] == 5, "cloud cover is refreshed from the provider"


@pytest.mark.parametrize(
    ("name", "status", "code"),
    [
        ("fake-outcome:access-denied", 502, "upstream_denied"),
        ("fake-outcome:rate-limited", 429, "upstream_rate_limited"),
        ("fake-outcome:timeout", 504, "upstream_timeout"),
    ],
)
async def test_provider_failures_map_to_contract_statuses(
    client: httpx.AsyncClient, name: str, status: int, code: str
) -> None:
    site = await make_site(client, name)
    response = await client.post(f"/sites/{site['id']}/scene-searches", json=FULL_INTERVAL)
    assert response.status_code == status
    assert response.json()["code"] == code
    assert response.headers["content-type"].startswith("application/problem+json")
    if status == 429:
        assert response.headers["retry-after"] == "2"
        assert response.json()["retryAfterSeconds"] == 2


async def test_the_empty_results_trigger_returns_an_empty_list(client: httpx.AsyncClient) -> None:
    site = await make_site(client, "fake-outcome:empty-results")
    result = await search(client, site["id"])
    assert result["items"] == [] and result["nextCursor"] is None


# -- comparison creation --------------------------------------------------------------------------


async def test_the_comparison_and_its_job_are_persisted_before_the_202(
    client: httpx.AsyncClient, runtime: Runtime
) -> None:
    accepted = await queued_comparison(client)
    m.JobAccepted.model_validate(
        {k: accepted[k] for k in ("jobId", "comparisonId", "state", "jobUrl")}
    )
    assert accepted["state"] == "queued"
    assert accepted["jobUrl"] == f"/jobs/{accepted['jobId']}"
    assert await counts(runtime) == (1, 1)
    job = (await client.get(accepted["jobUrl"])).json()
    m.Job.model_validate(job)
    assert (job["state"], job["attempts"], job["maxAttempts"]) == ("queued", 0, 3)
    assert job["startedAt"] is None and job["finishedAt"] is None and job["failure"] is None
    assert job["nextAttemptAt"] is not None and job["comparisonUrl"] is None


async def test_the_comparison_exists_without_artifacts_until_the_job_succeeds(
    client: httpx.AsyncClient,
) -> None:
    accepted = await queued_comparison(client)
    comparison = (await client.get(f"/comparisons/{accepted['comparisonId']}")).json()
    m.Comparison.model_validate(comparison)
    assert comparison["artifacts"] == []
    assert comparison["provenance"]["renderedAt"] is None
    assert comparison["reviews"] == [] and comparison["reviewCount"] == 0
    assert comparison["beforeScene"]["itemId"] == "synthetic-scene-0001"
    assert comparison["renderParameters"] == {
        "width": 128,
        "height": 128,
        "bandCombination": "true_color",
    }


async def test_replays_return_the_same_ids_with_the_current_state(
    client: httpx.AsyncClient, runtime: Runtime
) -> None:
    accepted = await queued_comparison(client, key="replay-key-0001")
    body = {
        "siteId": accepted["siteId"],
        "beforeSceneId": accepted["scenes"][0]["id"],
        "afterSceneId": accepted["scenes"][-1]["id"],
    }
    replay = await client.post(
        "/comparisons", json=body, headers={"Idempotency-Key": "replay-key-0001"}
    )
    assert replay.status_code == 202
    assert replay.json()["jobId"] == accepted["jobId"]
    assert replay.json()["comparisonId"] == accepted["comparisonId"]
    assert replay.json()["state"] == "queued"
    assert await run_next_job(runtime) == "succeeded"
    after = await client.post(
        "/comparisons",
        content=(
            f'{{"afterSceneId":"{body["afterSceneId"].upper()}",'
            f'"beforeSceneId":"{body["beforeSceneId"].upper()}","siteId":"{body["siteId"]}"}}'
        ),
        headers={"Idempotency-Key": "replay-key-0001", "content-type": "application/json"},
    )
    assert after.status_code == 202
    assert (after.json()["jobId"], after.json()["state"]) == (accepted["jobId"], "succeeded")
    assert await counts(runtime) == (1, 1)


async def test_the_same_key_with_a_different_request_conflicts(
    client: httpx.AsyncClient, runtime: Runtime
) -> None:
    accepted = await queued_comparison(client, key="conflict-key-01")
    conflicting = await request_comparison(
        client,
        accepted["siteId"],
        accepted["scenes"][0]["id"],
        accepted["scenes"][1]["id"],
        "conflict-key-01",
    )
    assert conflicting.status_code == 409
    assert conflicting.json()["code"] == "idempotency_conflict"
    assert await counts(runtime) == (1, 1)


async def test_concurrent_duplicates_create_exactly_one_comparison_and_one_job(
    client: httpx.AsyncClient, runtime: Runtime
) -> None:
    site = await make_site(client)
    items = (await search(client, site["id"]))["items"]
    responses = await asyncio.gather(
        *(
            request_comparison(client, site["id"], items[0]["id"], items[5]["id"], "race-key-00001")
            for _ in range(16)
        )
    )
    assert {r.status_code for r in responses} == {202}
    assert len({(r.json()["jobId"], r.json()["comparisonId"]) for r in responses}) == 1
    assert await counts(runtime) == (1, 1)


async def test_concurrent_conflicting_requests_for_one_key_have_exactly_one_winner(
    client: httpx.AsyncClient, runtime: Runtime
) -> None:
    site = await make_site(client)
    items = (await search(client, site["id"]))["items"]
    responses = await asyncio.gather(
        *(
            request_comparison(client, site["id"], items[0]["id"], items[n]["id"], "race-key-00002")
            for n in range(1, 6)
        )
    )
    assert sorted(r.status_code for r in responses) == [202, 409, 409, 409, 409]
    assert await counts(runtime) == (1, 1)


async def test_rejected_requests_do_not_consume_their_key(
    client: httpx.AsyncClient, runtime: Runtime
) -> None:
    site = await make_site(client)
    items = (await search(client, site["id"]))["items"]
    key = "reuse-after-400"
    same = await request_comparison(client, site["id"], items[0]["id"], items[0]["id"], key)
    assert same.status_code == 400 and pointers(same) == ["/afterSceneId"]
    reversed_ = await request_comparison(client, site["id"], items[5]["id"], items[0]["id"], key)
    assert reversed_.status_code == 400 and pointers(reversed_) == ["/beforeSceneId"]
    equal_times = await request_comparison(client, site["id"], items[2]["id"], items[2]["id"], key)
    assert equal_times.status_code == 400
    assert await counts(runtime) == (0, 0)
    ok = await request_comparison(client, site["id"], items[0]["id"], items[5]["id"], key)
    assert ok.status_code == 202


async def test_unknown_ids_are_404_and_non_intersecting_scenes_are_400(
    client: httpx.AsyncClient,
) -> None:
    site = await make_site(client)
    far = await make_site(client, "far", FAR_SQUARE)
    items = (await search(client, site["id"]))["items"]
    unknown = "00000000-0000-4000-8000-000000000009"
    assert (
        await request_comparison(client, unknown, items[0]["id"], items[1]["id"], "unknown-site-1")
    ).status_code == 404
    assert (
        await request_comparison(client, site["id"], items[0]["id"], unknown, "unknown-scene-1")
    ).status_code == 404
    apart = await request_comparison(
        client, far["id"], items[0]["id"], items[5]["id"], "not-intersect-1"
    )
    assert apart.status_code == 400
    assert {"/beforeSceneId", "/afterSceneId"} == set(pointers(apart))


async def test_a_scene_from_another_data_source_is_rejected(
    client: httpx.AsyncClient, runtime: Runtime
) -> None:
    site = await make_site(client)
    items = (await search(client, site["id"]))["items"]
    async with runtime.connection() as conn:
        await conn.execute(
            "UPDATE scene_refs SET provider = 'planet' WHERE id = $1::uuid", items[0]["id"]
        )
    response = await request_comparison(
        client, site["id"], items[0]["id"], items[5]["id"], "other-source-01"
    )
    assert response.status_code == 400 and pointers(response) == ["/beforeSceneId"]


# -- running a job through to the artifacts -------------------------------------------------------


async def test_a_succeeded_job_publishes_provenance_and_two_servable_artifacts(
    client: httpx.AsyncClient, runtime: Runtime
) -> None:
    accepted = await queued_comparison(client, name="workflow")
    assert await run_next_job(runtime) == "succeeded"

    job = (await client.get(f"/jobs/{accepted['jobId']}")).json()
    m.Job.model_validate(job)
    assert job["state"] == "succeeded" and job["attempts"] == 1
    assert job["comparisonUrl"] == f"/comparisons/{accepted['comparisonId']}"
    assert (
        job["finishedAt"].endswith("Z") and job["nextAttemptAt"] is None and job["failure"] is None
    )

    comparison = (await client.get(job["comparisonUrl"])).json()
    m.Comparison.model_validate(comparison)
    assert [a["role"] for a in comparison["artifacts"]] == ["before", "after"]
    provenance = comparison["provenance"]
    assert provenance["renderedAt"].endswith("Z")
    assert provenance["sourceItemIds"] == ["synthetic-scene-0001", "synthetic-scene-0006"]
    assert (
        provenance["license"] == "CC0-1.0" and "Not satellite imagery" in provenance["attribution"]
    )
    assert comparison["dataMode"] == provenance["dataMode"] == "synthetic_demo"

    for artifact, scene in zip(comparison["artifacts"], ("beforeScene", "afterScene"), strict=True):
        assert artifact["acquiredAt"] == comparison[scene]["acquiredAt"]
        assert artifact["bounds"] == {
            "west": -93.305,
            "south": 44.947,
            "east": -93.295,
            "north": 44.953,
        }
        image = await client.get(artifact["url"])
        assert image.status_code == 200
        assert image.headers["content-type"] == "image/png"
        assert image.headers["content-length"] == str(len(image.content))
        assert "immutable" in image.headers["cache-control"]
        assert image.content.startswith(b"\x89PNG")
        assert hashlib.sha256(image.content).hexdigest() == artifact["sha256"]
        assert (artifact["width"], artifact["height"]) == (128, 128)

    site = (await client.get(f"/sites/{accepted['siteId']}")).json()
    assert [c["id"] for c in site["recentComparisons"]] == [accepted["comparisonId"]]
    assert (
        site["recentComparisons"][0]["beforeAcquiredAt"] == comparison["beforeScene"]["acquiredAt"]
    )


async def test_artifacts_stay_invisible_until_the_job_has_succeeded(
    client: httpx.AsyncClient, runtime: Runtime
) -> None:
    accepted = await queued_comparison(client)
    from sitewatch.worker.jobs import claim_next

    claim = await claim_next(runtime, "w")
    assert claim is not None
    async with runtime.connection() as conn:
        # Even a stray row for a running job must not be served.
        await conn.execute(
            "INSERT INTO artifacts (comparison_id, role, storage_key, sha256, media_type,"
            " byte_size, width, height,"
            " bound_west, bound_south, bound_east, bound_north, acquired_at)"
            " VALUES ($1::uuid, 'before', 'k/a.png', $2, 'image/png', 1, 1, 1, 0, 0, 1, 1, now())",
            accepted["comparisonId"],
            "0" * 64,
        )
        artifact_id = await conn.fetchval("SELECT id FROM artifacts")
    assert (await client.get(f"/artifacts/{artifact_id}")).status_code == 404
    comparison = (await client.get(f"/comparisons/{accepted['comparisonId']}")).json()
    assert comparison["artifacts"] == []


async def test_artifacts_are_served_only_by_opaque_id_and_never_outside_the_store(
    client: httpx.AsyncClient, runtime: Runtime
) -> None:
    accepted = await queued_comparison(client)
    assert await run_next_job(runtime) == "succeeded"
    comparison = (await client.get(f"/comparisons/{accepted['comparisonId']}")).json()
    artifact_id = comparison["artifacts"][0]["id"]
    for bad_key in ("../../outside.png", "/etc/passwd", "C:/Windows/win.ini", "a/../../b.png"):
        async with runtime.connection() as conn:
            await conn.execute(
                "UPDATE artifacts SET storage_key = $1 WHERE id = $2::uuid", bad_key, artifact_id
            )
        response = await client.get(f"/artifacts/{artifact_id}")
        assert response.status_code == 404, bad_key
    for path in ("/artifacts/../etc/passwd", "/artifacts/comparisons/x/before.png"):
        assert (await client.get(path)).status_code in {400, 404}


async def test_a_tampered_artifact_file_is_never_served(
    client: httpx.AsyncClient, runtime: Runtime
) -> None:
    accepted = await queued_comparison(client)
    assert await run_next_job(runtime) == "succeeded"
    comparison = (await client.get(f"/comparisons/{accepted['comparisonId']}")).json()
    artifact = comparison["artifacts"][0]
    async with runtime.connection() as conn:
        key = await conn.fetchval(
            "SELECT storage_key FROM artifacts WHERE id = $1::uuid", artifact["id"]
        )
    runtime.store.put(key, b"\x89PNG tampered")
    response = await client.get(artifact["url"])
    assert response.status_code == 500
    assert response.json()["code"] == "internal_error"


# -- reviews --------------------------------------------------------------------------------------


async def test_reviews_are_append_only_newest_first_and_nullable(client: httpx.AsyncClient) -> None:
    accepted = await queued_comparison(client)
    url = f"/comparisons/{accepted['comparisonId']}/reviews"
    created = [
        await client.post(url, json={"decision": "change_observed", "note": "first"}),
        await client.post(url, json={"decision": "uncertain"}),
        await client.post(url, json={"decision": "no_change", "note": None}),
        await client.post(url, json={"decision": "uncertain", "note": ""}),
    ]
    assert [r.status_code for r in created] == [201] * 4
    assert [r.json()["note"] for r in created] == ["first", None, None, ""]
    assert {r.json()["actorLabel"] for r in created} == {"local-demo-user"}
    m.Review.model_validate(created[0].json())

    comparison = (await client.get(f"/comparisons/{accepted['comparisonId']}")).json()
    assert comparison["reviewCount"] == 4
    assert [r["id"] for r in comparison["reviews"]] == [r.json()["id"] for r in reversed(created)]


async def test_review_paging_walks_every_review_and_binds_cursors_to_the_comparison(
    client: httpx.AsyncClient,
) -> None:
    first = await queued_comparison(client, "first", "review-page-01")
    second = await queued_comparison(client, "second", "review-page-02")
    url = f"/comparisons/{first['comparisonId']}/reviews"
    ids = []
    for n in range(25):
        ids.append(
            (await client.post(url, json={"decision": "uncertain", "note": f"n{n}"})).json()["id"]
        )
    comparison = (await client.get(f"/comparisons/{first['comparisonId']}")).json()
    assert comparison["reviewCount"] == 25 and len(comparison["reviews"]) == 20

    walked: list[str] = []
    cursor: str | None = None
    while True:
        page = (
            await client.get(f"{url}?limit=10" + (f"&cursor={cursor}" if cursor else ""))
        ).json()
        m.ReviewList.model_validate(page)
        walked += [r["id"] for r in page["items"]]
        cursor = page["nextCursor"]
        if cursor is None:
            break
    assert walked == ids[::-1]

    foreign = (await client.get(f"{url}?limit=10")).json()["nextCursor"]
    response = await client.get(f"/comparisons/{second['comparisonId']}/reviews?cursor={foreign}")
    assert response.status_code == 400 and pointers(response) == ["cursor"]


async def test_invalid_reviews_are_rejected_and_not_recorded(
    client: httpx.AsyncClient, runtime: Runtime
) -> None:
    accepted = await queued_comparison(client)
    url = f"/comparisons/{accepted['comparisonId']}/reviews"
    bad = [
        {"decision": "approved"},
        {"note": "missing decision"},
        {"decision": "uncertain", "actorLabel": "someone"},
        {"decision": "uncertain", "note": "n" * 2001},
        {"decision": "uncertain", "note": "a\x00b"},
    ]
    for body in bad:
        assert (await client.post(url, json=body)).status_code == 400, body
    async with runtime.connection() as conn:
        assert await conn.fetchval("SELECT count(*) FROM reviews") == 0
    assert (
        await client.post(url, json={"decision": "uncertain", "note": "n" * 2000})
    ).status_code == 201


async def test_the_database_itself_refuses_to_edit_or_delete_a_review(
    client: httpx.AsyncClient, runtime: Runtime
) -> None:
    import asyncpg

    accepted = await queued_comparison(client)
    await client.post(
        f"/comparisons/{accepted['comparisonId']}/reviews", json={"decision": "uncertain"}
    )
    async with runtime.connection() as conn:
        with pytest.raises(asyncpg.PostgresError, match="append-only"):
            await conn.execute("UPDATE reviews SET note = 'changed'")
        with pytest.raises(asyncpg.PostgresError, match="append-only"):
            await conn.execute("DELETE FROM reviews")


async def test_unknown_resources_are_404s(client: httpx.AsyncClient) -> None:
    nothing = "00000000-0000-4000-8000-000000000003"
    for path in (
        f"/jobs/{nothing}",
        f"/comparisons/{nothing}",
        f"/comparisons/{nothing}/reviews",
        f"/artifacts/{nothing}",
    ):
        response = await client.get(path)
        assert response.status_code == 404 and response.json()["code"] == "not_found"
    review = await client.post(f"/comparisons/{nothing}/reviews", json={"decision": "uncertain"})
    assert review.status_code == 404
