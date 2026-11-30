# Starts the pinned PostGIS image (digest from compose.yaml), reports its extension versions and
# runs a GeoJSON/SRID smoke query. Needs a container engine; no credentials; removes its container.
$ErrorActionPreference = 'Continue' # docker writes progress to stderr; failures are checked explicitly
$root = Split-Path -Parent $PSScriptRoot
$image = (Select-String -Path "$root\compose.yaml" -Pattern '^\s*image:\s*(postgis/postgis:\S+)' | Select-Object -First 1).Matches[0].Groups[1].Value
if (-not $image) { throw 'could not read the PostGIS image from compose.yaml' }
$name = 'sitewatch-postgis-verify'
docker rm -f $name 2>&1 | Out-Null
try {
    docker run -d --platform linux/amd64 --name $name -e POSTGRES_PASSWORD=verify-only -e POSTGRES_DB=verify $image | Out-Null
    foreach ($i in 1..60) {
        Start-Sleep 3
        $log = docker logs $name 2>&1 | Out-String
        docker exec $name pg_isready -U postgres -d verify 2>&1 | Out-Null
        if ($log -match 'PostgreSQL init process complete' -and $LASTEXITCODE -eq 0) { Start-Sleep 2; break }
    }
    $sql = @'
select 'postgres ' || current_setting('server_version');
select 'postgis ' || postgis_lib_version();
select 'geojson roundtrip srid=' || ST_SRID(ST_SetSRID(ST_GeomFromGeoJSON('{"type":"Point","coordinates":[-93.3,44.9]}'), 4326));
'@
    $sql | docker exec -i $name psql -U postgres -d verify -At
} finally {
    docker rm -f $name 2>&1 | Out-Null
}
