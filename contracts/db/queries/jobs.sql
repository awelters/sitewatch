-- Worker/job queries. Every time is passed in ($1 = now) so behavior is deterministic and testable.
--
-- Delivery is at-least-once: a job whose lease expires is claimed again. Every claim gets a fresh
-- `lease_token`. A worker may extend, complete, retry or fail a job, and may write its artifacts and
-- provenance, only while it still holds the CURRENT token and the lease has not expired. A stale or
-- expired worker affects 0 rows (or gets no row back), even if it reuses the same owner label.

-- name: ClaimNextJob :one
UPDATE jobs
SET state            = 'running',
    attempts         = attempts + 1,
    lease_owner      = $2,
    lease_token      = gen_random_uuid(),
    lease_expires_at = $3,
    started_at       = COALESCE(started_at, $1),
    updated_at       = $1
WHERE id = (
    SELECT id
    FROM jobs
    WHERE (state = 'queued' AND run_after <= $1)
       OR (state = 'running' AND lease_expires_at <= $1 AND attempts < max_attempts)
    ORDER BY run_after, created_at, id
    FOR UPDATE SKIP LOCKED
    LIMIT 1
)
RETURNING id, comparison_id, state, attempts, max_attempts, lease_owner, lease_token, lease_expires_at;

-- Extends the lease while the holder is still working.
-- name: ExtendJobLease :execrows
UPDATE jobs
SET lease_expires_at = $3, updated_at = $1
WHERE id = $2 AND state = 'running' AND lease_token = $4 AND lease_expires_at > $1;

-- Succeeds only when the result was fully published: provenance has a render time and both
-- artifacts exist. Together with the fenced writes (UpsertArtifact, UpdateComparisonProvenance)
-- this makes publication all-or-nothing when run in one transaction.
-- name: CompleteJobSucceeded :execrows
UPDATE jobs
SET updated_at       = $1,
    state            = 'succeeded',
    lease_owner      = NULL,
    lease_token      = NULL,
    lease_expires_at = NULL,
    finished_at      = $1
FROM comparisons c
WHERE jobs.id = $2 AND jobs.state = 'running' AND jobs.lease_token = $3 AND jobs.lease_expires_at > $1
  AND c.id = jobs.comparison_id
  AND c.provenance ->> 'renderedAt' IS NOT NULL
  AND (SELECT count(DISTINCT a.role) FROM artifacts a WHERE a.comparison_id = jobs.comparison_id) = 2;

-- Returns the job to the queue for a later attempt (bounded by max_attempts).
-- name: ScheduleJobRetry :execrows
UPDATE jobs
SET state            = 'queued',
    lease_owner      = NULL,
    lease_token      = NULL,
    lease_expires_at = NULL,
    run_after        = $3,
    updated_at       = $1
WHERE id = $2 AND state = 'running' AND lease_token = $4 AND lease_expires_at > $1
  AND attempts < max_attempts;

-- name: FailJob :execrows
UPDATE jobs
SET updated_at        = $1,
    state             = 'failed',
    lease_owner       = NULL,
    lease_token       = NULL,
    lease_expires_at  = NULL,
    failure_code      = $3,
    failure_message   = $4,
    failure_retryable = $5,
    finished_at       = $1
WHERE id = $2 AND state = 'running' AND lease_token = $6 AND lease_expires_at > $1;

-- A lease that expired on the final attempt will never be claimed again; fail it explicitly.
-- name: FailExpiredExhaustedJobs :execrows
UPDATE jobs
SET updated_at        = $1,
    state             = 'failed',
    lease_owner       = NULL,
    lease_token       = NULL,
    lease_expires_at  = NULL,
    failure_code      = 'internal_error',
    failure_message   = 'The worker stopped responding on the final attempt.',
    failure_retryable = true,
    finished_at       = $1
WHERE state = 'running' AND lease_expires_at <= $1 AND attempts >= max_attempts;

-- The caller supplies `run_after` (its own clock, the same one claims use), so clock skew between an
-- API host and the database cannot delay or advance a job's first claim.
-- name: CreateJob :one
INSERT INTO jobs (comparison_id, max_attempts, run_after)
VALUES (sqlc.arg(comparison_id)::uuid, sqlc.arg(max_attempts)::integer, sqlc.arg(run_after)::timestamptz)
RETURNING id, comparison_id, state, attempts, max_attempts, run_after, created_at, updated_at;

-- name: GetJob :one
SELECT j.id, j.comparison_id, j.state, j.attempts, j.max_attempts, j.run_after, j.created_at,
       j.updated_at, j.started_at, j.finished_at, j.failure_code, j.failure_message, j.failure_retryable
FROM jobs j
WHERE j.id = $1;
