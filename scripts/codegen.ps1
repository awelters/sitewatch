# Regenerate every derived artifact (or verify nothing changed with -Check). See tools/codegen/generate.mjs.
param([switch]$Check)
$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
$nodeArgs = @("$root\tools\codegen\generate.mjs")
if ($Check) { $nodeArgs += '--check' }
node @nodeArgs
exit $LASTEXITCODE
