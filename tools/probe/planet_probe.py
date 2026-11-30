"""Human-run, local-only Planet capability probe (standard library only).

Run it yourself in a separate terminal; do not run it from an AI-agent session and never paste
its inputs into one. Credentials are read from a file outside this repository, are sent only to
the configured official Sentinel Hub / Planet authorization host, and are never printed. The
output is a minimal capability summary: no raw responses, tokens or headers.

See tools/probe/README.md for instructions.
"""

from __future__ import annotations

import argparse
import json
import os
import re
import ssl
import struct
import sys
import urllib.error
import urllib.parse
import urllib.request
import zlib
from collections.abc import Iterator
from dataclasses import dataclass, field
from datetime import UTC, datetime
from pathlib import Path

OFFICIAL_HOSTS = frozenset({"services.sentinel-hub.com", "services-uswest2.sentinel-hub.com"})
TOKEN_PATH = "/auth/realms/main/protocol/openid-connect/token"  # noqa: S105 (URL path)
CATALOG_PATH = "/catalog/v1/search"
PROCESS_PATH = "/process/v1"
SANDBOX_DOCS = "https://docs.planet.com/data/imagery/planetscope/sandbox/"
MAX_REQUESTS = 4  # token + search + one render + one spare
PAGE_LIMIT = 100  # Catalog API maximum items per page
MAX_DATE_PAGES = 12  # the date listing makes at most 1 token + 12 search requests
TARGET_SEPARATION_DAYS = 120
MAX_IMAGE_PIXELS = 256
MAX_AOI_SPAN_DEGREES = 0.05
MAX_RESPONSE_BYTES = 2_000_000
PNG_MAGIC = b"\x89PNG\r\n\x1a\n"

TRUE_COLOR_EVALSCRIPT = (
    "//VERSION=3\nfunction setup() {\n"
    '  return { input: ["red", "green", "blue"], output: { bands: 3 } };\n}\n'
    "function evaluatePixel(s) {\n"
    "  return [2.5 * s.red / 10000, 2.5 * s.green / 10000, 2.5 * s.blue / 10000];\n}"
)


class ProbeError(Exception):
    """A failure whose message is safe to print. Never put response bodies in it."""

    def __init__(self, category: str, message: str) -> None:
        super().__init__(message)
        self.category = category


class Secret:
    def __init__(self, value: str) -> None:
        self._value = value

    def reveal(self) -> str:
        return self._value

    def __repr__(self) -> str:
        return "Secret([redacted])"

    __str__ = __repr__


@dataclass(frozen=True)
class Credentials:
    client_id: str
    client_secret: Secret


@dataclass(frozen=True)
class ProbeConfig:
    collection_id: str  # as used by the APIs, e.g. "byoc-<uuid>"
    collection_name: str
    bbox: tuple[float, float, float, float]  # lon/lat WGS84: west, south, east, north
    interval_from: str
    interval_to: str
    deployment_host: str = "services.sentinel-hub.com"
    auth_host: str = "services.sentinel-hub.com"
    image_pixels: int = 256
    output_dir: Path | None = None
    coverage_reference: str = SANDBOX_DOCS
    evalscript: str = TRUE_COLOR_EVALSCRIPT


@dataclass(frozen=True)
class Endpoints:
    token: str
    catalog: str
    process: str


def official_endpoints(cfg: ProbeConfig) -> Endpoints:
    return Endpoints(
        token=f"https://{cfg.auth_host}{TOKEN_PATH}",
        catalog=f"https://{cfg.deployment_host}{CATALOG_PATH}",
        process=f"https://{cfg.deployment_host}{PROCESS_PATH}",
    )


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args: object, **kwargs: object) -> None:
        return None


class Http:
    """Allow-listed, redirect-free, request-capped HTTPS client. Never retries."""

    def __init__(
        self,
        allowed_hosts: frozenset[str] = OFFICIAL_HOSTS,
        *,
        allow_insecure_loopback: bool = False,
        max_requests: int = MAX_REQUESTS,
        timeout: float = 20.0,
    ) -> None:
        self._allowed_hosts = allowed_hosts
        self._allow_insecure_loopback = allow_insecure_loopback
        self._max_requests = max_requests
        self._timeout = timeout
        self.request_count = 0
        self._opener = urllib.request.build_opener(
            _NoRedirect,
            urllib.request.HTTPSHandler(context=ssl.create_default_context()),
        )

    def check_url(self, url: str) -> None:
        parts = urllib.parse.urlsplit(url)
        loopback = self._allow_insecure_loopback and parts.scheme == "http"
        if parts.scheme != "https" and not loopback:
            raise ProbeError("invalid request", "only https endpoints are allowed")
        if parts.hostname not in self._allowed_hosts:
            raise ProbeError("invalid request", "endpoint host is not on the allow list")
        if parts.username or parts.password or parts.query:
            raise ProbeError("invalid request", "endpoint must not carry credentials or a query")

    def post(self, url: str, body: bytes, headers: dict[str, str]) -> tuple[int, bytes]:
        self.check_url(url)
        if self.request_count >= self._max_requests:
            raise ProbeError("invalid request", "request cap reached")
        self.request_count += 1
        request = urllib.request.Request(url, data=body, headers=headers, method="POST")  # noqa: S310
        try:
            with self._opener.open(request, timeout=self._timeout) as response:  # noqa: S310
                return response.status, response.read(MAX_RESPONSE_BYTES)
        except urllib.error.HTTPError as err:
            return err.code, b""  # error bodies are deliberately discarded
        except TimeoutError:
            raise ProbeError("timeout", "request timed out") from None
        except urllib.error.URLError as err:
            if isinstance(err.reason, TimeoutError):
                raise ProbeError("timeout", "request timed out") from None
            raise ProbeError("network", "network or TLS failure") from None


def load_credentials(path: Path, repo_root: Path) -> Credentials:
    resolved = path.expanduser().resolve()
    if resolved.is_relative_to(repo_root.resolve()):
        raise ProbeError("invalid request", "credentials file must be outside the repository")
    if os.name == "posix" and resolved.stat().st_mode & 0o077:
        raise ProbeError("invalid request", "credentials file must not be group/world accessible")
    try:
        data = json.loads(resolved.read_text(encoding="utf-8"))
        client_id, client_secret = data["client_id"], data["client_secret"]
        if not (isinstance(client_id, str) and isinstance(client_secret, str)):
            raise TypeError
    except (OSError, ValueError, KeyError, TypeError):
        raise ProbeError(
            "invalid request",
            'credentials file must be JSON with "client_id" and "client_secret"',
        ) from None
    return Credentials(client_id, Secret(client_secret))


def validate_config(cfg: ProbeConfig) -> None:
    west, south, east, north = cfg.bbox
    if not (-180 <= west < east <= 180 and -90 <= south < north <= 90):
        raise ProbeError("invalid request", "invalid bounding box")
    if east - west > MAX_AOI_SPAN_DEGREES or north - south > MAX_AOI_SPAN_DEGREES:
        raise ProbeError("invalid request", f"bounding box exceeds {MAX_AOI_SPAN_DEGREES} degrees")
    if not 16 <= cfg.image_pixels <= MAX_IMAGE_PIXELS:
        raise ProbeError("invalid request", f"image_pixels must be 16..{MAX_IMAGE_PIXELS}")
    if cfg.deployment_host not in OFFICIAL_HOSTS or cfg.auth_host not in OFFICIAL_HOSTS:
        raise ProbeError("invalid request", "deployment/auth host is not an official host")
    if not cfg.collection_id.startswith("byoc-"):
        raise ProbeError("invalid request", 'collection_id must look like "byoc-<uuid>"')


def _json_headers(token: Secret, accept: str) -> dict[str, str]:
    return {
        "Content-Type": "application/json",
        "Accept": accept,
        "Authorization": f"Bearer {token.reveal()}",
    }


def token_request(creds: Credentials) -> tuple[bytes, dict[str, str]]:
    body = urllib.parse.urlencode(
        {
            "grant_type": "client_credentials",
            "client_id": creds.client_id,
            "client_secret": creds.client_secret.reveal(),
        }
    ).encode()
    return body, {
        "Content-Type": "application/x-www-form-urlencoded",
        "Accept": "application/json",
    }


def search_request(
    cfg: ProbeConfig, *, limit: int = 10, next_token: int | str | None = None
) -> bytes:
    payload: dict[str, object] = {
        "collections": [cfg.collection_id],
        "bbox": list(cfg.bbox),
        "datetime": f"{cfg.interval_from}/{cfg.interval_to}",
        "limit": limit,
    }
    if next_token is not None:
        payload["next"] = next_token
    return json.dumps(payload).encode()


def process_request(cfg: ProbeConfig, day: str, evalscript: str | None = None) -> bytes:
    payload = {
        "input": {
            "bounds": {
                "bbox": list(cfg.bbox),
                "properties": {"crs": "http://www.opengis.net/def/crs/EPSG/0/4326"},
            },
            "data": [
                {
                    "type": cfg.collection_id,
                    "dataFilter": {
                        "timeRange": {
                            "from": f"{day}T00:00:00Z",
                            "to": f"{day}T23:59:59Z",
                        }
                    },
                }
            ],
        },
        "output": {
            "width": cfg.image_pixels,
            "height": cfg.image_pixels,
            "responses": [{"identifier": "default", "format": {"type": "image/png"}}],
        },
        "evalscript": evalscript or cfg.evalscript,
    }
    return json.dumps(payload).encode()


_STATUS_CATEGORIES = {
    400: "invalid request",
    401: "authentication",
    402: "quota",
    403: "entitlement",
    404: "invalid request",  # e.g. unsupported collection or wrong deployment
    422: "invalid request",
    429: "quota",
}


def _raise_for_status(status: int, stage: str) -> None:
    if status == 200:
        return
    category = _STATUS_CATEGORIES.get(
        status, "timeout" if status in (408, 504) else "invalid request"
    )
    raise ProbeError(category, f"{stage} failed with HTTP {status}")


def fetch_token(http: Http, endpoints: Endpoints, creds: Credentials) -> Secret:
    body, headers = token_request(creds)
    status, raw = http.post(endpoints.token, body, headers)
    if status != 200:
        raise ProbeError("authentication", f"token request failed with HTTP {status}")
    try:
        token = json.loads(raw)["access_token"]
        if not isinstance(token, str) or not token:
            raise TypeError
    except (ValueError, KeyError, TypeError):
        raise ProbeError("authentication", "token response had no access token") from None
    return Secret(token)


def search_dates(http: Http, endpoints: Endpoints, cfg: ProbeConfig, token: Secret) -> list[str]:
    status, raw = http.post(
        endpoints.catalog,
        search_request(cfg),
        _json_headers(token, "application/geo+json"),
    )
    _raise_for_status(status, "catalog search")
    try:
        features = json.loads(raw)["features"]
        stamps = [f["properties"]["datetime"] for f in features]
        days = sorted(
            {s[:10] for s in stamps if isinstance(s, str) and re.match(r"\d{4}-\d\d-\d\d", s)}
        )
    except (ValueError, KeyError, TypeError):
        raise ProbeError(
            "invalid request", "catalog response was not in the expected shape"
        ) from None
    if not features:
        raise ProbeError("no data", "catalog search returned no results")
    return days


def render(
    http: Http,
    endpoints: Endpoints,
    cfg: ProbeConfig,
    token: Secret,
    day: str,
    evalscript: str | None = None,
) -> bytes:
    status, raw = http.post(
        endpoints.process,
        process_request(cfg, day, evalscript),
        _json_headers(token, "image/png"),
    )
    _raise_for_status(status, "render")
    if not raw.startswith(PNG_MAGIC):
        raise ProbeError("invalid request", "render response was not a PNG image")
    return raw


def check_output_dir(out_dir: Path | None, repo_root: Path | None) -> None:
    if out_dir is not None and out_dir.resolve().is_relative_to(
        (repo_root or Path.cwd()).resolve()
    ):
        raise ProbeError("invalid request", "output_dir must be outside the repository")


@dataclass
class Report:
    checked_at: str = field(
        default_factory=lambda: datetime.now(UTC).strftime("%Y-%m-%dT%H:%M:%SZ")
    )
    fields: dict[str, str] = field(default_factory=dict)


def run_probe(
    cfg: ProbeConfig,
    creds: Credentials,
    http: Http,
    endpoints: Endpoints | None = None,
    repo_root: Path | None = None,
) -> Report:
    validate_config(cfg)
    endpoints = endpoints or official_endpoints(cfg)
    out_dir = cfg.output_dir
    check_output_dir(out_dir, repo_root)

    unknown = "unknown"
    report = Report(
        fields={
            "Authentication succeeded": "no",
            "Intended authorization hostname": cfg.auth_host,
            "Trial expiration visible": unknown,
            "Credits visible": unknown,
            "API deployment hostname": cfg.deployment_host,
            "Collection display name": cfg.collection_name,
            "API-specific collection identifier": cfg.collection_id,
            "Official coverage/source reference": cfg.coverage_reference,
            "Small AOI is within documented coverage": unknown
            + " (compare with the official GeoJSON)",
            "Search interval": f"{cfg.interval_from} / {cfg.interval_to}",
            "Search succeeded": "no",
            "Number of returned results": unknown,
            "Two usable acquisition dates": "unavailable",
            "True-color render succeeded": "no",
            "Render CRS and geographic bounds verified": "no (request-side only)",
            "Quality-mask/band metadata verified": unknown,
            "Statistical API tested": "no",
            "Attribution/license reference": SANDBOX_DOCS + " (CC-BY-NC)",
            "Safe failure category, if any": "none",
        }
    )
    try:
        token = fetch_token(http, endpoints, creds)
        report.fields["Authentication succeeded"] = "yes"
        days = search_dates(http, endpoints, cfg, token)
        report.fields["Search succeeded"] = "yes"
        report.fields["Number of returned results"] = f">={len(days)} distinct dates (first page)"
        report.fields["Small AOI is within documented coverage"] = "yes (search returned data)"
        if len(days) >= 2:
            report.fields["Two usable acquisition dates"] = f"{days[0]}, {days[-1]}"
        image = render(http, endpoints, cfg, token, days[0])
        report.fields["True-color render succeeded"] = "yes"
        if out_dir is not None:
            out_dir.mkdir(parents=True, exist_ok=True)
            (out_dir / "probe-render.png").write_bytes(image)
    except ProbeError as err:
        report.fields["Safe failure category, if any"] = f"{err.category}: {err}"
    return report


def format_report(report: Report) -> str:
    lines = [
        "| Field | Value |",
        "| --- | --- |",
        f"| Checked at, UTC | {report.checked_at} |",
    ]
    lines += [f"| {key} | {value} |" for key, value in report.fields.items()]
    return "\n".join(lines)


@dataclass(frozen=True)
class DayStats:
    day: str
    scenes: int
    best_cloud: float | None  # lowest eo:cloud_cover among that day's scenes, if provided
    covering: int | None = None  # scenes whose footprint contains the whole box; None if unknown


def _in_ring(ring: object, lon: float, lat: float) -> bool:
    if not isinstance(ring, list) or len(ring) < 4:
        raise TypeError
    inside = False
    for (x1, y1), (x2, y2) in zip(ring, ring[1:], strict=False):
        if (y1 > lat) != (y2 > lat) and lon < (x2 - x1) * (lat - y1) / (y2 - y1) + x1:
            inside = not inside
    return inside


def footprint_covers_bbox(geometry: object, bbox: tuple[float, float, float, float]) -> bool | None:
    """True when all four box corners lie inside one footprint polygon; None if unreadable."""
    if not isinstance(geometry, dict):
        return None
    kind, coords = geometry.get("type"), geometry.get("coordinates")
    try:
        if kind == "Polygon":
            polygons = [coords]
        elif kind == "MultiPolygon" and isinstance(coords, list):
            polygons = coords
        else:
            return None
        west, south, east, north = bbox
        corners = [(west, south), (east, south), (east, north), (west, north)]
        for polygon in polygons:
            if not isinstance(polygon, list) or not polygon:
                continue
            outer, holes = polygon[0], polygon[1:]
            if all(
                _in_ring(outer, lon, lat) and not any(_in_ring(h, lon, lat) for h in holes)
                for lon, lat in corners
            ):
                return True
    except (TypeError, ValueError, ZeroDivisionError):
        return None
    return False


@dataclass
class DateListing:
    report: Report
    days: list[DayStats] = field(default_factory=list)
    pairs: list[tuple[DayStats, DayStats]] = field(default_factory=list)


def _cloud_value(properties: object) -> float | None:
    if not isinstance(properties, dict):
        return None
    value = properties.get("eo:cloud_cover")
    if isinstance(value, bool) or not isinstance(value, int | float):
        return None
    return float(value)


def _next_token(body: dict[str, object]) -> int | str | None:
    """`context.next` is an integer in Planet's guide and a string in its API reference."""
    context = body.get("context")
    value = context.get("next") if isinstance(context, dict) else None
    if isinstance(value, int) and not isinstance(value, bool):
        return value
    if isinstance(value, str) and re.fullmatch(r"[\w.-]{1,64}", value):
        return value
    return None


def list_acquisition_days(
    http: Http, endpoints: Endpoints, cfg: ProbeConfig, token: Secret
) -> tuple[list[DayStats], str | None, list[str]]:
    """Page through search results.

    Returns per-day stats, why the listing may be incomplete (None when it is complete), and the
    property names seen on scenes (names only, never values).
    """
    scenes: dict[str, list[tuple[float | None, bool | None]]] = {}
    names: set[str] = set()
    next_token: int | str | None = None
    incomplete: str | None = None
    for _ in range(MAX_DATE_PAGES):
        status, raw = http.post(
            endpoints.catalog,
            search_request(cfg, limit=PAGE_LIMIT, next_token=next_token),
            _json_headers(token, "application/geo+json"),
        )
        _raise_for_status(status, "catalog search")
        try:
            body = json.loads(raw)
            features = body["features"]
            for feature in features:
                properties = feature["properties"]
                stamp = properties["datetime"]
                names.update(k for k in properties if re.fullmatch(r"[\w:.-]{1,40}", k))
                if isinstance(stamp, str) and re.match(r"\d{4}-\d\d-\d\d", stamp):
                    covers = footprint_covers_bbox(feature.get("geometry"), cfg.bbox)
                    scenes.setdefault(stamp[:10], []).append((_cloud_value(properties), covers))
            following = _next_token(body)
        except (ValueError, KeyError, TypeError, AttributeError):
            raise ProbeError(
                "invalid request", "catalog response was not in the expected shape"
            ) from None
        if following is None:
            if len(features) >= PAGE_LIMIT:
                incomplete = "unconfirmed: the last page was full but gave no next-page token"
            else:
                incomplete = None
            break
        next_token = following
        incomplete = "no (page cap reached; narrow the interval)"
    if not scenes:
        raise ProbeError("no data", "catalog search returned no results")
    days = []
    for day in sorted(scenes):
        items = scenes[day]
        clouds = [c for c, _ in items if c is not None]
        known = [cov for _, cov in items if cov is not None]
        days.append(
            DayStats(
                day,
                len(items),
                min(clouds) if clouds else None,
                sum(1 for cov in known if cov) if known else None,
            )
        )
    return days, incomplete, sorted(names)[:30]


def suggest_pairs(
    days: list[DayStats], min_separation_days: int, max_cloud: float, limit: int = 3
) -> list[tuple[DayStats, DayStats]]:
    """Rank candidate before/after pairs; a suggestion to review, never a decision."""
    candidates = list(days)
    if any(d.covering is not None for d in candidates):
        candidates = [d for d in candidates if d.covering]
    if any(d.best_cloud is not None for d in candidates):
        candidates = [
            d for d in candidates if d.best_cloud is not None and d.best_cloud <= max_cloud
        ]
    scored = []
    for i, before in enumerate(candidates):
        for after in candidates[i + 1 :]:
            gap = (datetime.fromisoformat(after.day) - datetime.fromisoformat(before.day)).days
            if gap < min_separation_days:
                continue
            worst = max(before.best_cloud or 0.0, after.best_cloud or 0.0)
            scored.append(((round(worst / 5), abs(gap - TARGET_SEPARATION_DAYS)), before, after))
    scored.sort(key=lambda item: (item[0], item[1].day, item[2].day))
    chosen: list[tuple[DayStats, DayStats]] = []
    for _, before, after in scored:
        # Skip near-duplicates: each suggested pair should use dates well apart from the others.
        if all(
            abs((datetime.fromisoformat(before.day) - datetime.fromisoformat(b.day)).days) >= 14
            or abs((datetime.fromisoformat(after.day) - datetime.fromisoformat(a.day)).days) >= 14
            for b, a in chosen
        ):
            chosen.append((before, after))
        if len(chosen) == limit:
            break
    return chosen


def run_date_listing(
    cfg: ProbeConfig,
    creds: Credentials,
    http: Http,
    endpoints: Endpoints | None = None,
    *,
    min_separation_days: int = 60,
    max_cloud: float = 20.0,
) -> DateListing:
    validate_config(cfg)
    endpoints = endpoints or official_endpoints(cfg)
    report = Report(
        fields={
            "Authentication succeeded": "no",
            "API deployment hostname": cfg.deployment_host,
            "API-specific collection identifier": cfg.collection_id,
            "Search interval": f"{cfg.interval_from} / {cfg.interval_to}",
            "Search succeeded": "no",
            "Attribution/license reference": SANDBOX_DOCS + " (CC-BY-NC)",
            "Safe failure category, if any": "none",
        }
    )
    listing = DateListing(report)
    try:
        token = fetch_token(http, endpoints, creds)
        report.fields["Authentication succeeded"] = "yes"
        days, incomplete, names = list_acquisition_days(http, endpoints, cfg, token)
        report.fields["Search succeeded"] = "yes"
        with_cloud = sum(1 for d in days if d.best_cloud is not None)
        report.fields["Distinct acquisition dates"] = str(len(days))
        report.fields["Scenes returned"] = str(sum(d.scenes for d in days))
        report.fields["Dates with cloud-cover metadata"] = f"{with_cloud} of {len(days)}"
        covered = sum(1 for d in days if d.covering)
        report.fields["Dates with a scene covering the whole box"] = (
            f"{covered} of {len(days)}"
            if any(d.covering is not None for d in days)
            else "unknown (no scene footprints returned)"
        )
        report.fields["Scene property names"] = ", ".join(names) or "none"
        report.fields["Listing complete"] = incomplete or "yes"
        listing.days = days
        listing.pairs = suggest_pairs(days, min_separation_days, max_cloud)
    except ProbeError as err:
        report.fields["Safe failure category, if any"] = f"{err.category}: {err}"
    return listing


def format_date_listing(listing: DateListing) -> str:
    lines = [format_report(listing.report)]
    if listing.days:
        have_cover = any(d.covering is not None for d in listing.days)
        shown = [d for d in listing.days if d.covering] if have_cover else listing.days
        lines += [
            "",
            "| Date | Scenes | Scenes covering the whole box | Best scene cloud % |",
            "| --- | --- | --- | --- |",
        ]
        for d in shown:
            cloud = "unknown" if d.best_cloud is None else f"{d.best_cloud:g}"
            cover = "unknown" if d.covering is None else str(d.covering)
            lines.append(f"| {d.day} | {d.scenes} | {cover} | {cloud} |")
        if len(shown) < len(listing.days):
            lines.append(
                f"({len(listing.days) - len(shown)} dates omitted: no scene footprint covers the "
                "whole box, so a render would be partly or fully blank.)"
            )
        lines += [
            "",
            "Suggested before/after pairs (lowest cloud first, then about four months apart):",
        ]
        if listing.pairs:
            lines += [f"- {before.day} -> {after.day}" for before, after in listing.pairs]
        else:
            lines.append(
                "- none met the separation and cloud limits; adjust the limits or interval"
            )
        lines.append(
            "Cloud values are scene-level, not clear coverage over the small area; "
            "compare the same season to avoid mistaking seasonal change for site change."
        )
    return "\n".join(lines)


MASK_EVALSCRIPT = (
    "//VERSION=3\nfunction setup() {\n"
    '  return { input: ["cloud", "dataMask"], output: { bands: 3, sampleType: "UINT8" } };\n}\n'
    "function evaluatePixel(s) {\n"
    "  return [s.cloud * 255, s.dataMask * 255, 0];\n}"
)
MAX_RENDER_DATES = 4  # --render-dates makes 1 token request + 2 requests per date
MAX_DECODED_PIXELS = MAX_IMAGE_PIXELS * MAX_IMAGE_PIXELS
_PNG_CHANNELS = {0: 1, 2: 3, 6: 4}  # color type -> channels (8-bit, non-interlaced only)


@dataclass(frozen=True)
class PngImage:
    width: int
    height: int
    channels: int
    rows: list[bytearray]

    def pixels(self) -> Iterator[bytes]:
        n = self.channels
        for row in self.rows:
            for x in range(0, len(row), n):
                yield bytes(row[x : x + n])


def _paeth(a: int, b: int, c: int) -> int:
    p = a + b - c
    pa, pb, pc = abs(p - a), abs(p - b), abs(p - c)
    if pa <= pb and pa <= pc:
        return a
    return b if pb <= pc else c


def decode_png(data: bytes) -> PngImage:
    """Decode an 8-bit, non-interlaced PNG (the only kind the Process API returns here)."""
    if not data.startswith(PNG_MAGIC):
        raise ProbeError("invalid request", "response was not a PNG image")
    header: tuple[int, ...] | None = None
    idat = bytearray()
    pos = len(PNG_MAGIC)
    while pos + 8 <= len(data):
        length, kind = struct.unpack(">I4s", data[pos : pos + 8])
        body = data[pos + 8 : pos + 8 + length]
        pos += 12 + length
        if kind == b"IHDR" and len(body) == 13:
            header = struct.unpack(">IIBBBBB", body)
        elif kind == b"IDAT":
            idat += body
        elif kind == b"IEND":
            break
    if header is None:
        raise ProbeError("invalid request", "PNG has no header")
    width, height, depth, color, _, _, interlace = header
    if depth != 8 or color not in _PNG_CHANNELS or interlace != 0:
        raise ProbeError("invalid request", "PNG format is not 8-bit non-interlaced gray/RGB/RGBA")
    if width < 1 or height < 1 or width * height > MAX_DECODED_PIXELS:
        raise ProbeError("invalid request", "PNG dimensions are outside the expected range")
    channels = _PNG_CHANNELS[color]
    stride = width * channels
    expected = (stride + 1) * height
    try:
        raw = zlib.decompressobj().decompress(bytes(idat), expected + 1)
    except zlib.error:
        raise ProbeError("invalid request", "PNG image data is corrupt") from None
    if len(raw) != expected:
        raise ProbeError("invalid request", "PNG image data has an unexpected length")
    rows: list[bytearray] = []
    prev = bytearray(stride)
    for y in range(height):
        start = y * (stride + 1)
        kind_byte = raw[start]
        line = bytearray(raw[start + 1 : start + 1 + stride])
        for i in range(stride):
            left = line[i - channels] if i >= channels else 0
            up = prev[i]
            if kind_byte == 1:
                line[i] = (line[i] + left) & 255
            elif kind_byte == 2:
                line[i] = (line[i] + up) & 255
            elif kind_byte == 3:
                line[i] = (line[i] + ((left + up) >> 1)) & 255
            elif kind_byte == 4:
                upleft = prev[i - channels] if i >= channels else 0
                line[i] = (line[i] + _paeth(left, up, upleft)) & 255
            elif kind_byte != 0:
                raise ProbeError("invalid request", "PNG uses an unknown filter")
        rows.append(line)
        prev = line
    return PngImage(width, height, channels, rows)


def blank_percent(image: PngImage) -> float:
    """Percent of pixels that are fully transparent or all-zero colour (no data / black)."""
    blank = 0
    colour = 1 if image.channels < 3 else 3
    for px in image.pixels():
        transparent = image.channels == 4 and px[3] == 0
        if transparent or not any(px[:colour]):
            blank += 1
    return 100.0 * blank / (image.width * image.height)


LOW_CONTRAST = 0.08  # std/mean of brightness; real renders: clear 0.48, dim 0.16, hazy 0.04


def image_stats(image: PngImage) -> tuple[float, float, float]:
    """Mean brightness, contrast (std/mean) and percent of near-white pixels, 0-255 scale."""
    total = image.width * image.height
    values: list[float] = []
    white = 0
    for px in image.pixels():
        lum = 0.299 * px[0] + 0.587 * px[1] + 0.114 * px[2] if image.channels >= 3 else px[0]
        values.append(lum)
        white += lum >= 240
    mean = sum(values) / total
    variance = sum((v - mean) ** 2 for v in values) / total
    return mean, (variance**0.5 / mean if mean else 0.0), 100.0 * white / total


@dataclass(frozen=True)
class MaskStats:
    valid_percent: float  # pixels the provider says contain data
    cloud_percent: float | None  # share of valid pixels flagged by the UDM2 cloud band
    binary: bool  # every cloud value was exactly 0 or 255 (the expected 0/1 flag)


def mask_stats(image: PngImage) -> MaskStats:
    if image.channels < 2:
        raise ProbeError("invalid request", "mask image has too few channels")
    valid = cloudy = nonbinary = 0
    for px in image.pixels():
        if px[0] not in (0, 255):
            nonbinary += 1
        if px[1] >= 128:
            valid += 1
            if px[0] >= 128:
                cloudy += 1
    total = image.width * image.height
    return MaskStats(
        valid_percent=100.0 * valid / total,
        cloud_percent=100.0 * cloudy / valid if valid else None,
        binary=nonbinary == 0,
    )


@dataclass(frozen=True)
class DateCheck:
    day: str
    blank: float | None = None
    mask: MaskStats | None = None
    saved: bool = False
    notes: tuple[str, ...] = ()
    contrast: float | None = None


@dataclass
class RenderCheck:
    report: Report
    checks: list[DateCheck] = field(default_factory=list)


def parse_render_dates(value: str) -> list[str]:
    days = [part.strip() for part in value.split(",") if part.strip()]
    if not 1 <= len(days) <= MAX_RENDER_DATES:
        raise ProbeError("invalid request", f"give 1 to {MAX_RENDER_DATES} dates")
    for day in days:
        try:
            if not re.fullmatch(r"\d{4}-\d{2}-\d{2}", day):
                raise ValueError
            datetime.strptime(day, "%Y-%m-%d")
        except ValueError:
            raise ProbeError("invalid request", "dates must look like YYYY-MM-DD") from None
    return list(dict.fromkeys(days))


def _check_one_date(
    http: Http,
    endpoints: Endpoints,
    cfg: ProbeConfig,
    token: Secret,
    day: str,
    out_dir: Path | None,
) -> DateCheck:
    notes: list[str] = []
    blank: float | None = None
    contrast: float | None = None
    saved = False
    try:
        png = render(http, endpoints, cfg, token, day)
        image = decode_png(png)
        if (image.width, image.height) != (cfg.image_pixels, cfg.image_pixels):
            notes.append(f"size {image.width}x{image.height} differs from request")
        blank = blank_percent(image)
        _, contrast, white = image_stats(image)
        if blank > 50:
            notes.append("mostly blank: no data or black")
        elif white > 50:
            notes.append("mostly white: thick cloud, snow or saturation")
        elif contrast < LOW_CONTRAST:
            notes.append("low contrast: possible haze, fog or thin cloud the cloud band can miss")
        if out_dir is not None:
            out_dir.mkdir(parents=True, exist_ok=True)
            (out_dir / f"probe-render-{day}.png").write_bytes(png)
            saved = True
    except ProbeError as err:
        return DateCheck(day, notes=(f"true-colour render failed: {err.category}: {err}",))
    mask: MaskStats | None = None
    try:
        mask = mask_stats(decode_png(render(http, endpoints, cfg, token, day, MASK_EVALSCRIPT)))
        if not mask.binary:
            notes.append("cloud band values are not a 0/1 flag; meaning unverified")
        if mask.valid_percent < 100:
            notes.append("part of the area has no data")
    except ProbeError as err:
        notes.append(f"quality mask unavailable: {err.category}: {err}")
    return DateCheck(day, blank, mask, saved, tuple(notes), contrast)


def run_render_check(
    cfg: ProbeConfig,
    creds: Credentials,
    http: Http,
    days: list[str],
    endpoints: Endpoints | None = None,
    repo_root: Path | None = None,
) -> RenderCheck:
    validate_config(cfg)
    endpoints = endpoints or official_endpoints(cfg)
    check_output_dir(cfg.output_dir, repo_root)
    report = Report(
        fields={
            "Authentication succeeded": "no",
            "API deployment hostname": cfg.deployment_host,
            "API-specific collection identifier": cfg.collection_id,
            "Render size requested": f"{cfg.image_pixels}x{cfg.image_pixels}",
            "Images saved to": "output_dir (outside the repository)"
            if cfg.output_dir
            else "not saved (no output_dir configured)",
            "Attribution/license reference": SANDBOX_DOCS + " (CC-BY-NC)",
            "Safe failure category, if any": "none",
        }
    )
    result = RenderCheck(report)
    try:
        token = fetch_token(http, endpoints, creds)
        report.fields["Authentication succeeded"] = "yes"
        for day in days:
            result.checks.append(_check_one_date(http, endpoints, cfg, token, day, cfg.output_dir))
    except ProbeError as err:
        report.fields["Safe failure category, if any"] = f"{err.category}: {err}"
    return result


def format_render_check(result: RenderCheck) -> str:
    lines = [
        format_report(result.report),
        "",
        "| Date | Blank % | Valid data % | Cloud-flagged % of valid | Contrast | Notes |",
        "| --- | --- | --- | --- | --- | --- |",
    ]
    for check in result.checks:
        blank = "n/a" if check.blank is None else f"{check.blank:.1f}"
        contrast = "n/a" if check.contrast is None else f"{check.contrast:.2f}"
        valid = cloud = "n/a"
        if check.mask is not None:
            valid = f"{check.mask.valid_percent:.1f}"
            cloud = "n/a" if check.mask.cloud_percent is None else f"{check.mask.cloud_percent:.1f}"
        notes = "; ".join(check.notes)
        lines.append(f"| {check.day} | {blank} | {valid} | {cloud} | {contrast} | {notes} |")
    lines += [
        "",
        "Blank % is black/transparent pixels in the true-colour render. Contrast is brightness "
        "std/mean (below "
        f"{LOW_CONTRAST} is flagged): a rough haze/fog check, calibrated on only four renders. "
        "Cloud-flagged % is the UDM2 `cloud` band only (not shadow, haze or snow) and can read "
        "0 on a visibly hazy image. Open the saved images and look at them before choosing a "
        "pair. Georeferencing is not verified.",
    ]
    return "\n".join(lines)


def load_config(path: Path) -> ProbeConfig:
    try:
        raw = json.loads(path.read_text(encoding="utf-8"))
        return ProbeConfig(
            collection_id=raw["collection_id"],
            collection_name=raw.get("collection_name", "unknown"),
            bbox=tuple(float(v) for v in raw["bbox"]),  # type: ignore[arg-type]
            interval_from=raw["interval_from"],
            interval_to=raw["interval_to"],
            deployment_host=raw.get("deployment_host", "services.sentinel-hub.com"),
            auth_host=raw.get("auth_host", "services.sentinel-hub.com"),
            image_pixels=int(raw.get("image_pixels", 256)),
            output_dir=Path(raw["output_dir"]) if raw.get("output_dir") else None,
        )
    except (OSError, ValueError, KeyError, TypeError):
        raise ProbeError("invalid request", "config file is missing or malformed") from None


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument(
        "--config", type=Path, required=True, help="non-secret probe settings (JSON)"
    )
    parser.add_argument(
        "--credentials",
        type=Path,
        default=os.environ.get("SITEWATCH_PLANET_CREDENTIALS_FILE"),
        help="JSON credentials file outside the repository (never pass the secret itself)",
    )
    parser.add_argument(
        "--dry-run", action="store_true", help="validate settings; make no requests"
    )
    parser.add_argument(
        "--list-dates",
        action="store_true",
        help="list every acquisition date in the configured interval (token + up to "
        f"{MAX_DATE_PAGES} search pages; no render) and suggest before/after pairs",
    )
    parser.add_argument("--min-separation-days", type=int, default=60)
    parser.add_argument("--max-cloud", type=float, default=20.0)
    parser.add_argument(
        "--render-dates",
        help=f"comma-separated YYYY-MM-DD dates (at most {MAX_RENDER_DATES}): render each, save "
        "true-colour PNGs to output_dir, and report blank/no-data and UDM2 cloud-flag percentages",
    )
    args = parser.parse_args(argv)
    repo_root = Path(__file__).resolve().parents[2]
    try:
        cfg = load_config(args.config)
        validate_config(cfg)
        if args.list_dates and args.render_dates:
            raise ProbeError("invalid request", "use --list-dates or --render-dates, not both")
        render_days = parse_render_dates(args.render_dates) if args.render_dates else None
        if args.dry_run:
            print("configuration is valid; no requests were made")
            return 0
        if args.credentials is None:
            raise ProbeError(
                "invalid request",
                "provide --credentials or SITEWATCH_PLANET_CREDENTIALS_FILE",
            )
        creds = load_credentials(Path(args.credentials), repo_root)
        if render_days:
            checked = run_render_check(
                cfg,
                creds,
                Http(max_requests=1 + 2 * len(render_days)),
                render_days,
                repo_root=repo_root,
            )
            print(format_render_check(checked))
            return 0 if checked.report.fields["Safe failure category, if any"] == "none" else 1
        if args.list_dates:
            listing = run_date_listing(
                cfg,
                creds,
                Http(max_requests=MAX_DATE_PAGES + 1),
                min_separation_days=args.min_separation_days,
                max_cloud=args.max_cloud,
            )
            print(format_date_listing(listing))
            return 0 if listing.report.fields["Safe failure category, if any"] == "none" else 1
        report = run_probe(cfg, creds, Http(), repo_root=repo_root)
    except ProbeError as err:
        print(f"probe could not run: [{err.category}] {err}", file=sys.stderr)
        return 2
    print(format_report(report))
    return 0 if report.fields["Safe failure category, if any"] == "none" else 1


if __name__ == "__main__":
    raise SystemExit(main())
