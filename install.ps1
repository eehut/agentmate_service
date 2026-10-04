param(
    [string]$Binary = (Join-Path $PSScriptRoot 'agentmate.exe')
)
$ErrorActionPreference = 'Stop'
$root = Join-Path ([Environment]::GetFolderPath('UserProfile')) '.agentmate'
$bin = Join-Path $root 'bin'
$target = Join-Path $bin 'agentmate.exe'
$source = Get-Item -LiteralPath $Binary
if ($source.PSIsContainer -or ($source.Attributes -band [IO.FileAttributes]::ReparsePoint)) { throw 'Binary must be a regular file' }
New-Item -ItemType Directory -Path $bin -Force | Out-Null
if ((Get-Item -LiteralPath $bin).Attributes -band [IO.FileAttributes]::ReparsePoint) { throw 'Installation directory must not be a link' }
if (Test-Path -LiteralPath $target) {
    $existing = Get-Item -LiteralPath $target
    if ($existing.PSIsContainer -or ($existing.Attributes -band [IO.FileAttributes]::ReparsePoint)) { throw 'Refusing to replace a non-regular executable' }
}
$sid = [Security.Principal.WindowsIdentity]::GetCurrent().User.Value
$taskName = 'AgentMate Proxy-' + $sid
$task = Get-ScheduledTask -TaskName $taskName -ErrorAction SilentlyContinue
if ($task) {
    Stop-ScheduledTask -TaskName $taskName
    for ($attempt = 0; $attempt -lt 50; $attempt++) {
        if ((Get-ScheduledTask -TaskName $taskName).State -ne 'Running') { break }
        Start-Sleep -Milliseconds 100
    }
}
$temporary = Join-Path $bin ('.agentmate-install-' + [Guid]::NewGuid().ToString('N') + '.exe')
try {
    Copy-Item -LiteralPath $source.FullName -Destination $temporary
    if (Test-Path -LiteralPath $target) {
        $backup = $target + '.agentmate-' + [DateTime]::UtcNow.Ticks + '.bak'
        Move-Item -LiteralPath $target -Destination $backup
    }
    Move-Item -LiteralPath $temporary -Destination $target
} finally {
    if (Test-Path -LiteralPath $temporary) { Remove-Item -LiteralPath $temporary }
}
Write-Host "Installed proxy: $target"
& $target configure-service --mode proxy
if ($LASTEXITCODE -ne 0) {
    Write-Warning 'Proxy installed; login autostart setup failed.'
    Write-Host "Run manually: & '$target' proxy"
    Write-Host "Retry autostart: & '$target' configure-service --mode proxy"
} else {
    Write-Host 'Open http://127.0.0.1:8767/ to configure servers.'
}
