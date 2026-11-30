"""Opaque pagination cursors bound to the query they continue."""

import base64
import binascii
import hashlib
import json
import uuid
from collections.abc import Sequence
from datetime import UTC, datetime
from typing import Any

MAX_CURSOR_LENGTH = 512


class InvalidCursor(ValueError):
    pass


def _fingerprint(kind: str, binding: str) -> str:
    return hashlib.sha256(f"{kind}\0{binding}".encode()).hexdigest()[:16]


def encode_cursor(kind: str, binding: str, position: Sequence[str | int]) -> str:
    payload = json.dumps(
        {"k": kind, "b": _fingerprint(kind, binding), "p": list(position)},
        separators=(",", ":"),
    )
    token = base64.urlsafe_b64encode(payload.encode()).decode().rstrip("=")
    if len(token) > MAX_CURSOR_LENGTH:
        raise ValueError("cursor too long")
    return token


def decode_cursor(token: str, kind: str, binding: str) -> list[Any]:
    """Returns the position, or raises InvalidCursor for garbage and for another query's cursor."""
    try:
        padded = token + "=" * (-len(token) % 4)
        data = json.loads(base64.b64decode(padded, altchars=b"-_", validate=True))
    except (ValueError, binascii.Error):
        raise InvalidCursor("not a cursor issued by this API") from None
    if (
        not isinstance(data, dict)
        or data.get("k") != kind
        or data.get("b") != _fingerprint(kind, binding)
        or not isinstance(data.get("p"), list)
    ):
        raise InvalidCursor("cursor does not belong to this request")
    position: list[Any] = data["p"]
    return position


def encode_time_id(kind: str, binding: str, when: datetime, ident: uuid.UUID) -> str:
    return encode_cursor(kind, binding, [when.astimezone(UTC).isoformat(), str(ident)])


def decode_time_id(token: str, kind: str, binding: str) -> tuple[datetime, uuid.UUID]:
    position = decode_cursor(token, kind, binding)
    try:
        if len(position) != 2 or not all(isinstance(p, str) for p in position):
            raise ValueError
        when = datetime.fromisoformat(position[0])
        if when.tzinfo is None:
            raise ValueError
        return when, uuid.UUID(position[1])
    except ValueError:
        raise InvalidCursor("malformed cursor position") from None


def encode_seq(binding: str, seq: int) -> str:
    return encode_cursor("reviews", binding, [seq])


def decode_seq(token: str, binding: str) -> int:
    position = decode_cursor(token, "reviews", binding)
    if len(position) != 1 or type(position[0]) is not int or position[0] < 1:
        raise InvalidCursor("malformed cursor position")
    return position[0]
