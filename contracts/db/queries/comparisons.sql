-- Comparisons and their one-to-one jobs. Handwritten service code runs CreateComparison and
-- CreateJob in a single transaction.
--
-- Idempotency protocol (key scope is global to the deployment; there is no per-user scope):
--   1. BEGIN; CreateComparison. A new key inserts one row and returns it, and the service then runs
--      CreateJob in the same transaction and COMMITs.
--   2. A key that already exists (committed, or being committed by a concurrent request) inserts
--      nothing and returns no row; a concurrent insert of the same key waits for the other
--      transaction to finish first. The service ROLLBACKs (nothing was written) and runs
--      GetComparisonByIdempotencyKey, then compares request_hash: equal means replay (return the
--      existing work), different means a 409 idempotency_conflict.
-- request_hash is the lowercase-hex SHA-256 of the canonical request (see contracts/README.md).

-- name: CreateComparison :one
INSERT INTO comparisons (site_id, before_scene_id, after_scene_id, idempotency_key, request_hash,
                         data_mode, render_parameters, provenance)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
ON CONFLICT (idempotency_key) DO NOTHING
RETURNING id, site_id, before_scene_id, after_scene_id, idempotency_key, request_hash, data_mode,
          render_parameters, provenance, created_at;

-- name: GetComparison :one
SELECT c.id, c.site_id, c.before_scene_id, c.after_scene_id, c.data_mode, c.render_parameters,
       c.provenance, c.created_at, j.id AS job_id
FROM comparisons c
JOIN jobs j ON j.comparison_id = c.id
WHERE c.id = $1;

-- Replay detection: same key and request_hash returns existing work; a different hash is a conflict.
-- name: GetComparisonByIdempotencyKey :one
SELECT c.id AS comparison_id, c.request_hash, j.id AS job_id, j.state
FROM comparisons c
JOIN jobs j ON j.comparison_id = c.id
WHERE c.idempotency_key = $1;

-- name: ListRecentComparisonsForSite :many
SELECT c.id, c.site_id, j.id AS job_id, c.data_mode,
       b.acquired_at AS before_acquired_at, a.acquired_at AS after_acquired_at, c.created_at
FROM comparisons c
JOIN jobs j ON j.comparison_id = c.id
JOIN scene_refs b ON b.id = c.before_scene_id
JOIN scene_refs a ON a.id = c.after_scene_id
WHERE c.site_id = $1
ORDER BY c.created_at DESC, c.id DESC
LIMIT $2;

-- Records the actual sources and render time. Fenced: only the CURRENT, unexpired lease holder of the
-- comparison's running job may write; anyone else affects 0 rows.
-- name: UpdateComparisonProvenance :execrows
UPDATE comparisons c
SET provenance = sqlc.arg(provenance)::jsonb
WHERE c.id = sqlc.arg(comparison_id)::uuid
  AND EXISTS (
      SELECT 1 FROM jobs j
      WHERE j.comparison_id = c.id AND j.state = 'running'
        AND j.lease_token = sqlc.arg(lease_token)::uuid AND j.lease_expires_at > sqlc.arg(now)::timestamptz
  );
