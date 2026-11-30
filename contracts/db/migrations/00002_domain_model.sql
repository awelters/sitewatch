-- +goose Up
-- Adds the rest of the domain model and upgrades existing `sites` rows in place:
--   * sites.description (nullable) is added; existing rows get NULL.
--   * sites.area_square_meters is a generated column, so existing rows are backfilled by PostgreSQL.

ALTER TABLE sites
    ADD COLUMN description text,
    ADD COLUMN area_square_meters double precision NOT NULL GENERATED ALWAYS AS (ST_Area(geom::geography)) STORED,
    ADD CONSTRAINT sites_description_length CHECK (description IS NULL OR char_length(description) <= 1000);

CREATE TABLE scene_refs (
    id                  uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    provider            text NOT NULL,
    collection          text NOT NULL,
    item_id             text NOT NULL,
    acquired_at         timestamptz NOT NULL,
    -- NULL means the provider gave no value; it is never coerced to 0.
    cloud_cover_percent numeric(5, 2),
    footprint           geometry(MultiPolygon, 4326) NOT NULL,
    -- Variable provider metadata only; stable fields are modeled as columns.
    metadata            jsonb NOT NULL DEFAULT '{}'::jsonb,
    first_seen_at       timestamptz NOT NULL DEFAULT now(),
    last_seen_at        timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT scene_refs_identity UNIQUE (provider, collection, item_id),
    CONSTRAINT scene_refs_cloud_cover_range CHECK (
        cloud_cover_percent IS NULL OR cloud_cover_percent BETWEEN 0 AND 100
    ),
    CONSTRAINT scene_refs_footprint_valid CHECK (ST_IsValid(footprint) AND NOT ST_IsEmpty(footprint)),
    CONSTRAINT scene_refs_metadata_object CHECK (jsonb_typeof(metadata) = 'object')
);

CREATE INDEX scene_refs_footprint_gist ON scene_refs USING gist (footprint);
CREATE INDEX scene_refs_acquired_at_idx ON scene_refs (acquired_at);

CREATE TABLE comparisons (
    id               uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    site_id          uuid NOT NULL REFERENCES sites (id),
    before_scene_id  uuid NOT NULL REFERENCES scene_refs (id),
    after_scene_id   uuid NOT NULL REFERENCES scene_refs (id),
    idempotency_key  text NOT NULL,
    -- SHA-256 of the normalized request body, to tell a replay from a conflicting reuse of a key.
    request_hash     text NOT NULL,
    data_mode        text NOT NULL,
    render_parameters jsonb NOT NULL,
    provenance       jsonb NOT NULL,
    created_at       timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT comparisons_idempotency_key_unique UNIQUE (idempotency_key),
    CONSTRAINT comparisons_idempotency_key_length CHECK (char_length(idempotency_key) BETWEEN 8 AND 128),
    CONSTRAINT comparisons_request_hash_format CHECK (request_hash ~ '^[0-9a-f]{64}$'),
    CONSTRAINT comparisons_data_mode CHECK (data_mode IN ('synthetic_demo', 'planet_sandbox', 'public_imagery')),
    CONSTRAINT comparisons_distinct_scenes CHECK (before_scene_id <> after_scene_id),
    CONSTRAINT comparisons_render_parameters_object CHECK (jsonb_typeof(render_parameters) = 'object'),
    CONSTRAINT comparisons_provenance_object CHECK (jsonb_typeof(provenance) = 'object')
);

CREATE INDEX comparisons_site_created_idx ON comparisons (site_id, created_at DESC, id DESC);

CREATE TABLE jobs (
    id                uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    comparison_id     uuid NOT NULL REFERENCES comparisons (id),
    state             text NOT NULL DEFAULT 'queued',
    attempts          integer NOT NULL DEFAULT 0,
    max_attempts      integer NOT NULL DEFAULT 3,
    -- Earliest time the job may be claimed (also the retry schedule).
    run_after         timestamptz NOT NULL DEFAULT now(),
    lease_owner       text,
    lease_expires_at  timestamptz,
    failure_code      text,
    failure_message   text,
    failure_retryable boolean,
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now(),
    started_at        timestamptz,
    finished_at       timestamptz,
    CONSTRAINT jobs_one_per_comparison UNIQUE (comparison_id),
    CONSTRAINT jobs_state CHECK (state IN ('queued', 'running', 'succeeded', 'failed')),
    CONSTRAINT jobs_attempts CHECK (attempts >= 0 AND max_attempts BETWEEN 1 AND 20),
    CONSTRAINT jobs_lease_pair CHECK ((lease_owner IS NULL) = (lease_expires_at IS NULL)),
    CONSTRAINT jobs_lease_only_while_running CHECK ((state = 'running') = (lease_owner IS NOT NULL)),
    CONSTRAINT jobs_failure_only_when_failed CHECK (
        (state = 'failed') = (failure_code IS NOT NULL AND failure_message IS NOT NULL AND failure_retryable IS NOT NULL)
    ),
    CONSTRAINT jobs_failure_code CHECK (
        failure_code IS NULL OR failure_code IN (
            'upstream_denied', 'upstream_rate_limited', 'upstream_timeout', 'upstream_unavailable',
            'no_imagery', 'processing_failed', 'artifact_failed', 'internal_error'
        )
    ),
    CONSTRAINT jobs_finished_when_terminal CHECK ((state IN ('succeeded', 'failed')) = (finished_at IS NOT NULL))
);

CREATE INDEX jobs_claim_idx ON jobs (state, run_after);

CREATE TABLE artifacts (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    comparison_id uuid NOT NULL REFERENCES comparisons (id),
    role          text NOT NULL,
    storage_key   text NOT NULL,
    sha256        text NOT NULL,
    media_type    text NOT NULL,
    byte_size     integer NOT NULL,
    width         integer NOT NULL,
    height        integer NOT NULL,
    crs           text NOT NULL DEFAULT 'EPSG:4326',
    bound_west    double precision NOT NULL,
    bound_south   double precision NOT NULL,
    bound_east    double precision NOT NULL,
    bound_north   double precision NOT NULL,
    acquired_at   timestamptz NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now(),
    -- One artifact per role: a retried job overwrites rather than duplicating.
    CONSTRAINT artifacts_role_unique UNIQUE (comparison_id, role),
    CONSTRAINT artifacts_storage_key_unique UNIQUE (storage_key),
    CONSTRAINT artifacts_role CHECK (role IN ('before', 'after')),
    CONSTRAINT artifacts_sha256_format CHECK (sha256 ~ '^[0-9a-f]{64}$'),
    CONSTRAINT artifacts_media_type CHECK (media_type = 'image/png'),
    CONSTRAINT artifacts_byte_size CHECK (byte_size BETWEEN 1 AND 5242880),
    CONSTRAINT artifacts_dimensions CHECK (width BETWEEN 1 AND 1024 AND height BETWEEN 1 AND 1024),
    CONSTRAINT artifacts_crs CHECK (crs = 'EPSG:4326'),
    CONSTRAINT artifacts_bounds CHECK (
        bound_west >= -180 AND bound_east <= 180 AND bound_west < bound_east
        AND bound_south >= -90 AND bound_north <= 90 AND bound_south < bound_north
    )
);

CREATE TABLE reviews (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    comparison_id uuid NOT NULL REFERENCES comparisons (id),
    decision      text NOT NULL,
    note          text,
    -- A local demo label, not a verified identity.
    actor_label   text NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT clock_timestamp(),
    CONSTRAINT reviews_decision CHECK (decision IN ('change_observed', 'no_change', 'uncertain')),
    CONSTRAINT reviews_note_length CHECK (note IS NULL OR char_length(note) <= 2000),
    CONSTRAINT reviews_actor_label_length CHECK (char_length(actor_label) BETWEEN 1 AND 64)
);

CREATE INDEX reviews_comparison_idx ON reviews (comparison_id, created_at, id);

-- Reviews are append-only: reject UPDATE and DELETE at the database.
-- +goose StatementBegin
CREATE FUNCTION reviews_reject_change() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'reviews are append-only' USING ERRCODE = '55000';
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER reviews_append_only
    BEFORE UPDATE OR DELETE ON reviews
    FOR EACH ROW EXECUTE FUNCTION reviews_reject_change();

-- +goose Down
DROP TRIGGER reviews_append_only ON reviews;
DROP FUNCTION reviews_reject_change();
DROP TABLE reviews;
DROP TABLE artifacts;
DROP TABLE jobs;
DROP TABLE comparisons;
DROP TABLE scene_refs;
ALTER TABLE sites
    DROP CONSTRAINT sites_description_length,
    DROP COLUMN area_square_meters,
    DROP COLUMN description;
