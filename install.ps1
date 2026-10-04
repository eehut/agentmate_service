param(
 [string]$Binary = (Join-Path $PSScriptRoot 'agentmate.exe'),
 [switch]$SkipHooks,
 [switch]$ReplaceHooks,
 [string[]]$Providers = @()
)
$ErrorActionPreference = 'Stop'
$options = @('install')
if ($SkipHooks) { $options += '--skip-hooks' }
if ($ReplaceHooks) { $options += '--replace-hooks' }
if ($Providers) { $options += @('--providers', ($Providers -join ',')) }
& $Binary @options
exit $LASTEXITCODE
