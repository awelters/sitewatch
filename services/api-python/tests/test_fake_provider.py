import json
import shutil
from datetime import UTC, datetime
from decimal import Decimal
from pathlib import Path

import pytest

from sitewatch.providers.base import ProviderError, RenderRequest, SearchQuery
from sitewatch.providers.fake import FakeProvider, FixtureError, decode_rgb_png

FIXTURES = Path(__file__).resolve().parents[3] / "fixtures" / "planet"
START = datetime(2022, 5, 1, tzinfo=UTC)
END = datetime(2022, 10, 31, 23, 59, 59, tzinfo=UTC)


def query(name: str = "site", start: datetime = START, end: datetime = END) -> SearchQuery:
    return SearchQuery(site_name=name, geometry_geojson="{}", start=start, end=end)


def render_request(name: str = "site", item: str = "synthetic-scene-0002") -> RenderRequest:
    return RenderRequest(
        site_name=name,
        item_id=item,
        acquired_at=START,
        bounds=(0, 0, 1, 1),
        width=128,
        height=128,
    )


@pytest.fixture(scope="module")
def provider() -> FakeProvider:
    return FakeProvider(FIXTURES)


async def test_search_returns_the_six_fixture_scenes_with_unknown_cloud_kept(
    provider: FakeProvider,
) -> None:
    scenes = await provider.search(query())
    assert [s.item_id for s in scenes] == [f"synthetic-scene-000{n}" for n in range(1, 7)]
    assert scenes[1].cloud_cover_percent is None
    assert scenes[3].cloud_cover_percent == Decimal("0.0")
    assert json.loads(scenes[0].footprint_geojson)["type"] == "MultiPolygon"


async def test_search_applies_the_interval_inclusively(provider: FakeProvider) -> None:
    scenes = await provider.search(
        query(
            start=datetime(2022, 6, 14, 17, 10, tzinfo=UTC),
            end=datetime(2022, 8, 23, 17, 8, tzinfo=UTC),
        )
    )
    assert [s.item_id for s in scenes] == [
        "synthetic-scene-0002",
        "synthetic-scene-0003",
        "synthetic-scene-0004",
    ]
    assert (
        await provider.search(
            query(start=datetime(2030, 1, 1, tzinfo=UTC), end=datetime(2030, 2, 1, tzinfo=UTC))
        )
        == []
    )


@pytest.mark.parametrize(
    ("trigger", "code", "retry_after"),
    [
        ("access-denied", "upstream_denied", None),
        ("rate-limited", "upstream_rate_limited", 2),
        ("timeout", "upstream_timeout", None),
    ],
)
async def test_site_name_triggers_search_failures(
    provider: FakeProvider, trigger: str, code: str, retry_after: int | None
) -> None:
    with pytest.raises(ProviderError) as caught:
        await provider.search(query(f"fake-outcome:{trigger}"))
    assert caught.value.code == code
    assert caught.value.retry_after == retry_after


async def test_empty_results_trigger_and_untriggered_names(provider: FakeProvider) -> None:
    assert await provider.search(query("fake-outcome:empty-results")) == []
    assert await provider.search(query("fake-outcome:unknown-trigger"))
    assert await provider.search(query("not fake-outcome:access-denied"))


@pytest.mark.parametrize(
    ("trigger", "code", "retryable"),
    [
        ("processing-failed", "processing_failed", False),
        ("render-denied", "upstream_denied", False),
        ("render-timeout", "upstream_timeout", True),
        ("render-rate-limited", "upstream_rate_limited", True),
    ],
)
async def test_site_name_triggers_render_failures(
    provider: FakeProvider, trigger: str, code: str, retryable: bool
) -> None:
    with pytest.raises(ProviderError) as caught:
        await provider.render(render_request(f"fake-outcome:{trigger}"))
    assert (caught.value.code, caught.value.retryable) == (code, retryable)
    assert "fake-outcome" not in caught.value.message


async def test_render_returns_the_fixture_png_with_the_fixture_bounds(
    provider: FakeProvider,
) -> None:
    image = await provider.render(render_request())
    assert (image.width, image.height) == (128, 128)
    assert image.bounds == (-93.305, 44.947, -93.295, 44.953)
    assert image.source_item_ids == ("synthetic-scene-0002",)
    assert image.png == (FIXTURES / "images" / "scene-0002.png").read_bytes()


async def test_rendering_an_unknown_item_is_no_imagery(provider: FakeProvider) -> None:
    with pytest.raises(ProviderError) as caught:
        await provider.render(render_request(item="synthetic-scene-9999"))
    assert caught.value.code == "no_imagery"


def test_the_descriptor_carries_attribution_and_license(provider: FakeProvider) -> None:
    descriptor = provider.descriptor
    assert (descriptor.name, descriptor.collection) == ("synthetic", "synthetic-demo")
    assert descriptor.data_mode == "synthetic_demo"
    assert "Not satellite imagery" in descriptor.attribution
    assert descriptor.license == "CC0-1.0"
    assert descriptor.mosaicking is None


def test_a_fixture_that_disagrees_with_the_manifest_is_refused(tmp_path: Path) -> None:
    copy = tmp_path / "planet"
    shutil.copytree(FIXTURES, copy)
    manifest = json.loads((copy / "manifest.json").read_text(encoding="utf-8"))
    manifest["images"][0]["pixel_sha256"] = "0" * 64
    (copy / "manifest.json").write_text(json.dumps(manifest), encoding="utf-8")
    with pytest.raises(FixtureError, match="manifest"):
        FakeProvider(copy)


def test_missing_fixtures_fail_fast(tmp_path: Path) -> None:
    with pytest.raises(FixtureError, match="unavailable"):
        FakeProvider(tmp_path)


def test_png_decoding_is_strict() -> None:
    width, height, pixels = decode_rgb_png((FIXTURES / "images" / "scene-0001.png").read_bytes())
    assert (width, height, len(pixels)) == (128, 128, 128 * 128 * 3)
    with pytest.raises(FixtureError):
        decode_rgb_png(b"not a png")
