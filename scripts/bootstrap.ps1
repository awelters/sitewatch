# Installs project dependencies from lockfiles. Does not install system tools (see docs/development.md)
# and never reads or needs Planet credentials. Fake mode is the default for everything it runs.
#   scripts\bootstrap.ps1                 # uses python on PATH (must be 3.13.x)
#   scripts\bootstrap.ps1 -Python C:\path\to\python.exe
param([string]$Python = $(if ($env:SITEWATCH_PYTHON) { $env:SITEWATCH_PYTHON } else { 'python' }))
$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot

function Invoke-Step([string]$Name, [scriptblock]$Block) {
    Write-Host "== $Name"
    & $Block
    if ($LASTEXITCODE -ne 0) { throw "$Name failed (exit $LASTEXITCODE)" }
}

$pyVersion = & $Python --version 2>&1
if ($pyVersion -notmatch '^Python 3\.13\.') { throw "Python 3.13.x is required (found: $pyVersion). Pass -Python <path>." }

Invoke-Step 'web: npm ci' { Push-Location "$root\apps\web"; try { npm ci } finally { Pop-Location } }
Invoke-Step 'codegen tools: npm ci' { Push-Location "$root\tools\codegen"; try { npm ci } finally { Pop-Location } }
Invoke-Step 'e2e: npm ci (browsers are fetched by scripts\e2e.ps1)' { Push-Location "$root\tests\e2e"; try { npm ci } finally { Pop-Location } }
Invoke-Step 'python: create venv' { & $Python -m venv "$root\services\api-python\.venv" }
$venvPython = "$root\services\api-python\.venv\Scripts\python.exe"
Invoke-Step 'python: install requirements-dev.txt' { & $venvPython -m pip install --disable-pip-version-check -r "$root\services\api-python\requirements-dev.txt" }
Invoke-Step 'python: install project (editable, no deps)' { & $venvPython -m pip install --disable-pip-version-check --no-deps -e "$root\services\api-python" }
Invoke-Step 'go: module download' { Push-Location "$root\services\api-go"; try { go mod download } finally { Pop-Location } }
Write-Host 'Bootstrap complete. Run scripts\check.ps1 to verify.'
