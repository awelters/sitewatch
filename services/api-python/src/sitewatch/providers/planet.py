"""Planet Sandbox adapter over the Sentinel Hub Catalog and Processing APIs (EU deployment).

Behavior follows docs/notes.md (Planet Sandbox findings): the Sandbox collection exists only on
`services.sentinel-hub.com`; Catalog search needs `Accept: application/geo+json` and returns
newest first with `context.next`; scene results carry NO cloud cover; renders need
`Accept: image/png`. Credentials come from a local JSON file read at runtime and are only ever
sent to the vendor host. Response bodies are never logged or surfaced.

Everything here is exercised only against mocked HTTPX in tests; no real call has been made.
"""

import asyncio
import json
import struct
import time
from collections.abc import Awaitable, Callable
from dataclasses import dataclass, field
from datetime import UTC, datetime, timedelta
from pathlib import Path
from typing import Any

import httpx

from sitewatch.logs import get_logger
from sitewatch.providers.base import (
    ProviderDescriptor,
    ProviderError,
    RenderedImage,
    RenderRequest,
    SceneCandidate,
    SearchQuery,
    TooManyScenes,
)
from sitewatch.storage import MAX_ARTIFACT_BYTES

SANDBOX_HOST = "services.sentinel-hub.com"
SANDBOX_COLLECTION = "byoc-28eef896-9632-4546-a99e-cea34d74b21e"
ATTRIBUTION = (
    "Contains Planet Sandbox Data, (c) Planet Labs PBC, licensed CC BY-NC 4.0 "
    "(https://creativecommons.org/licenses/by-nc/4.0/). Modified: true-colour rendering, "
    "resampled."
)
LICENSE = "CC-BY-NC-4.0"
TOKEN_PATH = "/auth/realms/main/protocol/openid-connect/token"  # noqa: S105 (URL path)
CATALOG_PATH = "/catalog/v1/search"
PROCESS_PATH = "/process/v1"
PAGE_LIMIT = 100
RENDER_WINDOW = timedelta(seconds=1)
PNG_MAGIC = b"\x89PNG\r\n\x1a\n"
TRUE_COLOR_EVALSCRIPT = (
    "//VERSION=3\nfunction setup() {\n"
    '  return { input: ["red", "green", "blue"], output: { bands: 3 } };\n}\n'
    "function evaluatePixel(s) {\n"
    "  return [2.5 * s.red / 10000, 2.5 * s.green / 10000, 2.5 * s.blue / 10000];\n}"
)
_log = get_logger("sitewatch.planet")


class CredentialsError(Exception):
    """Credentials are missing or unreadable. The message never contains file content."""


@dataclass(frozen=True, slots=True)
class Credentials:
    client_id: str = field(repr=False)
    client_secret: str = field(repr=False)


def load_credentials(path: str | Path) -> Credentials:
    try:
        data = json.loads(Path(path).read_text(encoding="utf-8"))
        client_id, client_secret = data["client_id"], data["client_secret"]
        if not (isinstance(client_id, str) and isinstance(client_secret, str)):
            raise TypeError
        if not client_id or not client_secret:
            raise ValueError
    except (OSError, ValueError, KeyError, TypeError):
        raise CredentialsError(
            'the credentials file must be readable JSON with "client_id" and "client_secret"'
        ) from None
    return Credentials(client_id, client_secret)


def parse_retry_after(value: str | None) -> int | None:
    """Delta-seconds only; HTTP dates are ignored (the caller falls back to its own back-off)."""
    if value is None or not value.strip().isdecimal():
        return None
    return min(int(value.strip()), 86400)


def _iso(moment: datetime) -> str:
    return moment.astimezone(UTC).strftime("%Y-%m-%dT%H:%M:%SZ")


def _png_size(data: bytes) -> tuple[int, int]:
    if not data.startswith(PNG_MAGIC) or len(data) < 24:
        raise ValueError("not a PNG")
    width, height = struct.unpack(">II", data[16:24])
    return int(width), int(height)


class PlanetSandboxProvider:
    def __init__(
        self,
        client: httpx.AsyncClient,
        credentials: Credentials,
        *,
        base_url: str = f"https://{SANDBOX_HOST}",
        render_pixels: int = 256,
        max_pages: int = 10,
        max_retries: int = 2,
        max_retry_sleep: float = 5.0,
        sleep: Callable[[float], Awaitable[None]] = asyncio.sleep,
        monotonic: Callable[[], float] = time.monotonic,
    ) -> None:
        if base_url.rstrip("/") != f"https://{SANDBOX_HOST}":
            raise ValueError("the Sandbox collection is served only by the EU deployment")
        self._client = client
        self._credentials = credentials
        self._base = base_url.rstrip("/")
        self._max_pages = max_pages
        self._max_retries = max_retries
        self._max_retry_sleep = max_retry_sleep
        self._sleep = sleep
        self._monotonic = monotonic
        self._token: str | None = None
        self._token_expires = 0.0
        self._token_lock = asyncio.Lock()
        self._descriptor = ProviderDescriptor(
            name="planet",
            collection=SANDBOX_COLLECTION,
            data_mode="planet_sandbox",
            attribution=ATTRIBUTION,
            license=LICENSE,
            mosaicking="SIMPLE",
            render_width=render_pixels,
            render_height=render_pixels,
        )

    @property
    def descriptor(self) -> ProviderDescriptor:
        return self._descriptor

    async def aclose(self) -> None:
        await self._client.aclose()

    # -- transport ----------------------------------------------------------------------------

    @staticmethod
    def _status_error(status: int, retry_after: int | None, *, rendering: bool) -> ProviderError:
        if status in (401, 403):
            return ProviderError("upstream_denied")
        if status == 429:
            return ProviderError("upstream_rate_limited", retry_after=retry_after)
        if status in (408, 504):
            return ProviderError("upstream_timeout")
        if status >= 500:
            return ProviderError("upstream_unavailable")
        return ProviderError("processing_failed" if rendering else "upstream_unavailable")

    async def _bearer(self, *, force: bool = False) -> str:
        async with self._token_lock:
            if not force and self._token is not None and self._monotonic() < self._token_expires:
                return self._token
            response = await self._send(
                f"{self._base}{TOKEN_PATH}",
                headers={"Accept": "application/json"},
                data={
                    "grant_type": "client_credentials",
                    "client_id": self._credentials.client_id,
                    "client_secret": self._credentials.client_secret,
                },
                rendering=False,
            )
            try:
                body = response.json()
                token = body["access_token"]
                lifetime = float(body.get("expires_in", 300))
                if not isinstance(token, str) or not token:
                    raise TypeError
            except (ValueError, KeyError, TypeError, AttributeError):
                raise ProviderError("upstream_unavailable") from None
            self._token = token
            self._token_expires = self._monotonic() + max(lifetime - 60.0, 1.0)
            return token

    async def _send(
        self,
        url: str,
        *,
        headers: dict[str, str],
        json_body: dict[str, Any] | None = None,
        data: dict[str, str] | None = None,
        rendering: bool,
    ) -> httpx.Response:
        """One POST with bounded retries for rate limits, timeouts and 5xx; no redirects."""
        error: ProviderError
        for attempt in range(self._max_retries + 1):
            try:
                response = await self._client.post(
                    url, headers=headers, json=json_body, data=data, follow_redirects=False
                )
            except httpx.TimeoutException:
                error = ProviderError("upstream_timeout")
            except httpx.HTTPError:
                error = ProviderError("upstream_unavailable")
            else:
                if response.status_code == 200:
                    return response
                error = self._status_error(
                    response.status_code,
                    parse_retry_after(response.headers.get("retry-after")),
                    rendering=rendering,
                )
                _log.warning(
                    "planet_request_failed",
                    status=response.status_code,
                    path=httpx.URL(url).path,
                )
            if not error.retryable or attempt == self._max_retries:
                raise error
            delay = error.retry_after if error.retry_after is not None else 0.5 * 2**attempt
            if delay > self._max_retry_sleep:
                raise error
            await self._sleep(delay)
        raise error  # pragma: no cover

    async def _call(
        self, path: str, accept: str, body: dict[str, Any], *, rendering: bool
    ) -> httpx.Response:
        for reauthenticate in (False, True):
            token = await self._bearer(force=reauthenticate)
            headers = {
                "Accept": accept,
                "Content-Type": "application/json",
                "Authorization": f"Bearer {token}",
            }
            try:
                return await self._send(
                    f"{self._base}{path}", headers=headers, json_body=body, rendering=rendering
                )
            except ProviderError as err:
                # An expired token looks like a denial; refresh once before giving up.
                if err.code != "upstream_denied" or reauthenticate:
                    raise
        raise ProviderError("upstream_denied")  # pragma: no cover

    # -- operations ---------------------------------------------------------------------------

    async def search(self, query: SearchQuery) -> list[SceneCandidate]:
        geometry = json.loads(query.geometry_geojson)
        found: dict[str, SceneCandidate] = {}
        next_token: int | str | None = None
        for _ in range(self._max_pages):
            body: dict[str, Any] = {
                "collections": [SANDBOX_COLLECTION],
                "intersects": geometry,
                "datetime": f"{_iso(query.start)}/{_iso(query.end)}",
                "limit": PAGE_LIMIT,
            }
            if next_token is not None:
                body["next"] = next_token
            response = await self._call(CATALOG_PATH, "application/geo+json", body, rendering=False)
            try:
                document = response.json()
                features = document["features"]
                context = document.get("context")
                next_token = context.get("next") if isinstance(context, dict) else None
                if not isinstance(features, list):
                    raise TypeError
            except (ValueError, KeyError, TypeError, AttributeError):
                raise ProviderError("upstream_unavailable") from None
            for feature in features:
                candidate = self._candidate(feature)
                if candidate is not None:
                    found.setdefault(candidate.item_id, candidate)
            if next_token is None:
                return list(found.values())
        raise TooManyScenes

    @staticmethod
    def _candidate(feature: object) -> SceneCandidate | None:
        """A search result as a scene; features without an id, time or polygon are skipped."""
        try:
            if not isinstance(feature, dict):
                return None
            item_id = feature["id"]
            acquired = datetime.fromisoformat(
                str(feature["properties"]["datetime"]).replace("Z", "+00:00")
            )
            geometry = feature["geometry"]
            if geometry["type"] == "Polygon":
                geometry = {"type": "MultiPolygon", "coordinates": [geometry["coordinates"]]}
            if (
                geometry["type"] != "MultiPolygon"
                or not isinstance(item_id, str)
                or acquired.tzinfo is None
            ):
                return None
            return SceneCandidate(
                item_id=item_id[:256],
                acquired_at=acquired.astimezone(UTC),
                cloud_cover_percent=None,  # the Sandbox catalog has no scene-level cloud cover
                footprint_geojson=json.dumps(geometry, separators=(",", ":")),
            )
        except (KeyError, TypeError, ValueError):
            return None

    async def render(self, request: RenderRequest) -> RenderedImage:
        west, south, east, north = request.bounds
        body = {
            "input": {
                "bounds": {
                    "bbox": [west, south, east, north],
                    "properties": {"crs": "http://www.opengis.net/def/crs/EPSG/0/4326"},
                },
                "data": [
                    {
                        "type": SANDBOX_COLLECTION,
                        "dataFilter": {
                            "timeRange": {
                                "from": _iso(request.acquired_at - RENDER_WINDOW),
                                "to": _iso(request.acquired_at + RENDER_WINDOW),
                            }
                        },
                    }
                ],
            },
            "output": {
                "width": request.width,
                "height": request.height,
                "responses": [{"identifier": "default", "format": {"type": "image/png"}}],
            },
            "evalscript": TRUE_COLOR_EVALSCRIPT,
        }
        response = await self._call(PROCESS_PATH, "image/png", body, rendering=True)
        png = response.content
        try:
            size = _png_size(png)
        except ValueError:
            raise ProviderError("processing_failed") from None
        if len(png) > MAX_ARTIFACT_BYTES or size != (request.width, request.height):
            raise ProviderError("processing_failed")
        return RenderedImage(
            png=png,
            width=request.width,
            height=request.height,
            bounds=request.bounds,
            source_item_ids=(request.item_id,),
        )
