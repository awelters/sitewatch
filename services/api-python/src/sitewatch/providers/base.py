"""The imagery-provider boundary used by the API (search) and the worker (render)."""

from dataclasses import dataclass, field
from datetime import datetime
from decimal import Decimal
from typing import Literal, Protocol

FailureCode = Literal[
    "upstream_denied",
    "upstream_rate_limited",
    "upstream_timeout",
    "upstream_unavailable",
    "no_imagery",
    "processing_failed",
    "artifact_failed",
    "internal_error",
]
RETRYABLE_CODES: frozenset[str] = frozenset(
    {"upstream_timeout", "upstream_rate_limited", "upstream_unavailable"}
)

_SAFE_MESSAGES: dict[str, str] = {
    "upstream_denied": "The imagery provider denied access to this request.",
    "upstream_rate_limited": "The imagery provider is rate limiting requests. Try again later.",
    "upstream_timeout": "The imagery provider did not answer in time.",
    "upstream_unavailable": "The imagery provider is temporarily unavailable.",
    "no_imagery": "The imagery provider has no imagery for this scene.",
    "processing_failed": "The imagery could not be rendered.",
    "artifact_failed": "The rendered image could not be stored.",
    "internal_error": "An internal error stopped this job.",
}


def safe_message(code: str) -> str:
    return _SAFE_MESSAGES[code]


class ProviderError(Exception):
    """A provider failure. The message is fixed per code, never a provider response body."""

    def __init__(self, code: FailureCode, *, retry_after: int | None = None) -> None:
        super().__init__(code)
        self.code: FailureCode = code
        self.message = safe_message(code)
        self.retry_after = retry_after

    @property
    def retryable(self) -> bool:
        return self.code in RETRYABLE_CODES


class TooManyScenes(Exception):
    """The interval holds more scenes than one search may collect; the caller must narrow it."""


@dataclass(frozen=True, slots=True)
class ProviderDescriptor:
    name: str
    collection: str
    data_mode: Literal["synthetic_demo", "planet_sandbox"]
    attribution: str
    license: str
    mosaicking: Literal["SIMPLE", "TILE", "ORBIT"] | None
    render_width: int
    render_height: int


@dataclass(frozen=True, slots=True)
class SearchQuery:
    # Only the fake provider reads the name (its outcomes are triggered by it); the live adapter
    # never sends user text to the vendor.
    site_name: str
    geometry_geojson: str
    start: datetime
    end: datetime


@dataclass(frozen=True, slots=True)
class SceneCandidate:
    item_id: str
    acquired_at: datetime
    cloud_cover_percent: Decimal | None
    footprint_geojson: str
    metadata: dict[str, object] = field(default_factory=dict)


@dataclass(frozen=True, slots=True)
class RenderRequest:
    site_name: str
    item_id: str
    acquired_at: datetime
    # (west, south, east, north) of the site; the live adapter renders exactly this box.
    bounds: tuple[float, float, float, float]
    width: int
    height: int


@dataclass(frozen=True, slots=True)
class RenderedImage:
    png: bytes
    width: int
    height: int
    bounds: tuple[float, float, float, float]
    source_item_ids: tuple[str, ...]


class ImageryProvider(Protocol):
    @property
    def descriptor(self) -> ProviderDescriptor: ...

    async def search(self, query: SearchQuery) -> list[SceneCandidate]:
        """Scenes in the interval whose footprint intersects the geometry, in any order."""
        ...

    async def render(self, request: RenderRequest) -> RenderedImage: ...

    async def aclose(self) -> None: ...
