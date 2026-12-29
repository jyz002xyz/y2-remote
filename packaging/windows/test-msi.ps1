# Installs, updates and removes the installer on this machine and checks the result. For disposable machines only (the CI
# runner, a test virtual machine): it registers services and creates %ProgramData%\y2-remote.
#
#   packaging\windows\test-msi.ps1 -Msi <first.msi> -Update <second.msi> -Disposable
param(
  [Parameter(Mandatory)][string]$Msi,
  [Parameter(Mandatory)][string]$Update,
  [switch]$Disposable
)
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
Set-StrictMode -Version Latest

if (-not $Disposable) { throw 'this changes the machine: pass -Disposable on a machine that can be thrown away' }
$me = [Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()
if (-not $me.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) { throw 'run this as an elevated administrator' }

$inst = Join-Path $env:ProgramFiles 'y2-remote'
$data = Join-Path $env:ProgramData 'y2-remote'
$gw = 'y2-remote-gateway'
$la = 'y2-remote-launcher'
if ((Get-Service -Name $gw, $la -ErrorAction SilentlyContinue) -or (Test-Path -LiteralPath $data)) { throw 'y2-remote is already on this machine' }

$script:failed = 0
function Check([string]$What, [bool]$Ok, [string]$Detail = '') {
  if ($Ok) { Write-Output "ok    $What" } else { Write-Output "FAIL  $What  $Detail"; $script:failed++ }
}

function Invoke-Msi([string]$Action, [string]$Path) {
  $log = Join-Path ([IO.Path]::GetTempPath()) "y2-msi-$([IO.Path]::GetRandomFileName()).log"
  $p = Start-Process -FilePath msiexec.exe -ArgumentList $Action, "`"$Path`"", '/qn', '/norestart', '/l*v', "`"$log`"" -Wait -PassThru
  if ($p.ExitCode -ne 0) {
    Get-Content -LiteralPath $log -Tail 150 | Write-Output
    throw "msiexec $Action failed with exit code $($p.ExitCode)"
  }
}

function Test-Installed([string]$When) {
  foreach ($n in $gw, $la) {
    $s = Get-CimInstance Win32_Service -Filter "Name='$n'"
    Check "${When}: $n runs and starts automatically" ($s -and $s.State -eq 'Running' -and $s.StartMode -eq 'Auto') "$($s | Out-String)"
    $failure = (& sc.exe qfailure $n) -join "`n"
    Check "${When}: $n is started again after a failure" (([regex]::Matches($failure, 'RESTART')).Count -eq 3) $failure
    $flag = (& sc.exe qfailureflag $n) -join "`n"
    Check "${When}: $n is started again after an exit code" ($flag -match 'FAILURE_ACTIONS_ON_NONCRASH_FAILURES:\s+TRUE') $flag
  }
  $failure = (& sc.exe qfailure $gw) -join "`n"
  Check "${When}: the gateway is started again after 1 second" (([regex]::Matches($failure, '= 1000 ')).Count -eq 3) $failure
  $g = Get-CimInstance Win32_Service -Filter "Name='$gw'"
  Check "${When}: the gateway has its own account" ($g.StartName -eq "NT SERVICE\$gw") $g.StartName
  $privs = (& sc.exe qprivs $gw) -join "`n"
  $names = @([regex]::Matches($privs, 'Se\w+Privilege') | ForEach-Object { $_.Value })
  Check "${When}: the gateway keeps one privilege" ($names.Count -eq 1 -and $names[0] -eq 'SeChangeNotifyPrivilege') $privs
  $sid = (& sc.exe qsidtype $gw) -join "`n"
  Check "${When}: the gateway's service SID is restricted" ($sid -match 'SERVICE_SID_TYPE:\s+RESTRICTED') $sid
  $l = Get-CimInstance Win32_Service -Filter "Name='$la'"
  Check "${When}: the launcher is LocalSystem" ($l.StartName -eq 'LocalSystem') $l.StartName

  $rules = @(Get-NetFirewallRule -DisplayName 'y2-remote gateway*' -ErrorAction SilentlyContinue)
  Check "${When}: two firewall rules" ($rules.Count -eq 2) "$($rules.Count)"
  foreach ($r in $rules) {
    $from = @(($r | Get-NetFirewallAddressFilter).RemoteAddress)
    $prog = ($r | Get-NetFirewallApplicationFilter).Program
    $tailnetOnly = $from.Count -eq 2 -and -not ($from | Where-Object { $_ -notlike '100.64.0.0/*' -and $_ -notlike 'fd7a:115c:a1e0::*' })
    Check "${When}: $($r.DisplayName) is for the gateway and the tailnet only" `
      ($r.Direction -eq 'Inbound' -and $r.Action -eq 'Allow' -and $tailnetOnly -and $prog -eq (Join-Path $inst 'gateway.exe')) "$prog $from"
  }

  & (Join-Path $inst 'gateway.exe') service-layout
  Check "${When}: the service directory passes the gateway's checks" ($LASTEXITCODE -eq 0)
  $status = 0
  for ($i = 0; $i -lt 20 -and $status -ne 200; $i++) {
    try { $status = [int](Invoke-WebRequest -UseBasicParsing -Uri 'http://localhost:8443/enroll' -TimeoutSec 5).StatusCode } catch { Start-Sleep -Milliseconds 500 }
  }
  Check "${When}: the gateway answers with its page" ($status -eq 200) "$status"
  Check "${When}: no test files are installed" (-not (Test-Path -LiteralPath (Join-Path $inst 'web\test')))
  $events = @(Get-WinEvent -FilterHashtable @{ LogName = 'Application'; ProviderName = $gw } -MaxEvents 5 -ErrorAction SilentlyContinue)
  Check "${When}: the gateway writes readable records to the Event Log" ($events.Count -gt 0 -and $events[0].Message -match 'level=') "$($events | Out-String)"
}

Invoke-Msi '/i' (Resolve-Path -LiteralPath $Msi).Path
Test-Installed 'installed'
$first = (Get-Item -LiteralPath (Join-Path $inst 'gateway.exe')).LastWriteTimeUtc
$hash = (Get-FileHash -LiteralPath (Join-Path $inst 'gateway.exe')).Hash

# A configuration written by an administrator is read by the service and survives an update and the removal
$conf = Join-Path $data 'gateway.conf'
Set-Content -LiteralPath $conf -Encoding Ascii -Value 'rp-name = y2-remote test'
Invoke-Msi '/i' (Resolve-Path -LiteralPath $Update).Path
Test-Installed 'updated'
Check 'updated: the program was replaced' ((Get-FileHash -LiteralPath (Join-Path $inst 'gateway.exe')).Hash -ne $hash) "$first"
Check 'updated: the configuration is kept' (Test-Path -LiteralPath $conf)
$checked = (& (Join-Path $inst 'gateway.exe') check-config | Out-String)
Check 'updated: an administrator can check the configuration' ($LASTEXITCODE -eq 0) $checked
$products = @(Get-ItemProperty 'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\*' |
    Where-Object { $_.PSObject.Properties['DisplayName'] -and $_.DisplayName -like 'y2-remote*' })
Check 'updated: one product is registered, as a trial version' ($products.Count -eq 1 -and $products[0].DisplayName -eq 'y2-remote (trial version)') "$($products.DisplayName)"

Invoke-Msi '/x' (Resolve-Path -LiteralPath $Update).Path
Check 'removed: no services' (-not (Get-Service -Name $gw, $la -ErrorAction SilentlyContinue))
Check 'removed: no programs' (-not (Test-Path -LiteralPath $inst))
Check 'removed: no firewall rules' (-not (Get-NetFirewallRule -DisplayName 'y2-remote gateway*' -ErrorAction SilentlyContinue))
Check 'removed: the configuration is kept' (Test-Path -LiteralPath $conf)

if ($script:failed) { throw "$($script:failed) checks failed" }
Write-Output 'result: OK'
