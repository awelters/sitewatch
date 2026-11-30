import json
from typing import Any

import pytest
from starlette.datastructures import Headers, QueryParams

from sitewatch.errors import ApiError
from sitewatch.generated import api_models as m
from sitewatch.validation import (
    check_scene_search_document,
    clean_text,
    json_pointer,
    parse_cursor_param,
    parse_idempotency_key,
    parse_json_object,
    parse_limit,
    parse_uuid_param,
    request_id_from,
    validate_model,
)

SQUARE = [[0, 0], [1, 0], [1, 1], [0, 0]]


def body(**override: Any) -> bytes:
    document: dict[str, Any] = {
        "name": "n",
        "geometry": {"type": "Polygon", "coordinates": [SQUARE]},
    }
    document.update(override)
    return json.dumps({k: v for k, v in document.items() if v is not ...}).encode()


def pointers(raw: bytes, model: type[Any] = m.SiteCreate) -> list[str]:
    with pytest.raises(ApiError) as caught:
        validate_model(raw, model)
    assert caught.value.status == 400
    return [issue.pointer for issue in caught.value.errors]


def test_a_valid_body_returns_the_model_and_the_raw_document() -> None:
    model, document = validate_model(body(), m.SiteCreate)
    assert model.name == "n"
    assert document["geometry"]["type"] == "Polygon"


@pytest.mark.parametrize(
    ("raw", "expected"),
    [
        (body(name=...), ["/name"]),
        (body(name=""), ["/name"]),
        (body(name="x" * 121), ["/name"]),
        (body(name=None), ["/name"]),
        (body(name=5), ["/name"]),
        (body(description="d" * 1001), ["/description"]),
        (body(owner="y"), ["/owner"]),
        (body(geometry=...), ["/geometry"]),
        (body(geometry={"type": "Point", "coordinates": [0, 0]}), ["/geometry"]),
        (body(geometry=None), ["/geometry"]),
    ],
)
def test_site_body_errors_carry_json_pointers(raw: bytes, expected: list[str]) -> None:
    assert pointers(raw) == expected


def test_union_tags_do_not_leak_into_geometry_pointers() -> None:
    three_d = {"type": "Polygon", "coordinates": [[[0, 0, 5], [1, 0, 5], [1, 1, 5], [0, 0, 5]]]}
    found = pointers(body(geometry=three_d))
    assert found
    assert all(p.startswith("/geometry/coordinates/0/") for p in found)
    assert not any("Polygon" in p for p in found)


def test_a_coordinate_string_is_not_coerced() -> None:
    ring = [["0", 0], [1, 0], [1, 1], ["0", 0]]
    assert pointers(body(geometry={"type": "Polygon", "coordinates": [ring]}))


@pytest.mark.parametrize("limit", ['"20"', "20.0", "true", "1e1"])
def test_integers_are_not_coerced(limit: str) -> None:
    raw = f'{{"startTime":"2022-05-01T00:00:00Z","endTime":"2022-05-02T00:00:00Z","limit":{limit}}}'
    assert pointers(raw.encode(), m.SceneSearchRequest) == ["/limit"]


@pytest.mark.parametrize(
    "value", ["2022-05-01T00:00:00", "2022-05-01", "1651363200", "null", '"soon"']
)
def test_times_need_a_zone_and_must_be_strings(value: str) -> None:
    quoted = value if value.startswith('"') or value in {"1651363200", "null"} else f'"{value}"'
    raw = f'{{"startTime":{quoted},"endTime":"2022-05-02T00:00:00Z"}}'
    assert pointers(raw.encode(), m.SceneSearchRequest) == ["/startTime"]


def test_offsets_are_accepted_and_the_instant_is_preserved() -> None:
    raw = b'{"startTime":"2022-05-01T02:00:00+02:00","endTime":"2022-05-02T00:00:00Z"}'
    model, _ = validate_model(raw, m.SceneSearchRequest)
    assert model.startTime.utcoffset() is not None
    assert model.startTime.isoformat().startswith("2022-05-01T02:00:00")


@pytest.mark.parametrize(
    "raw",
    [b"", b"   ", b"{", b"[]", b'"text"', b"null", b"\xff\xfe", b'{"a": NaN}', b'{"a": Infinity}'],
)
def test_malformed_or_non_object_bodies_are_400_without_pointers(raw: bytes) -> None:
    with pytest.raises(ApiError) as caught:
        parse_json_object(raw)
    assert caught.value.status == 400
    assert caught.value.errors == []


def test_deeply_nested_json_is_a_400_not_a_crash() -> None:
    with pytest.raises(ApiError):
        parse_json_object(b"[" * 200_000 + b"]" * 200_000)


def test_pointers_are_escaped_per_rfc_6901() -> None:
    assert json_pointer(["a/b", "c~d", 0]) == "/a~1b/c~0d/0"


@pytest.mark.parametrize(
    ("query", "expected"),
    [("", 25), ("limit=1", 1), ("limit=100", 100)],
)
def test_limit_accepts_one_to_one_hundred(query: str, expected: int) -> None:
    assert parse_limit(QueryParams(query)) == expected


@pytest.mark.parametrize(
    "query",
    ["limit=0", "limit=101", "limit=abc", "limit=", "limit=-1", "limit=1.5", "limit=1&limit=2"],
)
def test_bad_limits_point_at_limit(query: str) -> None:
    with pytest.raises(ApiError) as caught:
        parse_limit(QueryParams(query))
    assert [e.pointer for e in caught.value.errors] == ["limit"]


def test_cursor_length_is_bounded() -> None:
    assert parse_cursor_param(QueryParams("")) is None
    assert parse_cursor_param(QueryParams("cursor=abc")) == "abc"
    for bad in ("cursor=", f"cursor={'a' * 513}", "cursor=a&cursor=b"):
        with pytest.raises(ApiError):
            parse_cursor_param(QueryParams(bad))


def _headers(*values: str) -> Headers:
    return Headers(raw=[(b"idempotency-key", v.encode()) for v in values])


def test_the_idempotency_key_must_be_present_once_and_well_formed() -> None:
    assert parse_idempotency_key(_headers("key-0000001")) == "key-0000001"
    assert parse_idempotency_key(_headers("A.b_c~d-12345678")) == "A.b_c~d-12345678"
    for bad in (
        [],
        ["short"],
        ["has a space 1"],
        ["k" * 129],
        ["key-0000001", "key-0000002"],
        ["bad/key/1"],
    ):
        with pytest.raises(ApiError) as caught:
            parse_idempotency_key(_headers(*bad))
        assert [e.pointer for e in caught.value.errors] == ["Idempotency-Key"]


def test_uuid_path_parameters_accept_any_case_only() -> None:
    upper = "7B1F0C52-3D1E-4A46-9F43-0A5F2B6C1E10"
    assert str(parse_uuid_param(upper, "siteId")) == upper.lower()
    for bad in (
        "nope",
        "7b1f0c523d1e4a469f430a5f2b6c1e10",
        "{7b1f0c52-3d1e-4a46-9f43-0a5f2b6c1e10}",
    ):
        with pytest.raises(ApiError) as caught:
            parse_uuid_param(bad, "siteId")
        assert [e.pointer for e in caught.value.errors] == ["siteId"]


@pytest.mark.parametrize(
    ("value", "valid"),
    [
        ("abcdefgh", True),
        ("req-1.2_3-ABCD", True),
        ("short", False),
        ("x" * 129, False),
        ("has space1", False),
    ],
)
def test_request_ids_are_echoed_only_when_valid(value: str, valid: bool) -> None:
    headers = Headers(raw=[(b"x-request-id", value.encode())])
    assert request_id_from(headers) == (value if valid else None)


def test_two_request_id_headers_are_ignored() -> None:
    headers = Headers(raw=[(b"x-request-id", b"abcdefgh"), (b"x-request-id", b"ijklmnop")])
    assert request_id_from(headers) is None


def test_text_that_postgresql_cannot_store_is_a_400() -> None:
    assert clean_text(None, "/name") is None
    assert clean_text("ok ✓", "/name") == "ok ✓"
    for bad in ("a\x00b", "lone \ud800 surrogate"):
        with pytest.raises(ApiError) as caught:
            clean_text(bad, "/name")
        assert [e.pointer for e in caught.value.errors] == ["/name"]


@pytest.mark.parametrize(
    ("document", "pointer"),
    [
        (
            {"startTime": "2022-05-01T00:00:00Z", "endTime": "2022-05-02T00:00:00Z", "limit": None},
            "/limit",
        ),
        (
            {"startTime": "2022-05-01T00:00:00+0200", "endTime": "2022-05-02T00:00:00Z"},
            "/startTime",
        ),
        ({"startTime": "2022-05-01T00:00:00Z", "endTime": "2022-05-02 00:00:00Z"}, "/endTime"),
    ],
)
def test_scene_search_rejects_what_the_model_is_too_lax_for(
    document: dict[str, Any], pointer: str
) -> None:
    with pytest.raises(ApiError) as caught:
        check_scene_search_document(document)
    assert [e.pointer for e in caught.value.errors] == [pointer]


def test_scene_search_accepts_rfc3339_variants() -> None:
    check_scene_search_document(
        {"startTime": "2022-05-01t00:00:00z", "endTime": "2022-05-02T00:00:00.5+02:00", "limit": 3}
    )
