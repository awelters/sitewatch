import asyncpg
import pytest

from sitewatch.errors import FieldIssue
from sitewatch.geometry import (
    bounding_box,
    geometry_issues,
    map_database_geometry_error,
    to_geojson_text,
)


def poly(ring: list[list[float]]) -> dict[str, object]:
    return {"type": "Polygon", "coordinates": [ring]}


def pointers(geometry: dict[str, object]) -> list[str]:
    return [issue.pointer for issue in geometry_issues(geometry)]


def test_a_closed_in_range_ring_has_no_issues() -> None:
    assert pointers(poly([[0, 0], [1, 0], [1, 1], [0, 0]])) == []


def test_an_unclosed_ring_points_at_the_ring() -> None:
    assert pointers(poly([[0, 0], [1, 0], [1, 1], [0, 1]])) == ["/geometry/coordinates/0"]


def test_pointers_into_a_multipolygon_name_the_polygon_and_the_ring() -> None:
    good = [[0, 0], [1, 0], [1, 1], [0, 0]]
    bad = [[0, 0], [1, 0], [1, 1], [0, 1]]
    geometry = {"type": "MultiPolygon", "coordinates": [[good], [good, bad]]}
    assert pointers(geometry) == ["/geometry/coordinates/1/1"]


@pytest.mark.parametrize(
    ("position", "ok"),
    [
        ([180, 0], True),
        ([-180, 0], True),
        ([0, 90], True),
        ([0, -90], True),
        ([180.0000001, 0], False),
        ([0, 90.0000001], False),
        ([float("inf"), 0], False),
        ([0, float("nan")], False),
    ],
)
def test_range_bounds_are_inclusive(position: list[float], ok: bool) -> None:
    found = pointers(poly([[0, 0], position, [0, 0.5], [0, 0]]))
    if ok:
        assert found == []
    else:
        assert "/geometry/coordinates/0/1" in found


def test_an_edge_of_exactly_180_degrees_is_allowed_but_more_is_not() -> None:
    exact = [[-90, 0], [90, 0], [90, 1], [-90, 0]]
    assert pointers(poly(exact)) == []
    over = [[-90.1, 0], [90, 0], [90, 1], [-90.1, 0]]
    assert pointers(poly(over)) == ["/geometry/coordinates/0"]


def test_an_antimeridian_crossing_ring_is_rejected() -> None:
    ring = [[179.5, 10], [-179.5, 10], [-179.5, 11], [179.5, 11], [179.5, 10]]
    assert pointers(poly(ring)) == ["/geometry/coordinates/0"]


def test_more_than_5000_positions_in_total_is_one_issue_at_the_geometry() -> None:
    thousand = [[0.0, 0.0] for _ in range(1000)]
    five = {"type": "MultiPolygon", "coordinates": [[thousand]] * 5}
    six = {"type": "MultiPolygon", "coordinates": [[thousand]] * 6}
    assert pointers(five) == []
    assert FieldIssue("/geometry", "6000 positions exceed the limit of 5000") in geometry_issues(
        six
    )


def test_geojson_text_is_compact_and_keeps_full_precision() -> None:
    text = to_geojson_text(
        poly(
            [
                [-93.305123456789, 44.947123456789],
                [1, 0],
                [1, 1],
                [-93.305123456789, 44.947123456789],
            ]
        )
    )
    assert " " not in text
    assert "-93.305123456789" in text


def test_non_finite_numbers_cannot_be_serialised() -> None:
    with pytest.raises(ValueError, match="not JSON compliant"):
        to_geojson_text(poly([[float("nan"), 0], [1, 0], [1, 1], [0, 0]]))


def test_bounding_box_covers_every_polygon() -> None:
    text = (
        '{"type":"MultiPolygon","coordinates":[[[[0,1],[2,1],[2,3],[0,1]]],'
        "[[[-5,-6],[-4,-6],[-4,-5],[-5,-6]]]]}"
    )
    assert bounding_box(text) == (-5, -6, 2, 3)


def _violation(constraint: str) -> asyncpg.CheckViolationError:
    error = asyncpg.CheckViolationError("check failed")
    error.constraint_name = constraint
    return error


@pytest.mark.parametrize("constraint", ["sites_geom_valid", "sites_geom_range", "sites_area_range"])
def test_geometry_check_violations_become_400s_pointing_at_the_geometry(constraint: str) -> None:
    mapped = map_database_geometry_error(_violation(constraint))
    assert mapped is not None
    assert mapped.status == 400
    assert [e.pointer for e in mapped.errors] == ["/geometry"]


def test_other_constraint_violations_are_not_mistaken_for_geometry_problems() -> None:
    assert map_database_geometry_error(_violation("sites_name_length")) is None
    assert map_database_geometry_error(asyncpg.UniqueViolationError("duplicate")) is None


def test_a_postgis_parse_error_is_a_geometry_problem() -> None:
    error = asyncpg.InternalServerError("invalid GeoJSON representation")
    mapped = map_database_geometry_error(error)
    assert mapped is not None
    assert mapped.errors[0].pointer == "/geometry"
