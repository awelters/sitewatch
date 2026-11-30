#!/usr/bin/env bash
# Installs project dependencies from lockfiles. Does not install system tools (see docs/development.md)
# and never reads or needs Planet credentials. Fake mode is the default for everything it runs.
#   scripts/bootstrap.sh                          # uses python3.13 / python on PATH
#   SITEWATCH_PYTHON=/path/to/python scripts/bootstrap.sh
set -euo pipefail
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
python_bin="${SITEWATCH_PYTHON:-$(command -v python3.13 || command -v python || true)}"
[ -n "$python_bin" ] || { echo "Python 3.13.x not found; set SITEWATCH_PYTHON" >&2; exit 1; }
"$python_bin" --version | grep -q '^Python 3\.13\.' || { echo "Python 3.13.x required: $("$python_bin" --version)" >&2; exit 1; }

echo "== web: npm ci";                       (cd "$root/apps/web" && npm ci)
echo "== codegen tools: npm ci";                  (cd "$root/tools/codegen" && npm ci)
echo "== e2e: npm ci (browsers are fetched by scripts/e2e.sh)"; (cd "$root/tests/e2e" && npm ci)
echo "== python: create venv";               "$python_bin" -m venv "$root/services/api-python/.venv"
venv_python="$root/services/api-python/.venv/bin/python"
echo "== python: install requirements-dev";  "$venv_python" -m pip install --disable-pip-version-check -r "$root/services/api-python/requirements-dev.txt"
echo "== python: install project";           "$venv_python" -m pip install --disable-pip-version-check --no-deps -e "$root/services/api-python"
echo "== go: module download";               (cd "$root/services/api-go" && go mod download)
echo "Bootstrap complete. Run scripts/check.sh to verify."
