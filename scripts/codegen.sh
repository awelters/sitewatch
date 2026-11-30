#!/usr/bin/env bash
# Regenerate every derived artifact (or verify nothing changed with --check). See tools/codegen/generate.mjs.
set -euo pipefail
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
exec node "$root/tools/codegen/generate.mjs" "$@"
