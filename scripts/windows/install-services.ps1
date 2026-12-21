# Registers the y2-remote services on a Windows development or test machine, until the MSI exists (decision D8,
# docs/HELPER-WINDOWS.md section 10). Run in Windows PowerShell as an elevated administrator, after copying gateway.exe,
# y2-remotectl.exe, helper-windows.exe, y2-remote-launcher.exe and y2-wincap.exe (and the web directory) to
# %ProgramFiles%\y2-remote.
#
#   install-services.ps1 install [-GatewayArgs '-listen 127.0.0.1:8443 ...']   register and start both services
#   install-services.ps1 uninstall                                             stop and remove both services
#   install-services.ps1 status                                                show how they are registered
#
# install:
#   - the Event Log source y2-remote-gateway (Application)
#   - the service layout %ProgramData%\y2-remote\gateway (gateway.exe service-layout; an existing directory that does
#     not pass the checks is refused, not repaired)
#   - y2-remote-gateway: gateway.exe as the virtual account NT SERVICE\y2-remote-gateway, started automatically, with
#     the required-privileges list SeChangeNotifyPrivilege only, the restricted service SID type, and recovery actions
#     that start it again (a settings change that needs a restart ends it with exit code 75)
#   - y2-remote-launcher: y2-remote-launcher.exe as LocalSystem, started automatically, with the same recovery actions
# Event Log sources (Application): y2-remote-gateway, and y2-remote-helper (the launcher and the helpers).
# uninstall keeps %ProgramData%\y2-remote (passkeys, settings, audit log) and the Event Log sources.
# Running install again re-registers both services with the current arguments.
param(
  [ValidateSet('install', 'uninstall', 'status')][string]$Action = 'status',
  [string]$GatewayArgs = '-listen 127.0.0.1:8443'
)
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

$inst = Join-Path $env:ProgramFiles 'y2-remote'
$gw = 'y2-remote-gateway'
$la = 'y2-remote-launcher'

$me = [Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()
if (-not $me.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
  Write-Output 'STOPPED: run this as an elevated administrator'
  return
}

function Invoke-Sc {
  & sc.exe @args | Out-String | Write-Verbose
  if ($LASTEXITCODE -ne 0) { throw "sc.exe $($args -join ' ') failed with $LASTEXITCODE" }
}

function Remove-Y2Service($name) {
  $s = Get-Service -Name $name -ErrorAction SilentlyContinue
  if (-not $s) { return }
  if ($s.Status -ne 'Stopped') { Stop-Service -Name $name -Force }
  & sc.exe delete $name | Out-Null
  for ($i = 0; $i -lt 50 -and (Get-Service -Name $name -ErrorAction SilentlyContinue); $i++) { Start-Sleep -Milliseconds 200 }
  Write-Output "removed $name"
}

function Show-Y2Service($name) {
  Write-Output "== $name"
  $s = Get-CimInstance Win32_Service -Filter "Name='$name'"
  if (-not $s) { Write-Output '  not installed'; return }
  Write-Output "  state=$($s.State) start=$($s.StartMode) account=$($s.StartName) pid=$($s.ProcessId) exit=$($s.ExitCode) service-exit=$($s.ServiceSpecificExitCode)"
  Write-Output "  command: $($s.PathName)"
  foreach ($q in 'qprivs', 'qsidtype', 'qfailure', 'qfailureflag') {
    (& sc.exe $q $name | Select-String -Pattern '(PRIVILEGES|Se[A-Za-z]+Privilege|SERVICE_SID_TYPE|RESTART|RESET_PERIOD|FAILURE_ACTIONS_ON_NONCRASH_FAILURES)') | ForEach-Object { '  ' + $_.Line.Trim() }
  }
}

switch ($Action) {
  'install' {
    foreach ($f in 'gateway.exe', 'helper-windows.exe', 'y2-remote-launcher.exe', 'y2-wincap.exe') {
      if (-not (Test-Path (Join-Path $inst $f))) { Write-Output "STOPPED: $inst\$f is missing"; return }
    }
    # The gateway's source, and the source of the launcher and the helpers (their standard error, through the launcher)
    foreach ($src in $gw, 'y2-remote-helper') {
      if (-not [Diagnostics.EventLog]::SourceExists($src)) {
        New-EventLog -LogName Application -Source $src
        Write-Output "registered the Event Log source $src"
      }
    }
    & (Join-Path $inst 'gateway.exe') service-layout
    if ($LASTEXITCODE -ne 0) { Write-Output 'STOPPED: the service layout cannot be used (see above)'; return }

    Remove-Y2Service $la
    Remove-Y2Service $gw
    New-Service -Name $gw -DisplayName 'y2-remote gateway' -StartupType Automatic `
      -Description 'y2-remote: browser remote desktop gateway (WebRTC, passkeys)' `
      -BinaryPathName ('"' + (Join-Path $inst 'gateway.exe') + '" ' + $GatewayArgs) | Out-Null
    Invoke-Sc config $gw obj= "NT SERVICE\$gw"
    Invoke-Sc privs $gw SeChangeNotifyPrivilege
    Invoke-Sc sidtype $gw restricted
    Invoke-Sc failure $gw reset= 86400 actions= restart/2000/restart/5000/restart/30000
    Invoke-Sc failureflag $gw 1

    New-Service -Name $la -DisplayName 'y2-remote launcher' -StartupType Automatic `
      -Description 'y2-remote: starts the helpers of the console session' `
      -BinaryPathName ('"' + (Join-Path $inst 'y2-remote-launcher.exe') + '"') | Out-Null
    Invoke-Sc failure $la reset= 86400 actions= restart/2000/restart/5000/restart/30000
    Invoke-Sc failureflag $la 1

    Start-Service -Name $gw
    Start-Service -Name $la
    Show-Y2Service $gw
    Show-Y2Service $la
  }
  'uninstall' {
    Remove-Y2Service $la
    Remove-Y2Service $gw
    Write-Output "kept $env:ProgramData\y2-remote and the Event Log source $gw"
  }
  'status' {
    Show-Y2Service $gw
    Show-Y2Service $la
  }
}
