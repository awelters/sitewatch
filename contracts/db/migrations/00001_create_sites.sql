-- +goose Up
-- Baseline schema: PostGIS and the sites table. The first migration level; the upgrade test seeds
-- rows at this level and then applies 00002.
--
-- CREATE EXTENSION needs a privileged bootstrap role (the Compose database user is a superuser).
-- Application runtime roles do not need it.
CREATE EXTENSION IF NOT EXISTS postgis;

CREATE TABLE sites (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name       text NOT NULL,
    geom       geometry(MultiPolygon, 4326) NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT sites_name_length CHECK (char_length(name) BETWEEN 1 AND 120),
    -- Real geometry with validity and non-empty checks. Coordinate range is checked explicitly
    -- because EPSG:4326 typmod does not bound the values.
    CONSTRAINT sites_geom_valid CHECK (ST_IsValid(geom) AND NOT ST_IsEmpty(geom)),
    CONSTRAINT sites_geom_range CHECK (
        ST_XMin(geom) >= -180 AND ST_XMax(geom) <= 180
        AND ST_YMin(geom) >= -90 AND ST_YMax(geom) <= 90
    )
);

CREATE INDEX sites_geom_gist ON sites USING gist (geom);
CREATE INDEX sites_created_at_id_idx ON sites (created_at DESC, id DESC);

-- +goose Down
-- The postgis extension is intentionally left installed.
DROP TABLE sites;
