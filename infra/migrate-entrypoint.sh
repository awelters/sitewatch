#!/bin/sh
# Single migration job entrypoint: the only process that applies migrations. Goose reads
# GOOSE_DRIVER, GOOSE_DBSTRING and GOOSE_MIGRATION_DIR; a missing directory or empty set fails loudly.
set -eu
dir="${GOOSE_MIGRATION_DIR:-/migrations}"
if ! ls "$dir"/*.sql >/dev/null 2>&1; then
  echo "migrate: no SQL migrations in $dir" >&2
  exit 1
fi
goose "$@"
goose status
