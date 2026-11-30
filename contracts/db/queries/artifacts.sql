-- Artifact metadata; image bytes live outside the database.
--
-- Artifacts are written only by the current, unexpired lease holder of the comparison's running job
-- (`lease_token` and `now` arguments); otherwise no row is returned and nothing is written. They are read
-- only after the job has succeeded, so a partial or superseded result is never visible, and the
-- stable artifact id served to clients never changes after publication. `storage_key` is unique and
-- must be attempt-specific (for example include the job attempt) so a retry never overwrites the
-- bytes behind an id that was already exposed.

-- Retry-safe: a retried job overwrites the unpublished artifact for the same (comparison, role).
-- name: UpsertArtifact :one
INSERT INTO artifacts (comparison_id, role, storage_key, sha256, media_type, byte_size, width, height,
                       bound_west, bound_south, bound_east, bound_north, acquired_at)
SELECT sqlc.arg(comparison_id)::uuid, sqlc.arg(role)::text, sqlc.arg(storage_key)::text,
       sqlc.arg(sha256)::text, sqlc.arg(media_type)::text, sqlc.arg(byte_size)::integer,
       sqlc.arg(width)::integer, sqlc.arg(height)::integer, sqlc.arg(bound_west)::double precision,
       sqlc.arg(bound_south)::double precision, sqlc.arg(bound_east)::double precision,
       sqlc.arg(bound_north)::double precision, sqlc.arg(acquired_at)::timestamptz
WHERE EXISTS (
    SELECT 1 FROM jobs j
    WHERE j.comparison_id = sqlc.arg(comparison_id)::uuid AND j.state = 'running'
      AND j.lease_token = sqlc.arg(lease_token)::uuid AND j.lease_expires_at > sqlc.arg(now)::timestamptz
)
ON CONFLICT (comparison_id, role) DO UPDATE
SET storage_key = EXCLUDED.storage_key,
    sha256      = EXCLUDED.sha256,
    media_type  = EXCLUDED.media_type,
    byte_size   = EXCLUDED.byte_size,
    width       = EXCLUDED.width,
    height      = EXCLUDED.height,
    bound_west  = EXCLUDED.bound_west,
    bound_south = EXCLUDED.bound_south,
    bound_east  = EXCLUDED.bound_east,
    bound_north = EXCLUDED.bound_north,
    acquired_at = EXCLUDED.acquired_at
RETURNING id, comparison_id, role, storage_key, sha256, media_type, byte_size, width, height, crs,
          bound_west, bound_south, bound_east, bound_north, acquired_at, created_at;

-- Only artifacts of a succeeded job are visible.
-- name: GetArtifact :one
SELECT a.id, a.comparison_id, a.role, a.storage_key, a.sha256, a.media_type, a.byte_size, a.width,
       a.height, a.crs, a.bound_west, a.bound_south, a.bound_east, a.bound_north, a.acquired_at,
       a.created_at
FROM artifacts a
JOIN jobs j ON j.comparison_id = a.comparison_id AND j.state = 'succeeded'
WHERE a.id = $1;

-- `before` first, then `after`. Empty until the job has succeeded.
-- name: ListArtifactsForComparison :many
SELECT a.id, a.comparison_id, a.role, a.storage_key, a.sha256, a.media_type, a.byte_size, a.width,
       a.height, a.crs, a.bound_west, a.bound_south, a.bound_east, a.bound_north, a.acquired_at,
       a.created_at
FROM artifacts a
JOIN jobs j ON j.comparison_id = a.comparison_id AND j.state = 'succeeded'
WHERE a.comparison_id = $1
ORDER BY a.role DESC;

-- Every storage key the database references, for orphan sweeping: a file in the artifact store whose
-- key is not returned here (and is older than a grace period) was left by a crashed attempt.
-- name: ListArtifactStorageKeys :many
SELECT storage_key
FROM artifacts
ORDER BY storage_key;
