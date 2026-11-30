#!/usr/bin/env bash
# Starts the pinned PostGIS image (digest from compose.yaml), reports its extension versions and
# runs a GeoJSON/SRID smoke query. Needs a container engine; no credentials; removes its container.
set -euo pipefail
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
image="$(sed -n 's/^ *image: *\(postgis\/postgis:[^ ]*\).*/\1/p' "$root/compose.yaml" | head -n1)"
[ -n "$image" ] || { echo "could not read the PostGIS image from compose.yaml" >&2; exit 1; }
name="sitewatch-postgis-verify"
docker rm -f "$name" >/dev/null 2>&1 || true
trap 'docker rm -f "$name" >/dev/null 2>&1 || true' EXIT
docker run -d --platform linux/amd64 --name "$name" -e POSTGRES_PASSWORD=verify-only -e POSTGRES_DB=verify "$image" >/dev/null
for _ in $(seq 1 60); do
  sleep 3
  if docker logs "$name" 2>&1 | grep -q 'PostgreSQL init process complete' && docker exec "$name" pg_isready -U postgres -d verify >/dev/null 2>&1; then
    sleep 2; break
  fi
done
docker exec -i "$name" psql -U postgres -d verify -At <<'SQL'
select 'postgres ' || current_setting('server_version');
select 'postgis ' || postgis_lib_version();
select 'geojson roundtrip srid=' || ST_SRID(ST_SetSRID(ST_GeomFromGeoJSON('{"type":"Point","coordinates":[-93.3,44.9]}'), 4326));
SQL
