"""Pure rules: idempotency hashing and the worker's retry arithmetic."""

import hashlib
import json
import uuid

import pytest

from sitewatch.config import Settings
from sitewatch.generated import api_models as m
from sitewatch.providers.base import ProviderError, safe_message
from sitewatch.providers.fake import FakeProvider
from sitewatch.service.comparisons import initial_provenance, render_parameters, request_hash
from sitewatch.validation import validate_model
from sitewatch.worker.jobs import backoff_seconds

SITE = uuid.UUID("7b1f0c52-3d1e-4a46-9f43-0a5f2b6c1e10")
BEFORE = uuid.UUID("0b6b6a8c-6a0c-4b9e-8a0f-5c3b6d5a1f01")
AFTER = uuid.UUID("0b6b6a8c-6a0c-4b9e-8a0f-5c3b6d5a1f04")


def test_the_request_hash_is_the_sha256_of_the_documented_compact_json() -> None:
    expected = hashlib.sha256(
        b'{"siteId":"7b1f0c52-3d1e-4a46-9f43-0a5f2b6c1e10",'
        b'"beforeSceneId":"0b6b6a8c-6a0c-4b9e-8a0f-5c3b6d5a1f01",'
        b'"afterSceneId":"0b6b6a8c-6a0c-4b9e-8a0f-5c3b6d5a1f04"}'
    ).hexdigest()
    assert request_hash(SITE, BEFORE, AFTER) == expected
    assert len(expected) == 64


def test_key_order_whitespace_and_uuid_case_do_not_change_the_hash() -> None:
    plain = json.dumps(
        {"siteId": str(SITE), "beforeSceneId": str(BEFORE), "afterSceneId": str(AFTER)}
    )
    shuffled = (
        f'{{ "afterSceneId": "{str(AFTER).upper()}",\n'
        f' "siteId": "{str(SITE).upper()}", "beforeSceneId": "{str(BEFORE).upper()}" }}'
    )
    hashes = set()
    for text in (plain, shuffled):
        model, _ = validate_model(text.encode(), m.ComparisonCreate)
        hashes.add(request_hash(model.siteId, model.beforeSceneId, model.afterSceneId))
    assert len(hashes) == 1


def test_swapping_the_scenes_changes_the_hash() -> None:
    assert request_hash(SITE, BEFORE, AFTER) != request_hash(SITE, AFTER, BEFORE)


def test_initial_provenance_and_render_parameters_match_the_contract_schemas() -> None:
    from pathlib import Path

    descriptor = FakeProvider(
        Path(__file__).resolve().parents[3] / "fixtures" / "planet"
    ).descriptor
    provenance = m.Provenance.model_validate(initial_provenance(descriptor, "a", "b"))
    assert provenance.renderedAt is None
    assert [s.root for s in provenance.sourceItemIds] == ["a", "b"]
    assert provenance.mosaicking is None
    parameters = m.RenderParameters.model_validate(render_parameters(descriptor))
    assert (parameters.width, parameters.height) == (128, 128)


@pytest.mark.parametrize(
    ("mode", "attempt", "retry_after", "expected"),
    [
        ("fake", 1, None, 1.0),
        ("fake", 3, None, 1.0),
        ("fake", 1, 5, 5.0),
        ("live", 1, None, 5.0),
        ("live", 2, None, 10.0),
        ("live", 4, None, 40.0),
        ("live", 10, None, 120.0),
        ("live", 1, 90, 90.0),
    ],
)
def test_backoff_is_one_second_in_fake_mode_and_exponential_live(
    mode: str, attempt: int, retry_after: int | None, expected: float
) -> None:
    settings = Settings(planet_mode=mode)  # type: ignore[arg-type]
    assert backoff_seconds(settings, attempt, retry_after) == expected


def test_an_explicit_backoff_setting_overrides_the_mode_default() -> None:
    settings = Settings(planet_mode="live", worker_retry_backoff_seconds=0.25)
    assert backoff_seconds(settings, 3, None) == 0.25


def test_only_the_three_upstream_codes_are_retryable_and_messages_are_fixed() -> None:
    retryable = {"upstream_timeout", "upstream_rate_limited", "upstream_unavailable"}
    for code in (
        "upstream_denied",
        "upstream_rate_limited",
        "upstream_timeout",
        "upstream_unavailable",
        "no_imagery",
        "processing_failed",
        "artifact_failed",
        "internal_error",
    ):
        error = ProviderError(code)  # type: ignore[arg-type]
        assert error.retryable == (code in retryable)
        assert error.message == safe_message(code)
        assert len(error.message) <= 500
