-- +goose Up
-- Hardening found by a contract review, applied on top of 00002 so the upgrade path stays tested.
--
--   * jobs get a per-claim fencing token; attempts are bounded; failure columns are all-or-nothing.
--   * sites get a database-enforced area range, so the 10,000 km2 limit has one definition (PostGIS
--     geography area) instead of two float computations in two backends.
--   * comparisons constrain the idempotency key to the same character set the API allows.
--   * reviews get an explicit sequence so history can be paged and ordering is not wall-clock based.
--
-- Rows that violate a new constraint make this migration fail loudly rather than be rewritten.

ALTER TABLE jobs
    ADD COLUMN lease_token uuid;

UPDATE jobs SET lease_token = gen_random_uuid() WHERE lease_owner IS NOT NULL;

ALTER TABLE jobs
    ADD CONSTRAINT jobs_lease_token_with_lease CHECK ((lease_owner IS NULL) = (lease_token IS NULL)),
    ADD CONSTRAINT jobs_attempts_bounded CHECK (attempts <= max_attempts),
    DROP CONSTRAINT jobs_failure_only_when_failed,
    ADD CONSTRAINT jobs_failure_all_or_nothing CHECK (
        (state = 'failed'
            AND failure_code IS NOT NULL AND failure_message IS NOT NULL AND failure_retryable IS NOT NULL)
        OR (state <> 'failed'
            AND failure_code IS NULL AND failure_message IS NULL AND failure_retryable IS NULL)
    );

ALTER TABLE sites
    ADD CONSTRAINT sites_area_range CHECK (area_square_meters BETWEEN 1 AND 10000000000);

ALTER TABLE comparisons
    ADD CONSTRAINT comparisons_idempotency_key_format CHECK (idempotency_key ~ '^[A-Za-z0-9._~-]+$');

-- Reviews: backfill the sequence in (created_at, id) order. The append-only trigger is disabled only
-- for this one backfill and re-enabled before the migration ends.
ALTER TABLE reviews ADD COLUMN seq bigint;
ALTER TABLE reviews DISABLE TRIGGER reviews_append_only;
UPDATE reviews r
SET seq = ordered.rn
FROM (SELECT id, row_number() OVER (ORDER BY created_at, id) AS rn FROM reviews) AS ordered
WHERE r.id = ordered.id;
ALTER TABLE reviews ENABLE TRIGGER reviews_append_only;

CREATE SEQUENCE reviews_seq_seq AS bigint;
SELECT setval('reviews_seq_seq', COALESCE((SELECT max(seq) FROM reviews), 0) + 1, false);
ALTER TABLE reviews
    ALTER COLUMN seq SET DEFAULT nextval('reviews_seq_seq'),
    ALTER COLUMN seq SET NOT NULL,
    ADD CONSTRAINT reviews_seq_unique UNIQUE (seq);
ALTER SEQUENCE reviews_seq_seq OWNED BY reviews.seq;

DROP INDEX reviews_comparison_idx;
CREATE INDEX reviews_comparison_seq_idx ON reviews (comparison_id, seq DESC);

-- +goose Down
-- Reverts only what this migration added. Data in the new columns is lost by design (lease tokens
-- and the review sequence are derivable); rows themselves are kept.
DROP INDEX reviews_comparison_seq_idx;
ALTER TABLE reviews DROP COLUMN seq;
CREATE INDEX reviews_comparison_idx ON reviews (comparison_id, created_at, id);

ALTER TABLE comparisons DROP CONSTRAINT comparisons_idempotency_key_format;
ALTER TABLE sites DROP CONSTRAINT sites_area_range;

ALTER TABLE jobs
    DROP CONSTRAINT jobs_failure_all_or_nothing,
    DROP CONSTRAINT jobs_attempts_bounded,
    DROP CONSTRAINT jobs_lease_token_with_lease,
    DROP COLUMN lease_token,
    ADD CONSTRAINT jobs_failure_only_when_failed CHECK (
        (state = 'failed') = (failure_code IS NOT NULL AND failure_message IS NOT NULL AND failure_retryable IS NOT NULL)
    );
