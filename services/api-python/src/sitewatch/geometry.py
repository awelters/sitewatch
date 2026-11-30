"""API-layer geometry rules (the rules JSON Schema and the database CHECKs do not cover).

Structure (types, ring sizes, 2D positions) is validated by the generated models and validity,
coordinate range and area by database CHECKs, so each rule has one definition. This module owns:
ring closure, longitude/latitude range, the antimeridian edge rule and the total position cap.
"""

import json
import math
from typing import Any

import asyncpg

from sitewatch.errors import ApiError, FieldIssue, field_error, validation_failed

MAX_TOTAL_POSITIONS = 5000
MAX_EDGE_LONGITUDE_SPAN = 180.0

# Database CHECK constraints that mean "this geometry is not acceptable".
GEOMETRY_CONSTRAINTS = {
    "sites_geom_valid": "geometry is not valid (self-intersection or a hole outside its exterior)",
    "sites_geom_range": "coordinates are outside longitude -180..180 / latitude -90..90",
    "sites_area_range": "area must be between 1 square metre and 10,000 square kilometres",
}


def _rings(geometry: dict[str, Any]) -> list[tuple[list[str | int], list[list[float]]]]:
    base: list[str | int] = ["geometry", "coordinates"]
    coordinates = geometry["coordinates"]
    if geometry["type"] == "Polygon":
        return [([*base, r], ring) for r, ring in enumerate(coordinates)]
    return [
        ([*base, p, r], ring)
        for p, polygon in enumerate(coordinates)
        for r, ring in enumerate(polygon)
    ]


def _pointer(parts: list[str | int]) -> str:
    return "".join(f"/{part}" for part in parts)


def geometry_issues(geometry: dict[str, Any]) -> list[FieldIssue]:
    """Rule violations in a structurally valid Polygon/MultiPolygon document."""
    issues: list[FieldIssue] = []
    rings = _rings(geometry)
    total = sum(len(ring) for _, ring in rings)
    if total > MAX_TOTAL_POSITIONS:
        issues.append(
            FieldIssue("/geometry", f"{total} positions exceed the limit of {MAX_TOTAL_POSITIONS}")
        )
    for path, ring in rings:
        where = _pointer(path)
        if ring[0] != ring[-1]:
            issues.append(FieldIssue(where, "ring is not closed"))
        for i, (lon, lat) in enumerate(ring):
            if not (math.isfinite(lon) and math.isfinite(lat)):
                issues.append(FieldIssue(f"{where}/{i}", "coordinates must be finite numbers"))
                break
            if not (-180 <= lon <= 180 and -90 <= lat <= 90):
                issues.append(
                    FieldIssue(f"{where}/{i}", "longitude must be -180..180 and latitude -90..90")
                )
                break
        else:
            for a, b in zip(ring, ring[1:], strict=False):
                if abs(b[0] - a[0]) > MAX_EDGE_LONGITUDE_SPAN:
                    issues.append(
                        FieldIssue(
                            where,
                            "a ring edge spans more than 180 degrees of longitude "
                            "(antimeridian-crossing shapes are not supported)",
                        )
                    )
                    break
    return issues


def check_geometry(geometry: dict[str, Any]) -> None:
    issues = geometry_issues(geometry)
    if issues:
        raise validation_failed(*issues[:50])


def to_geojson_text(geometry: dict[str, Any]) -> str:
    return json.dumps(geometry, allow_nan=False, separators=(",", ":"))


def map_database_geometry_error(error: asyncpg.PostgresError) -> ApiError | None:
    """Maps a database rejection of the geometry to a 400, or None when it is something else."""
    if isinstance(error, asyncpg.CheckViolationError):
        message = GEOMETRY_CONSTRAINTS.get(error.constraint_name or "")
        return field_error("/geometry", message) if message else None
    if isinstance(error, asyncpg.DataError) or error.sqlstate == "XX000":
        text = str(error).lower()
        if any(word in text for word in ("geojson", "geometry", "polygon", "ring", "coordinate")):
            return field_error("/geometry", "geometry could not be parsed")
    return None


def bounding_box(geojson_text: str) -> tuple[float, float, float, float]:
    """(west, south, east, north) of a GeoJSON geometry returned by the database."""
    west = south = math.inf
    east = north = -math.inf

    def visit(node: Any) -> None:
        nonlocal west, south, east, north
        if node and isinstance(node[0], int | float):
            west, east = min(west, node[0]), max(east, node[0])
            south, north = min(south, node[1]), max(north, node[1])
        else:
            for child in node:
                visit(child)

    visit(json.loads(geojson_text)["coordinates"])
    return west, south, east, north
