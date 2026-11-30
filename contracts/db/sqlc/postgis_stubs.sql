-- sqlc-only declarations. NEVER applied to a database and NOT a migration.
--
-- sqlc parses the schema without a database and does not model PostGIS. These stubs tell it the
-- names, argument names and result types of the few PostGIS functions and the Goose bookkeeping
-- table that the shared queries use, so generated parameters and results are typed and named.
-- They are listed before the migrations in sqlc.yaml so `geometry` exists when tables use it.
--
-- Every query is also executed against a real, migrated PostGIS database by the database tests;
-- a stub that disagrees with PostGIS fails there, not here.

CREATE DOMAIN geometry AS text;
CREATE DOMAIN geography AS text;

CREATE FUNCTION st_geomfromgeojson(geojson text) RETURNS geometry AS 'SELECT NULL' LANGUAGE sql;
CREATE FUNCTION st_asgeojson(geom geometry) RETURNS text AS 'SELECT NULL' LANGUAGE sql;
CREATE FUNCTION st_asgeojson(geom geometry, maxdecimaldigits integer) RETURNS text AS 'SELECT NULL' LANGUAGE sql;
CREATE FUNCTION st_multi(geom geometry) RETURNS geometry AS 'SELECT NULL' LANGUAGE sql;
CREATE FUNCTION st_intersects(geom1 geometry, geom2 geometry) RETURNS boolean AS 'SELECT NULL' LANGUAGE sql;
CREATE FUNCTION st_isvalid(geom geometry) RETURNS boolean AS 'SELECT NULL' LANGUAGE sql;
CREATE FUNCTION st_isempty(geom geometry) RETURNS boolean AS 'SELECT NULL' LANGUAGE sql;
CREATE FUNCTION st_xmin(geom geometry) RETURNS double precision AS 'SELECT NULL' LANGUAGE sql;
CREATE FUNCTION st_xmax(geom geometry) RETURNS double precision AS 'SELECT NULL' LANGUAGE sql;
CREATE FUNCTION st_ymin(geom geometry) RETURNS double precision AS 'SELECT NULL' LANGUAGE sql;
CREATE FUNCTION st_ymax(geom geometry) RETURNS double precision AS 'SELECT NULL' LANGUAGE sql;
CREATE FUNCTION st_area(geog geography) RETURNS double precision AS 'SELECT NULL' LANGUAGE sql;

-- Created by Goose itself at runtime, not by a migration file.
CREATE TABLE goose_db_version (
    id         integer NOT NULL,
    version_id bigint NOT NULL,
    is_applied boolean NOT NULL,
    tstamp     timestamp NOT NULL
);
