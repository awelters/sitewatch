#!/usr/bin/env bash
# Runs every available check. Offline apart from a local PostGIS container, credential-free, fake mode only.
#   scripts/check.sh             everything, including the PostGIS database contract tests (needs Docker)
#   SKIP_DB=1 scripts/check.sh   skip the database tests (no container engine)
set -uo pipefail
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
py="$root/services/api-python/.venv/bin/python"
failures=()
export SITEWATCH_PLANET_MODE=fake

check() { # name dir command...
  local name="$1" dir="$2"; shift 2
  echo "== $name"
  (cd "$dir" && "$@") || failures+=("$name")
}

check "codegen: lint, bundle, regenerate, no diff" "$root" node tools/codegen/generate.mjs --check
check "web: vp check"     "$root/apps/web" npm run check
check "web: typecheck (incl. generated)" "$root/apps/web" npm run typecheck
check "web: vp test"      "$root/apps/web" npm test
check "web: vp build"     "$root/apps/web" npm run build
check "python: ruff"      "$root/services/api-python" bash -c "\"$py\" -m ruff check . && \"$py\" -m ruff format --check ."
check "python: mypy"      "$root/services/api-python" "$py" -m mypy
check "python: pytest"    "$root/services/api-python" "$py" -m pytest
check "contract: python models" "$root" "$py" -m pytest tests/contract -c tests/contract/pytest.ini -q -p no:cacheprovider
check "contract: HTTP cases (static checks + runner self-test; live run needs a backend)" "$root" "$py" -m pytest tests/api -c tests/api/pytest.ini -q -p no:cacheprovider
check "go: verify config" "$root/services/api-go" golangci-lint config verify
check "go: vet"           "$root/services/api-go" go vet ./...
check "go: lint"          "$root/services/api-go" golangci-lint run ./...
check "go: test (DB tests skip here)" "$root/services/api-go" go test ./...
check "probe: mock tests" "$root/tools/probe" "$py" -m unittest discover -s . -p 'test_*.py'
check "fixtures: tests"   "$root/tools/fixtures" "$py" -m unittest discover -s . -p 'test_*.py'
check "compose: preflight tests" "$root/tests/compose" "$py" -m unittest discover -s . -p 'test_*.py'
check "e2e: typecheck specs" "$root/tests/e2e" npx tsc --noEmit -p .
check "secrets: scan tracked files" "$root" "$py" scripts/scan_secrets.py
if [ "${SKIP_DB:-0}" = "1" ]; then
  echo "== db: SKIPPED (SKIP_DB=1); the PostGIS contract tests did not run"
else
  check "db: PostGIS contract tests (Go, Python, cross-language)" "$root" "$py" tests/db/run.py
  check "db: Go service tests against PostGIS" "$root" "$py" services/api-go/scripts/run_db_tests.py
fi

if [ "${#failures[@]}" -gt 0 ]; then echo "FAILED: ${failures[*]}"; exit 1; fi
echo "All checks passed."
