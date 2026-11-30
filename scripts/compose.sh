#!/usr/bin/env bash
# Starts the Compose stack with exactly one backend. Usage: scripts/compose.sh python|go [compose args...]
#   scripts/compose.sh python up --build
set -euo pipefail
backend="${1:-}"; shift || true
case "$backend" in python|go) ;; *) echo "usage: $0 python|go [docker compose args...]" >&2; exit 2;; esac
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# Rejects both backends, a stack left running from the other one, and any mode but fake.
py="$root/services/api-python/.venv/bin/python"; [ -x "$py" ] || py="$(command -v python3 || command -v python)"
"$py" "$root/scripts/compose_preflight.py" "$backend" "$@"
export SITEWATCH_BACKEND="$backend"
export SITEWATCH_PLANET_MODE="${SITEWATCH_PLANET_MODE:-fake}"
exec docker compose --project-directory "$root" --profile "$backend" "$@"
