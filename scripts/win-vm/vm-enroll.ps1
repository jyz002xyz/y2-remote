# Makes an administrator enrollment URL for the end-to-end checks (scripts/win-vm/README.md). Run elevated on the test
# machine (the gateway's admin pipe accepts elevated administrators). The URL carries a one-time token: it is written
# to the file only, never printed; the caller copies the file and removes it at once.
#   vm-enroll.ps1 [-Label auto-e2e] [-Out FILE]
param([string]$Label = 'auto-e2e', [string]$Out = (Join-Path $env:USERPROFILE 'y2work\e2e-enroll.txt'))
$ErrorActionPreference = 'Stop'
if ($Label -notmatch '^[a-z0-9-]{1,32}$') { throw 'the label is letters, digits and hyphens only' }
$gw = Join-Path $env:ProgramFiles 'y2-remote\gateway.exe'
& $gw enroll --admin --label $Label 2>&1 | Out-File -Encoding ascii $Out
$found = @(Get-Content $Out | Where-Object { $_ -match '/enroll#token=' }).Count
Write-Output ("enroll exit={0} url_lines={1}" -f $LASTEXITCODE, $found)
