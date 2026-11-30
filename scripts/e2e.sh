#!/usr/bin/env bash
# Runs the shared API conformance cases and the Playwright browser flows against one Compose backend.
#   scripts/e2e.sh python              # or: go
#   FRESH=1 scripts/e2e.sh go          # delete the database volume first (destructive, explicit)
#   KEEP=1 scripts/e2e.sh python       # leave the stack running afterwards
# Fake mode only; no credentials. The stack is started through scripts/compose.sh, so the preflight
# guarantees exactly one backend and its worker.
set -uo pipefail
backend="${1:-}"
case "$backend" in python|go) ;; *) echo "usage: $0 python|go" >&2; exit 2;; esac
other=$([ "$backend" = python ] && echo go || echo python)
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
py="$root/services/api-python/.venv/bin/python"; [ -x "$py" ] || py="$(command -v python3 || command -v python)"
failed=0
cd "$root"

"$root/scripts/compose.sh" "$other" down >/dev/null
[ "${FRESH:-0}" = "1" ] && "$root/scripts/compose.sh" "$backend" down -v >/dev/null
"$root/scripts/compose.sh" "$backend" up --build -d --wait || { echo "stack failed to become healthy"; exit 1; }

echo "== shared API cases against http://127.0.0.1:8080/api ($backend)"
SITEWATCH_API_URL=http://127.0.0.1:8080/api "$py" -m pytest tests/api -c tests/api/pytest.ini -q -p no:cacheprovider || failed=1

echo "== Playwright flows ($backend)"
(
  cd "$root/tests/e2e"
  [ -d node_modules ] || npm ci
  # CI installs OS packages too (`playwright install --with-deps chromium`) and sets PLAYWRIGHT_WITH_DEPS=1.
  if [ "${PLAYWRIGHT_WITH_DEPS:-0}" = "1" ]; then npx playwright install --with-deps chromium; else npx playwright install chromium; fi
  E2E_BACKEND="$backend" npx playwright test
) || failed=1

[ "${KEEP:-0}" = "1" ] || "$root/scripts/compose.sh" "$backend" down >/dev/null
if [ "$failed" -ne 0 ]; then echo "E2E FAILED ($backend)"; exit 1; fi
echo "E2E passed ($backend)"
