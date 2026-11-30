# Runs every available check. Offline apart from a local PostGIS container, credential-free, fake mode only.
#   scripts\check.ps1            everything, including the PostGIS database contract tests (needs Docker)
#   scripts\check.ps1 -SkipDb    skip the database tests (no container engine)
param([switch]$SkipDb)
$ErrorActionPreference = 'Continue'
$root = Split-Path -Parent $PSScriptRoot
$py = "$root\services\api-python\.venv\Scripts\python.exe"
$failures = @()

function Invoke-Check([string]$Name, [string]$Dir, [scriptblock]$Block) {
    Write-Host "== $Name"
    Push-Location $Dir
    try { & $Block; if ($LASTEXITCODE -ne 0) { $script:failures += $Name } } finally { Pop-Location }
}

$env:SITEWATCH_PLANET_MODE = 'fake'
Invoke-Check 'codegen: lint, bundle, regenerate, no diff' $root { node tools/codegen/generate.mjs --check }
Invoke-Check 'web: vp check'     "$root\apps\web" { npm run check }
Invoke-Check 'web: typecheck (incl. generated)' "$root\apps\web" { npm run typecheck }
Invoke-Check 'web: vp test'      "$root\apps\web" { npm test }
Invoke-Check 'web: vp build'     "$root\apps\web" { npm run build }
Invoke-Check 'python: ruff'      "$root\services\api-python" { & $py -m ruff check .; if ($LASTEXITCODE -eq 0) { & $py -m ruff format --check . } }
Invoke-Check 'python: mypy'      "$root\services\api-python" { & $py -m mypy }
Invoke-Check 'python: pytest'    "$root\services\api-python" { & $py -m pytest }
Invoke-Check 'contract: python models' $root { & $py -m pytest tests/contract -c tests/contract/pytest.ini -q -p no:cacheprovider }
Invoke-Check 'contract: HTTP cases (static checks + runner self-test; live run needs a backend)' $root { & $py -m pytest tests/api -c tests/api/pytest.ini -q -p no:cacheprovider }
Invoke-Check 'go: verify config' "$root\services\api-go" { golangci-lint config verify }
Invoke-Check 'go: vet'           "$root\services\api-go" { go vet ./... }
Invoke-Check 'go: lint'          "$root\services\api-go" { golangci-lint run ./... }
Invoke-Check 'go: test (DB tests skip here)' "$root\services\api-go" { go test ./... }
Invoke-Check 'probe: mock tests' "$root\tools\probe" { & $py -m unittest discover -s . -p 'test_*.py' }
Invoke-Check 'fixtures: tests'   "$root\tools\fixtures" { & $py -m unittest discover -s . -p 'test_*.py' }
Invoke-Check 'compose: preflight tests' "$root\tests\compose" { & $py -m unittest discover -s . -p 'test_*.py' }
Invoke-Check 'e2e: typecheck specs' "$root\tests\e2e" { npx tsc --noEmit -p . }
Invoke-Check 'secrets: scan tracked files' $root { & $py scripts/scan_secrets.py }
if ($SkipDb) { Write-Host '== db: SKIPPED (-SkipDb); the PostGIS contract tests did not run' }
else {
    Invoke-Check 'db: PostGIS contract tests (Go, Python, cross-language)' $root { & $py tests/db/run.py }
    Invoke-Check 'db: Go service tests against PostGIS' $root { & $py services/api-go/scripts/run_db_tests.py }
}

if ($failures.Count -gt 0) { Write-Host "FAILED: $($failures -join ', ')"; exit 1 }
Write-Host 'All checks passed.'
