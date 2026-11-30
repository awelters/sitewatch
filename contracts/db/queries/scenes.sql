-- Scene references remembered from searches. Identity is (provider, collection, item_id).
-- Cloud cover is numeric(5,2) and NULL when unknown (never 0).
--
-- Acquisition time and footprint are facts about the provider item and are NOT rewritten by a later
-- search, so a comparison that already references a scene never has its inputs change under it.
-- Cloud cover and provider metadata are refreshable. GeoJSON is emitted with 15 decimal digits
-- (the maximum), not PostGIS's default 9, so a valid small polygon is never rounded into an
-- invalid or degenerate ring on read.

-- Idempotent: a repeated search refreshes cloud cover, metadata and `last_seen_at` only.
-- name: UpsertSceneRef :one
INSERT INTO scene_refs (provider, collection, item_id, acquired_at, cloud_cover_percent, footprint, metadata)
VALUES ($1, $2, $3, $4, $5, ST_Multi(ST_GeomFromGeoJSON($6)), $7)
ON CONFLICT (provider, collection, item_id) DO UPDATE
SET cloud_cover_percent = EXCLUDED.cloud_cover_percent,
    metadata            = EXCLUDED.metadata,
    last_seen_at        = now()
RETURNING id, provider, collection, item_id, acquired_at, cloud_cover_percent,
          ST_AsGeoJSON(footprint, 15)::text AS footprint_geojson, metadata, first_seen_at, last_seen_at;

-- name: GetSceneRef :one
SELECT id, provider, collection, item_id, acquired_at, cloud_cover_percent,
       ST_AsGeoJSON(footprint, 15)::text AS footprint_geojson, metadata, first_seen_at, last_seen_at
FROM scene_refs
WHERE id = $1;

-- Eligibility for a comparison: the scene is known and its footprint intersects the site.
-- name: SceneRefIntersectsSite :one
SELECT EXISTS (
    SELECT 1
    FROM scene_refs s
    JOIN sites t ON ST_Intersects(s.footprint, t.geom)
    WHERE s.id = sqlc.arg(scene_id)::uuid AND t.id = sqlc.arg(site_id)::uuid
) AS intersects;

-- Scenes whose footprint intersects the site's geometry, oldest first (spatial predicate).
-- name: ListSceneRefsIntersectingSite :many
SELECT s.id, s.provider, s.collection, s.item_id, s.acquired_at, s.cloud_cover_percent,
       ST_AsGeoJSON(s.footprint, 15)::text AS footprint_geojson, s.metadata, s.first_seen_at, s.last_seen_at
FROM scene_refs s
JOIN sites t ON ST_Intersects(s.footprint, t.geom)
WHERE t.id = $1
ORDER BY s.acquired_at, s.id
LIMIT $2;
