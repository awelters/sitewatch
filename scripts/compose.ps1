# Starts the Compose stack with exactly one backend. Usage: scripts\compose.ps1 python|go [compose args...]
#   scripts\compose.ps1 python up --build -d
# The preflight (scripts\compose_preflight.py) rejects selecting both backends, a stack left running
# from the other backend, and any data mode other than fake. Compose passes no Planet credentials.
param([Parameter(Mandatory = $true)][ValidateSet('python', 'go')][string]$Backend,
      [Parameter(ValueFromRemainingArguments = $true)][string[]]$ComposeArgs)
$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
$venvPy = "$root\services\api-python\.venv\Scripts\python.exe"
$py = if (Test-Path $venvPy) { $venvPy } else { 'python' }
& $py "$root\scripts\compose_preflight.py" $Backend @ComposeArgs
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
$prevBackend = $env:SITEWATCH_BACKEND; $prevMode = $env:SITEWATCH_PLANET_MODE
$env:SITEWATCH_BACKEND = $Backend
if (-not $env:SITEWATCH_PLANET_MODE) { $env:SITEWATCH_PLANET_MODE = 'fake' }
try { docker compose --project-directory $root --profile $Backend @ComposeArgs; $code = $LASTEXITCODE }
finally { $env:SITEWATCH_BACKEND = $prevBackend; $env:SITEWATCH_PLANET_MODE = $prevMode }
exit $code
