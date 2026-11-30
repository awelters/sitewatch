# Runs the shared API conformance cases and the Playwright browser flows against one Compose backend.
#   scripts\e2e.ps1 python              # or: go
#   scripts\e2e.ps1 go -Fresh           # delete the database volume first (destructive, explicit)
#   scripts\e2e.ps1 python -Keep        # leave the stack running afterwards
# Fake mode only; no credentials. The stack is started through scripts\compose.ps1, so the preflight
# guarantees exactly one backend and its worker.
param([Parameter(Mandatory = $true)][ValidateSet('python', 'go')][string]$Backend,
      [switch]$Fresh, [switch]$Keep)
$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
$venvPy = "$root\services\api-python\.venv\Scripts\python.exe"
$py = if (Test-Path $venvPy) { $venvPy } else { 'python' }
$other = if ($Backend -eq 'python') { 'go' } else { 'python' }
$failed = $false
Set-Location $root

# Only one backend may run: stop the other one (keeps volumes) before starting this one.
& "$PSScriptRoot\compose.ps1" $other down | Out-Null
if ($Fresh) { & "$PSScriptRoot\compose.ps1" $Backend down --volumes | Out-Null } # not -v: PowerShell reads that as -Verbose
& "$PSScriptRoot\compose.ps1" $Backend up --build -d --wait
if ($LASTEXITCODE -ne 0) { Write-Host "stack failed to become healthy"; exit 1 }

try {
    Write-Host "== shared API cases against http://127.0.0.1:8080/api ($Backend)"
    $env:SITEWATCH_API_URL = 'http://127.0.0.1:8080/api'
    & $py -m pytest tests/api -c tests/api/pytest.ini -q -p no:cacheprovider
    if ($LASTEXITCODE -ne 0) { $failed = $true }

    Write-Host "== Playwright flows ($Backend)"
    Push-Location "$root\tests\e2e"
    try {
        if (-not (Test-Path node_modules)) { npm ci }
        npx playwright install chromium | Out-Null
        $env:E2E_BACKEND = $Backend
        npx playwright test
        if ($LASTEXITCODE -ne 0) { $failed = $true }
    } finally { Pop-Location }
} finally {
    Remove-Item Env:SITEWATCH_API_URL, Env:E2E_BACKEND -ErrorAction SilentlyContinue
    if (-not $Keep) { & "$PSScriptRoot\compose.ps1" $Backend down | Out-Null }
}
if ($failed) { Write-Host "E2E FAILED ($Backend)"; exit 1 }
Write-Host "E2E passed ($Backend)"
