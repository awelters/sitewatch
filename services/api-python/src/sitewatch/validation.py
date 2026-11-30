"""Request parsing: bodies, path/query/header parameters, pointers into the body."""

import json
import re
import uuid
from typing import Any

from pydantic import BaseModel, ValidationError
from starlette.datastructures import Headers, QueryParams
from starlette.requests import Request

from sitewatch.errors import FieldIssue, field_error, validation_failed

MAX_BODY_BYTES = 1024 * 1024
# Bytes read and discarded after the cap so the client can finish sending and read the error.
_DRAIN_LIMIT = 16 * 1024 * 1024
_UUID_RE = re.compile(
    r"^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$"
)
_INT_RE = re.compile(r"^[0-9]{1,9}$")
_IDEMPOTENCY_KEY_RE = re.compile(r"^[A-Za-z0-9._~-]{8,128}$")
_REQUEST_ID_RE = re.compile(r"^[A-Za-z0-9._-]{8,128}$")
# The union tag that pydantic inserts into error locations is not part of the JSON document.
_UNION_TAGS = {"Polygon", "MultiPolygon"}


def valid_request_id(value: str) -> bool:
    return bool(_REQUEST_ID_RE.fullmatch(value))


def json_pointer(parts: list[str | int]) -> str:
    return "".join("/" + str(p).replace("~", "~0").replace("/", "~1") for p in parts)


def _loc_to_parts(loc: tuple[int | str, ...]) -> list[str | int]:
    parts = list(loc)
    if len(parts) >= 2 and parts[0] == "geometry" and parts[1] in _UNION_TAGS:
        del parts[1]
    return parts


async def read_body(request: Request) -> bytes:
    declared = request.headers.get("content-length")
    if declared is not None and declared.isdecimal() and int(declared) > MAX_BODY_BYTES:
        await _drain(request, 0)
        raise validation_failed(detail="The request body is larger than 1 MiB.")
    chunks: list[bytes] = []
    size = 0
    async for chunk in request.stream():
        size += len(chunk)
        if size > MAX_BODY_BYTES:
            await _drain(request, size)
            raise validation_failed(detail="The request body is larger than 1 MiB.")
        chunks.append(chunk)
    return b"".join(chunks)


async def _drain(request: Request, seen: int) -> None:
    total = seen
    async for chunk in request.stream():
        total += len(chunk)
        if total > _DRAIN_LIMIT:
            break


def _reject_constant(name: str) -> Any:
    raise ValueError(f"{name} is not valid JSON")


def parse_json_object(raw: bytes) -> dict[str, Any]:
    if not raw.strip():
        raise validation_failed(detail="The request body is empty.")
    try:
        document = json.loads(raw.decode("utf-8"), parse_constant=_reject_constant)
    except (ValueError, RecursionError):
        raise validation_failed(detail="The request body is not valid JSON.") from None
    if not isinstance(document, dict):
        raise validation_failed(detail="The request body must be a JSON object.")
    return document


def validate_model[T: BaseModel](raw: bytes, model: type[T]) -> tuple[T, dict[str, Any]]:
    """Strict validation against the generated model; returns the model and the raw document."""
    document = parse_json_object(raw)
    try:
        # Strict JSON mode: strings stay strings (no number-to-datetime coercion), no "20" integers.
        return model.model_validate_json(raw, strict=True), document
    except ValidationError as err:
        seen: set[str] = set()
        issues: list[FieldIssue] = []
        for item in err.errors():
            pointer = json_pointer(_loc_to_parts(item["loc"]))
            if not pointer or pointer in seen:
                continue
            seen.add(pointer)
            issues.append(FieldIssue(pointer, str(item["msg"])[:500]))
        # An error about the whole document (for example a lone surrogate in a JSON string) has
        # no location to point at.
        raise validation_failed(
            *issues, detail=None if issues else "The request body is invalid."
        ) from None


_RFC3339_RE = re.compile(
    r"^[0-9]{4}-[0-9]{2}-[0-9]{2}[Tt][0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]+)?([Zz]|[+-][0-9]{2}:[0-9]{2})$"
)


def check_scene_search_document(document: dict[str, Any]) -> None:
    """Rules the generated model is too lax for: strict RFC 3339 instants (ISO 8601 variants such
    as `+0200` or a space separator are rejected) and `limit: null`, which is not "omitted"."""
    if "limit" in document and document["limit"] is None:
        raise field_error("/limit", "limit must be an integer from 1 to 50 when present")
    for name in ("startTime", "endTime"):
        value = document.get(name)
        if isinstance(value, str) and not _RFC3339_RE.fullmatch(value):
            raise field_error(f"/{name}", f"{name} must be an RFC 3339 date-time")


def parse_uuid_param(value: str, name: str) -> uuid.UUID:
    if not _UUID_RE.fullmatch(value):
        raise field_error(name, f"{name} must be a UUID")
    return uuid.UUID(value)


def parse_limit(query: QueryParams, default: int = 25, maximum: int = 100) -> int:
    values = query.getlist("limit")
    if not values:
        return default
    if len(values) != 1 or not _INT_RE.fullmatch(values[0]) or not 1 <= int(values[0]) <= maximum:
        raise field_error("limit", f"limit must be an integer from 1 to {maximum}")
    return int(values[0])


def parse_cursor_param(query: QueryParams) -> str | None:
    values = query.getlist("cursor")
    if not values:
        return None
    if len(values) != 1 or not 1 <= len(values[0]) <= 512:
        raise field_error("cursor", "cursor must be 1 to 512 characters")
    return values[0]


def parse_idempotency_key(headers: Headers) -> str:
    values = headers.getlist("idempotency-key")
    if len(values) != 1:
        message = (
            "Idempotency-Key is required" if not values else "Idempotency-Key must be sent once"
        )
        raise field_error("Idempotency-Key", message)
    if not _IDEMPOTENCY_KEY_RE.fullmatch(values[0]):
        raise field_error(
            "Idempotency-Key", "Idempotency-Key must be 8-128 characters of A-Z a-z 0-9 . _ ~ -"
        )
    return values[0]


def clean_text(value: str | None, pointer: str) -> str | None:
    """PostgreSQL text cannot hold NUL, and lone surrogates cannot be encoded as UTF-8."""
    if value is None:
        return None
    if "\x00" in value:
        raise field_error(pointer, "text must not contain NUL characters")
    try:
        value.encode("utf-8")
    except UnicodeEncodeError:
        raise field_error(pointer, "text must be valid Unicode") from None
    return value


def request_id_from(headers: Headers) -> str | None:
    values = headers.getlist("x-request-id")
    return values[0] if len(values) == 1 and valid_request_id(values[0]) else None
