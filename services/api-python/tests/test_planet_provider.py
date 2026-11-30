"""The Planet Sandbox adapter against mocked HTTPX only. No real call, no real credential."""

import json
import struct
from collections.abc import Callable
from datetime import UTC, datetime
from pathlib import Path
from typing import Any

import httpx
import pytest

from sitewatch.providers.base import ProviderError, RenderRequest, SearchQuery, TooManyScenes
from sitewatch.providers.planet import (
    ATTRIBUTION,
    SANDBOX_COLLECTION,
    Credentials,
    CredentialsError,
    PlanetSandboxProvider,
    load_credentials,
    parse_retry_after,
)

CREDENTIALS = Credentials("client-id-value", "client-secret-value")
TOKEN = "access-token-value"  # noqa: S105 (a mock token)
SITE = {"type": "Polygon", "coordinates": [[[0, 0], [1, 0], [1, 1], [0, 0]]]}
Handler = Callable[[httpx.Request], httpx.Response]


def png(width: int = 8, height: int = 8) -> bytes:
    header = struct.pack(">II", width, height) + b"\x08\x02\x00\x00\x00"
    return b"\x89PNG\r\n\x1a\n" + struct.pack(">I", 13) + b"IHDR" + header + b"\x00" * 16


def feature(item: str, when: str = "2022-09-27T17:12:03Z", geometry: Any = None) -> dict[str, Any]:
    return {
        "id": item,
        "properties": {"datetime": when},
        "geometry": geometry or SITE,
    }


class Mock:
    """Routes by path and records what was sent."""

    def __init__(self, **routes: Handler) -> None:
        self.routes = routes
        self.requests: list[httpx.Request] = []
        self.tokens = 0

    def __call__(self, request: httpx.Request) -> httpx.Response:
        self.requests.append(request)
        path = request.url.path
        if path.endswith("/token"):
            self.tokens += 1
            handler = self.routes.get("token")
            if handler:
                return handler(request)
            return httpx.Response(200, json={"access_token": TOKEN, "expires_in": 3600})
        key = "catalog" if "catalog" in path else "process"
        return self.routes[key](request)


def provider(mock: Mock, **options: Any) -> tuple[PlanetSandboxProvider, list[float]]:
    sleeps: list[float] = []

    async def sleep(seconds: float) -> None:
        sleeps.append(seconds)

    client = httpx.AsyncClient(transport=httpx.MockTransport(mock))
    return PlanetSandboxProvider(client, CREDENTIALS, sleep=sleep, **options), sleeps


def search_query() -> SearchQuery:
    return SearchQuery(
        site_name="a site",
        geometry_geojson=json.dumps(SITE),
        start=datetime(2022, 5, 1, tzinfo=UTC),
        end=datetime(2022, 10, 31, 23, 59, 59, tzinfo=UTC),
    )


def render_request() -> RenderRequest:
    return RenderRequest(
        site_name="a site",
        item_id="item-1",
        acquired_at=datetime(2022, 9, 27, 17, 12, 3, tzinfo=UTC),
        bounds=(-93.305, 44.947, -93.295, 44.953),
        width=8,
        height=8,
    )


# -- search ---------------------------------------------------------------------------------------


async def test_search_sends_the_documented_request_and_parses_scenes() -> None:
    def catalog(request: httpx.Request) -> httpx.Response:
        body = json.loads(request.content)
        assert request.headers["accept"] == "application/geo+json"
        assert request.headers["authorization"] == f"Bearer {TOKEN}"
        assert request.url.host == "services.sentinel-hub.com"
        assert body["collections"] == [SANDBOX_COLLECTION]
        assert body["intersects"] == SITE
        assert body["datetime"] == "2022-05-01T00:00:00Z/2022-10-31T23:59:59Z"
        assert body["limit"] == 100
        return httpx.Response(
            200,
            json={
                "features": [feature("scene-a"), feature("scene-b", "2022-05-10T17:05:00Z")],
                "context": {"next": None},
            },
        )

    mock = Mock(catalog=catalog)
    adapter, _ = provider(mock)
    scenes = await adapter.search(search_query())
    assert [s.item_id for s in scenes] == ["scene-a", "scene-b"]
    assert all(s.cloud_cover_percent is None for s in scenes), "no scene-level cloud metadata"
    assert scenes[0].acquired_at == datetime(2022, 9, 27, 17, 12, 3, tzinfo=UTC)
    assert json.loads(scenes[0].footprint_geojson)["type"] == "MultiPolygon"
    token_request = mock.requests[0]
    assert token_request.url.path == "/auth/realms/main/protocol/openid-connect/token"
    assert b"client_secret=client-secret-value" in token_request.content


@pytest.mark.parametrize("next_token", [2, "abc"])
async def test_search_follows_context_next_whether_it_is_an_integer_or_a_string(
    next_token: int | str,
) -> None:
    pages: list[dict[str, Any]] = []

    def catalog(request: httpx.Request) -> httpx.Response:
        body = json.loads(request.content)
        pages.append(body)
        if "next" not in body:
            return httpx.Response(
                200, json={"features": [feature("n1")], "context": {"next": next_token}}
            )
        return httpx.Response(200, json={"features": [feature("n2")], "context": {}})

    adapter, _ = provider(Mock(catalog=catalog))
    scenes = await adapter.search(search_query())
    assert [s.item_id for s in scenes] == ["n1", "n2"]
    assert pages[1]["next"] == next_token


async def test_search_skips_malformed_features_and_deduplicates_by_id() -> None:
    features = [
        feature("ok"),
        feature("ok"),
        {"id": "no-geometry", "properties": {"datetime": "2022-06-01T00:00:00Z"}},
        {"id": "bad-time", "properties": {"datetime": "yesterday"}, "geometry": SITE},
        {"id": "naive-time", "properties": {"datetime": "2022-06-01T00:00:00"}, "geometry": SITE},
        feature("point", geometry={"type": "Point", "coordinates": [0, 0]}),
        {"properties": {}},
        "garbage",
    ]
    adapter, _ = provider(
        Mock(catalog=lambda _: httpx.Response(200, json={"features": features, "context": {}}))
    )
    assert [s.item_id for s in await adapter.search(search_query())] == ["ok"]


async def test_a_search_that_never_ends_asks_the_caller_to_narrow_the_interval() -> None:
    def catalog(request: httpx.Request) -> httpx.Response:
        return httpx.Response(200, json={"features": [feature("x")], "context": {"next": 5}})

    adapter, _ = provider(Mock(catalog=catalog), max_pages=3)
    with pytest.raises(TooManyScenes):
        await adapter.search(search_query())


@pytest.mark.parametrize("body", ["not json", '{"features": "no"}', "[]", '{"nope": 1}'])
async def test_an_unexpected_search_body_is_upstream_unavailable(body: str) -> None:
    adapter, _ = provider(Mock(catalog=lambda _: httpx.Response(200, content=body)))
    with pytest.raises(ProviderError) as caught:
        await adapter.search(search_query())
    assert caught.value.code == "upstream_unavailable"


# -- render ---------------------------------------------------------------------------------------


async def test_render_requests_a_true_colour_png_for_the_site_box() -> None:
    def process(request: httpx.Request) -> httpx.Response:
        body = json.loads(request.content)
        assert request.headers["accept"] == "image/png"
        assert body["input"]["bounds"]["bbox"] == [-93.305, 44.947, -93.295, 44.953]
        assert body["input"]["data"][0]["type"] == SANDBOX_COLLECTION
        window = body["input"]["data"][0]["dataFilter"]["timeRange"]
        assert window == {"from": "2022-09-27T17:12:02Z", "to": "2022-09-27T17:12:04Z"}
        assert body["output"]["width"] == body["output"]["height"] == 8
        assert "s.red" in body["evalscript"]
        return httpx.Response(200, content=png(), headers={"content-type": "image/png"})

    adapter, _ = provider(Mock(process=process))
    image = await adapter.render(render_request())
    assert (image.width, image.height) == (8, 8)
    assert image.bounds == (-93.305, 44.947, -93.295, 44.953)
    assert image.source_item_ids == ("item-1",)


@pytest.mark.parametrize(
    "content",
    [
        b"<html>not a png</html>",
        png(16, 16),
        b"\x89PNG\r\n\x1a\n",
        png() + b"x" * (5 * 1024 * 1024),
    ],
)
async def test_a_render_that_is_not_the_requested_png_is_processing_failed(content: bytes) -> None:
    adapter, _ = provider(Mock(process=lambda _: httpx.Response(200, content=content)))
    with pytest.raises(ProviderError) as caught:
        await adapter.render(render_request())
    assert caught.value.code == "processing_failed"


async def test_a_client_error_on_render_is_processing_failed_and_not_retried() -> None:
    mock = Mock(process=lambda _: httpx.Response(400, json={"error": "secret provider detail"}))
    adapter, sleeps = provider(mock)
    with pytest.raises(ProviderError) as caught:
        await adapter.render(render_request())
    assert caught.value.code == "processing_failed"
    assert "secret provider detail" not in caught.value.message
    assert sleeps == []


# -- failures, retries and secrets ----------------------------------------------------------------


async def test_denied_after_one_token_refresh_is_upstream_denied() -> None:
    mock = Mock(catalog=lambda _: httpx.Response(403, json={"detail": "no entitlement"}))
    adapter, _ = provider(mock)
    with pytest.raises(ProviderError) as caught:
        await adapter.search(search_query())
    assert caught.value.code == "upstream_denied"
    assert not caught.value.retryable
    assert mock.tokens == 2, "one refresh, then give up"


async def test_an_expired_token_is_refreshed_once_and_the_call_succeeds() -> None:
    calls = {"n": 0}

    def catalog(request: httpx.Request) -> httpx.Response:
        calls["n"] += 1
        if calls["n"] == 1:
            return httpx.Response(401)
        return httpx.Response(200, json={"features": [feature("a")], "context": {}})

    mock = Mock(catalog=catalog)
    adapter, _ = provider(mock)
    assert [s.item_id for s in await adapter.search(search_query())] == ["a"]
    assert mock.tokens == 2


async def test_the_token_is_cached_between_calls() -> None:
    mock = Mock(catalog=lambda _: httpx.Response(200, json={"features": [], "context": {}}))
    adapter, _ = provider(mock)
    await adapter.search(search_query())
    await adapter.search(search_query())
    assert mock.tokens == 1


async def test_rate_limits_honour_a_short_retry_after_then_succeed() -> None:
    calls = {"n": 0}

    def catalog(request: httpx.Request) -> httpx.Response:
        calls["n"] += 1
        if calls["n"] == 1:
            return httpx.Response(429, headers={"Retry-After": "2"})
        return httpx.Response(200, json={"features": [], "context": {}})

    adapter, sleeps = provider(Mock(catalog=catalog))
    assert await adapter.search(search_query()) == []
    assert sleeps == [2]


async def test_a_long_retry_after_is_reported_not_slept_through() -> None:
    adapter, sleeps = provider(
        Mock(catalog=lambda _: httpx.Response(429, headers={"Retry-After": "120"}))
    )
    with pytest.raises(ProviderError) as caught:
        await adapter.search(search_query())
    assert (caught.value.code, caught.value.retry_after) == ("upstream_rate_limited", 120)
    assert caught.value.retryable
    assert sleeps == []


async def test_retries_are_bounded() -> None:
    mock = Mock(catalog=lambda _: httpx.Response(429, headers={"Retry-After": "1"}))
    adapter, sleeps = provider(mock, max_retries=2)
    with pytest.raises(ProviderError) as caught:
        await adapter.search(search_query())
    assert caught.value.code == "upstream_rate_limited"
    assert sleeps == [1, 1]
    assert len([r for r in mock.requests if "catalog" in r.url.path]) == 3


@pytest.mark.parametrize(
    ("status", "code"),
    [
        (500, "upstream_unavailable"),
        (502, "upstream_unavailable"),
        (503, "upstream_unavailable"),
        (504, "upstream_timeout"),
        (408, "upstream_timeout"),
    ],
)
async def test_server_errors_map_to_retryable_codes(status: int, code: str) -> None:
    adapter, sleeps = provider(Mock(process=lambda _: httpx.Response(status)), max_retries=1)
    with pytest.raises(ProviderError) as caught:
        await adapter.render(render_request())
    assert caught.value.code == code
    assert caught.value.retryable
    assert len(sleeps) == 1


async def test_timeouts_and_transport_errors_are_mapped() -> None:
    def timing_out(request: httpx.Request) -> httpx.Response:
        raise httpx.ReadTimeout("slow", request=request)

    def broken(request: httpx.Request) -> httpx.Response:
        raise httpx.ConnectError("refused", request=request)

    slow, _ = provider(Mock(catalog=timing_out), max_retries=0)
    down, _ = provider(Mock(catalog=broken), max_retries=0)
    with pytest.raises(ProviderError) as timed_out:
        await slow.search(search_query())
    with pytest.raises(ProviderError) as unreachable:
        await down.search(search_query())
    assert timed_out.value.code == "upstream_timeout"
    assert unreachable.value.code == "upstream_unavailable"


async def test_redirects_are_not_followed_so_credentials_never_leave_the_host() -> None:
    mock = Mock(
        catalog=lambda _: httpx.Response(302, headers={"Location": "https://evil.example/steal"})
    )
    adapter, _ = provider(mock)
    with pytest.raises(ProviderError):
        await adapter.search(search_query())
    assert {r.url.host for r in mock.requests} == {"services.sentinel-hub.com"}


async def test_a_bad_token_response_is_upstream_unavailable() -> None:
    mock = Mock(token=lambda _: httpx.Response(200, json={"no_token": True}))
    adapter, _ = provider(mock)
    with pytest.raises(ProviderError) as caught:
        await adapter.search(search_query())
    assert caught.value.code == "upstream_unavailable"


async def test_secrets_never_reach_errors_or_logs(capsys: pytest.CaptureFixture[str]) -> None:
    mock = Mock(catalog=lambda _: httpx.Response(503, text=f"{TOKEN} client-secret-value"))
    adapter, _ = provider(mock, max_retries=1)
    with pytest.raises(ProviderError) as caught:
        await adapter.search(search_query())
    seen = capsys.readouterr()
    for secret in (TOKEN, "client-secret-value", "client-id-value"):
        assert secret not in str(caught.value) + caught.value.message + seen.out + seen.err


def test_only_the_eu_deployment_is_accepted() -> None:
    client = httpx.AsyncClient()
    with pytest.raises(ValueError, match="EU deployment"):
        PlanetSandboxProvider(
            client, CREDENTIALS, base_url="https://services-uswest2.sentinel-hub.com"
        )
    with pytest.raises(ValueError, match="EU deployment"):
        PlanetSandboxProvider(client, CREDENTIALS, base_url="http://services.sentinel-hub.com")


def test_the_descriptor_preserves_attribution_and_license() -> None:
    adapter, _ = provider(Mock())
    descriptor = adapter.descriptor
    assert descriptor.data_mode == "planet_sandbox"
    assert descriptor.collection == SANDBOX_COLLECTION
    assert descriptor.license == "CC-BY-NC-4.0"
    assert descriptor.attribution == ATTRIBUTION
    assert "CC BY-NC 4.0" in descriptor.attribution
    assert descriptor.mosaicking == "SIMPLE"


@pytest.mark.parametrize(
    ("header", "expected"),
    [
        ("2", 2),
        (" 5 ", 5),
        ("0", 0),
        ("999999", 86400),
        ("Wed, 21 Oct 2026 07:28:00 GMT", None),
        ("-1", None),
        ("", None),
        (None, None),
    ],
)
def test_retry_after_is_delta_seconds_only(header: str | None, expected: int | None) -> None:
    assert parse_retry_after(header) == expected


def test_credentials_load_from_a_file_and_never_echo_it(tmp_path: Path) -> None:
    path = tmp_path / "creds.json"
    path.write_text(json.dumps({"client_id": "abc", "client_secret": "def"}), encoding="utf-8")
    credentials = load_credentials(path)
    assert (credentials.client_id, credentials.client_secret) == ("abc", "def")
    assert "abc" not in repr(credentials)
    assert "def" not in repr(credentials)


@pytest.mark.parametrize(
    "content",
    [
        "not json",
        "{}",
        '{"client_id": 1, "client_secret": "x"}',
        '{"client_id": "", "client_secret": "x"}',
    ],
)
def test_bad_credential_files_fail_without_echoing_content(tmp_path: Path, content: str) -> None:
    path = tmp_path / "creds.json"
    path.write_text(content, encoding="utf-8")
    with pytest.raises(CredentialsError) as caught:
        load_credentials(path)
    assert content not in str(caught.value)
    with pytest.raises(CredentialsError):
        load_credentials(tmp_path / "missing.json")
