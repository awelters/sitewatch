-- Sites. Geometry crosses the query boundary as GeoJSON text; raw geometry columns are never
-- selected. PostGIS parses GeoJSON as EPSG:4326, so no ST_SetSRID is used (it would relabel
-- coordinates, not reproject them). `area_square_meters` is geodesic (geography), not planar, and the
-- table CHECKs it between 1 m2 and 10,000 km2, so the area rule has a single definition.
-- GeoJSON is emitted with 15 decimal digits (the maximum) so a valid small polygon is not rounded
-- into a degenerate ring on read.

-- name: CreateSite :one
INSERT INTO sites (name, description, geom)
VALUES ($1, $2, ST_Multi(ST_GeomFromGeoJSON($3)))
RETURNING id, name, description, ST_AsGeoJSON(geom, 15)::text AS geometry_geojson, area_square_meters, created_at;

-- name: GetSite :one
SELECT id, name, description, ST_AsGeoJSON(geom, 15)::text AS geometry_geojson, area_square_meters, created_at
FROM sites
WHERE id = $1;

-- First page, newest first with a stable (created_at, id) order.
-- name: ListSites :many
SELECT id, name, description, ST_AsGeoJSON(geom, 15)::text AS geometry_geojson, area_square_meters, created_at
FROM sites
ORDER BY created_at DESC, id DESC
LIMIT $1;

-- Keyset continuation after the last (created_at, id) of the previous page.
-- name: ListSitesAfter :many
SELECT id, name, description, ST_AsGeoJSON(geom, 15)::text AS geometry_geojson, area_square_meters, created_at
FROM sites
WHERE created_at < $1 OR (created_at = $1 AND id < $2)
ORDER BY created_at DESC, id DESC
LIMIT $3;

-- Sites whose geometry intersects the given GeoJSON geometry (uses the GiST index).
-- name: ListSitesIntersectingGeometry :many
SELECT id, name, description, ST_AsGeoJSON(geom, 15)::text AS geometry_geojson, area_square_meters, created_at
FROM sites
WHERE ST_Intersects(geom, ST_GeomFromGeoJSON($1))
ORDER BY created_at DESC, id DESC
LIMIT $2;
