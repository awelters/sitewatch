import base64
import json
import uuid
from datetime import UTC, datetime

import pytest

from sitewatch.cursors import (
    InvalidCursor,
    decode_seq,
    decode_time_id,
    encode_cursor,
    encode_seq,
    encode_time_id,
)

WHEN = datetime(2026, 11, 25, 16, 0, 0, 123456, tzinfo=UTC)
IDENT = uuid.UUID("7b1f0c52-3d1e-4a46-9f43-0a5f2b6c1e10")


def test_a_time_and_id_cursor_round_trips_with_microseconds() -> None:
    token = encode_time_id("sites", "", WHEN, IDENT)
    assert decode_time_id(token, "sites", "") == (WHEN, IDENT)
    assert "=" not in token  # url-safe and unpadded


def test_a_review_cursor_round_trips() -> None:
    assert decode_seq(encode_seq("cmp", 42), "cmp") == 42


def test_a_cursor_is_bound_to_its_binding_and_kind() -> None:
    token = encode_time_id("scene-search", "site-a", WHEN, IDENT)
    with pytest.raises(InvalidCursor):
        decode_time_id(token, "scene-search", "site-b")
    with pytest.raises(InvalidCursor):
        decode_time_id(token, "sites", "site-a")


@pytest.mark.parametrize("garbage", ["garbage", "not-a-real-cursor", "!!!", "e30", "W10"])
def test_garbage_is_rejected(garbage: str) -> None:
    with pytest.raises(InvalidCursor):
        decode_time_id(garbage, "sites", "")


def _forged(kind: str, binding: str, position: object) -> str:
    good = encode_cursor(kind, binding, [1])
    document = json.loads(base64.urlsafe_b64decode(good + "=" * (-len(good) % 4)))
    document["p"] = position
    return base64.urlsafe_b64encode(json.dumps(document).encode()).decode().rstrip("=")


@pytest.mark.parametrize(
    "position",
    [
        [],
        ["2026-11-25T16:00:00"],
        [1, 2],
        ["not a time", str(IDENT)],
        ["2026-11-25T16:00:00Z", "x"],
    ],
)
def test_a_forged_position_is_rejected_not_trusted(position: object) -> None:
    with pytest.raises(InvalidCursor):
        decode_time_id(_forged("sites", "", position), "sites", "")


@pytest.mark.parametrize("position", [[0], [-3], [True], ["7"], [1, 2]])
def test_a_forged_review_position_is_rejected(position: object) -> None:
    with pytest.raises(InvalidCursor):
        decode_seq(_forged("reviews", "cmp", position), "cmp")
