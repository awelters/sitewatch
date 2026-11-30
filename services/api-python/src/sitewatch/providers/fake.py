"""Deterministic offline provider driven by `fixtures/planet/`.

Provider outcomes are triggered by the exact site name (see contracts/README.md, "Fake data
mode"). Spatial filtering (footprint intersects the site) is done by the service with the
database's `SceneRefIntersectsSite` query, so this class only applies the interval.
"""

import hashlib
import json
import struct
import zlib
from datetime import datetime
from decimal import Decimal
from pathlib import Path
from typing import Any

from sitewatch.providers.base import (
    FailureCode,
    ProviderDescriptor,
    ProviderError,
    RenderedImage,
    RenderRequest,
    SceneCandidate,
    SearchQuery,
)

TRIGGER_PREFIX = "fake-outcome:"
SEARCH_TRIGGERS: dict[str, tuple[FailureCode, int | None]] = {
    "access-denied": ("upstream_denied", None),
    "rate-limited": ("upstream_rate_limited", 2),
    "timeout": ("upstream_timeout", None),
}
RENDER_TRIGGERS: dict[str, tuple[FailureCode, int | None]] = {
    "processing-failed": ("processing_failed", None),
    "render-denied": ("upstream_denied", None),
    "render-timeout": ("upstream_timeout", None),
    "render-rate-limited": ("upstream_rate_limited", None),
}
PNG_MAGIC = b"\x89PNG\r\n\x1a\n"


class FixtureError(RuntimeError):
    pass


def decode_rgb_png(png: bytes) -> tuple[int, int, bytes]:
    """Decodes the fixture PNGs (8-bit RGB, unfiltered rows) with a bounded decompression."""
    if not png.startswith(PNG_MAGIC):
        raise FixtureError("not a PNG")
    pos, idat, size = 8, bytearray(), (0, 0)
    while pos + 8 <= len(png):
        (length,) = struct.unpack(">I", png[pos : pos + 4])
        kind = png[pos + 4 : pos + 8]
        body = png[pos + 8 : pos + 8 + length]
        if kind == b"IHDR":
            width, height, depth, color, _, _, interlace = struct.unpack(">IIBBBBB", body)
            if (depth, color, interlace) != (8, 2, 0):
                raise FixtureError("fixture PNGs must be 8-bit RGB, not interlaced")
            size = (width, height)
        elif kind == b"IDAT":
            idat += body
        pos += 12 + length
    width, height = size
    expected = height * (width * 3 + 1)
    decompressor = zlib.decompressobj()
    raw = decompressor.decompress(bytes(idat), expected + 1)
    if len(raw) != expected:
        raise FixtureError("unexpected pixel data size")
    stride = width * 3 + 1
    if any(raw[y * stride] != 0 for y in range(height)):
        raise FixtureError("fixture PNGs use unfiltered rows")
    return width, height, b"".join(raw[y * stride + 1 : (y + 1) * stride] for y in range(height))


def _multipolygon(geometry: dict[str, Any]) -> str:
    if geometry["type"] == "Polygon":
        geometry = {"type": "MultiPolygon", "coordinates": [geometry["coordinates"]]}
    return json.dumps(geometry, separators=(",", ":"))


def _parse_time(value: str) -> datetime:
    return datetime.fromisoformat(value.replace("Z", "+00:00"))


class FakeProvider:
    def __init__(self, fixtures_dir: Path) -> None:
        try:
            scenes_doc = json.loads((fixtures_dir / "scenes.json").read_text(encoding="utf-8"))
            manifest = json.loads((fixtures_dir / "manifest.json").read_text(encoding="utf-8"))
        except (OSError, ValueError) as err:
            raise FixtureError(f"fake provider fixtures are unavailable in {fixtures_dir}") from err
        west, south, east, north = scenes_doc["image_bounds_wgs84"]
        self._bounds = (float(west), float(south), float(east), float(north))
        self._descriptor = ProviderDescriptor(
            name=scenes_doc["provider"],
            collection=scenes_doc["collection"],
            data_mode="synthetic_demo",
            attribution=scenes_doc["attribution"],
            license="CC0-1.0",
            mosaicking=None,
            render_width=128,
            render_height=128,
        )
        pixel_hashes = {m["image"]: m["pixel_sha256"] for m in manifest["images"]}
        self._scenes: dict[str, tuple[SceneCandidate, bytes]] = {}
        for scene in scenes_doc["scenes"]:
            png = (fixtures_dir / scene["image"]).read_bytes()
            width, height, pixels = decode_rgb_png(png)
            if (width, height) != (128, 128) or (
                hashlib.sha256(pixels).hexdigest() != pixel_hashes.get(scene["image"])
            ):
                raise FixtureError(f"{scene['image']} does not match fixtures/planet/manifest.json")
            cloud = scene["cloud_cover_percent"]
            candidate = SceneCandidate(
                item_id=scene["id"],
                acquired_at=_parse_time(scene["acquired_at"]),
                cloud_cover_percent=None if cloud is None else Decimal(str(cloud)),
                footprint_geojson=_multipolygon(scene["footprint"]),
                metadata={"fixture": scene["image"]},
            )
            self._scenes[scene["id"]] = (candidate, png)

    @property
    def descriptor(self) -> ProviderDescriptor:
        return self._descriptor

    @staticmethod
    def _trigger(site_name: str) -> str | None:
        return site_name[len(TRIGGER_PREFIX) :] if site_name.startswith(TRIGGER_PREFIX) else None

    async def search(self, query: SearchQuery) -> list[SceneCandidate]:
        trigger = self._trigger(query.site_name)
        if trigger in SEARCH_TRIGGERS:
            code, retry_after = SEARCH_TRIGGERS[trigger]
            raise ProviderError(code, retry_after=retry_after)
        if trigger == "empty-results":
            return []
        return [
            candidate
            for candidate, _ in self._scenes.values()
            if query.start <= candidate.acquired_at <= query.end
        ]

    async def render(self, request: RenderRequest) -> RenderedImage:
        trigger = self._trigger(request.site_name)
        if trigger in RENDER_TRIGGERS:
            code, retry_after = RENDER_TRIGGERS[trigger]
            raise ProviderError(code, retry_after=retry_after)
        entry = self._scenes.get(request.item_id)
        if entry is None:
            raise ProviderError("no_imagery")
        return RenderedImage(
            png=entry[1],
            width=128,
            height=128,
            bounds=self._bounds,
            source_item_ids=(request.item_id,),
        )

    async def aclose(self) -> None:
        return None
