# Builds the Windows installer dist\y2-remote_<version>_amd64.msi (docs/HELPER-WINDOWS.md section 10).
#
#   packaging\windows\build-msi.ps1 [-Version 1.2.3]
#
# Needs Go (as pinned in go.work), the .NET SDK (6 or later) and capture-win\out\y2-wincap.exe, built and checked before
# with capture-win\build.cmd (release, check). WiX Toolset 5.0.2 and its two extensions are downloaded from nuget.org
# into dist\wix and used only if their SHA-256 is the one below. (WiX 5 is under the MS-RL; WiX 7 asks its users to
# accept a further agreement.)
#
# Signing: nothing is signed by default. If the environment variable Y2_SIGN_SCRIPT names a PowerShell script, it is
# called with the paths of the files to sign: first the executables, before they are packed, then the installer. It must
# fail (throw) if it cannot sign; the signatures are checked afterwards.
param([string]$Version = '0.0.0-dev')
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
Set-StrictMode -Version Latest

# The version goes into command lines and file names (in the release workflow it comes from the tag)
if ($Version -cnotmatch '\A([0-9]{1,3})\.([0-9]{1,3})\.([0-9]{1,5})(-[0-9A-Za-z.]+)?\z') { throw 'the version must look like 1.2.3 or 1.2.3-rc.1' }
$msiVersion = '{0}.{1}.{2}' -f $Matches[1], $Matches[2], $Matches[3]

$root = (Resolve-Path (Join-Path $PSScriptRoot '..\..')).Path
$dist = Join-Path $root 'dist'
$stage = Join-Path $dist 'msi'
$wixDir = Join-Path $dist 'wix'
$msi = Join-Path $dist "y2-remote_${Version}_amd64.msi"
$wixVersion = '5.0.2'
$packages = @{
  'wix'                          = 'f30ef0c74e2a986126539c5780be93ac24e8136eaf723b1937b26272703ae173'
  'wixtoolset.util.wixext'       = 'dda1cc1b4d3b2305b1246f167c6af6fcded5000be84b3bbff3dda4f442bf4740'
  'wixtoolset.firewall.wixext'   = 'c9a1c99afab82225127b34036b719dea6c98c451e21b341ae1c62a674d0ba5ef'
}

function Invoke-Checked([string]$File, [string[]]$Arguments) {
  & $File @Arguments
  if ($LASTEXITCODE -ne 0) { throw "$File failed with exit code $LASTEXITCODE" }
}

function Invoke-Signing([string[]]$Files) {
  if (-not $env:Y2_SIGN_SCRIPT) { return }
  & $env:Y2_SIGN_SCRIPT $Files
  foreach ($f in $Files) {
    $s = Get-AuthenticodeSignature -LiteralPath $f
    if ($s.Status -ne 'Valid') { throw "$f is not signed: $($s.Status)" }
  }
}

$wincap = Join-Path $root 'capture-win\out\y2-wincap.exe'
if (-not (Test-Path -LiteralPath $wincap)) { throw "$wincap is missing: run build.cmd release and build.cmd check in capture-win first" }

foreach ($d in $stage, $wixDir) { if (Test-Path -LiteralPath $d) { Remove-Item -LiteralPath $d -Recurse -Force } }
$services = Join-Path $stage 'services'
$files = Join-Path $stage 'files'
New-Item -ItemType Directory -Force -Path $services, $files, (Join-Path $files 'docs'), $wixDir | Out-Null

# The programs, with the flags of the Makefile
$env:CGO_ENABLED = '0'
$programs = @(
  @('gateway', './cmd/gateway', (Join-Path $services 'gateway.exe'), "-s -w -X main.version=$Version"),
  @('gateway', './cmd/y2-remotectl', (Join-Path $files 'y2-remotectl.exe'), '-s -w'),
  @('helper-windows', './cmd/helper-windows', (Join-Path $files 'helper-windows.exe'), '-s -w'),
  @('helper-windows', './cmd/y2-remote-launcher', (Join-Path $services 'y2-remote-launcher.exe'), '-s -w')
)
foreach ($p in $programs) {
  Push-Location (Join-Path $root $p[0])
  try { Invoke-Checked 'go' @('build', '-trimpath', '-buildvcs=false', '-ldflags', $p[3], '-o', $p[2], $p[1]) } finally { Pop-Location }
}
Copy-Item -LiteralPath $wincap -Destination $files

# The web client without its tests, and the documents in the layout of the repository (so that their links work)
Copy-Item -LiteralPath (Join-Path $root 'web') -Destination (Join-Path $files 'web') -Recurse
$webTest = Join-Path $files 'web\test'
if (Test-Path -LiteralPath $webTest) { Remove-Item -LiteralPath $webTest -Recurse -Force }
foreach ($f in 'README.md', 'README.ja.md', 'SECURITY.md', 'SECURITY.ja.md', 'LICENSE', 'NOTICE', 'THIRD_PARTY_LICENSES.md') {
  Copy-Item -LiteralPath (Join-Path $root $f) -Destination $files
}
Get-ChildItem -Path (Join-Path $root 'docs') -Filter '*.md' | Where-Object { $_.Name -notlike 'upstream-report-*' } |
  Copy-Item -Destination (Join-Path $files 'docs')

Invoke-Signing @(Get-ChildItem -Path $stage -Recurse -Filter '*.exe' | ForEach-Object { $_.FullName })

# WiX: the packages are checked, then used from the directory only (the NuGet configuration names no other source)
foreach ($id in $packages.Keys) {
  $nupkg = Join-Path $wixDir "$id.$wixVersion.nupkg"
  Invoke-WebRequest -UseBasicParsing -Uri "https://api.nuget.org/v3-flatcontainer/$id/$wixVersion/$id.$wixVersion.nupkg" -OutFile $nupkg
  if ((Get-FileHash -Algorithm SHA256 -LiteralPath $nupkg).Hash -ne $packages[$id]) { throw "$nupkg does not have the expected SHA-256" }
}
$nugetConfig = Join-Path $wixDir 'nuget.config'
Set-Content -LiteralPath $nugetConfig -Encoding UTF8 -Value @"
<?xml version="1.0" encoding="utf-8"?>
<configuration><packageSources><clear /><add key="checked" value="$wixDir" /></packageSources></configuration>
"@
$tool = Join-Path $wixDir 'tool'
Invoke-Checked 'dotnet' @('tool', 'install', 'wix', '--version', $wixVersion, '--tool-path', $tool, '--configfile', $nugetConfig)
$extensions = foreach ($e in 'Util', 'Firewall') {
  $id = "wixtoolset.$($e.ToLowerInvariant()).wixext"
  $zip = Join-Path $wixDir "$id.zip"
  Copy-Item -LiteralPath (Join-Path $wixDir "$id.$wixVersion.nupkg") -Destination $zip
  $dir = Join-Path $wixDir $id
  Expand-Archive -LiteralPath $zip -DestinationPath $dir
  '-ext'
  Join-Path $dir "wixext5\WixToolset.$e.wixext.dll"
}

$wix = Join-Path $tool 'wix.exe'
if (Test-Path -LiteralPath $msi) { Remove-Item -LiteralPath $msi -Force }
Invoke-Checked $wix (@('build', '-arch', 'x64') + $extensions + @(
    '-d', "StageDir=$stage", '-d', "MsiVersion=$msiVersion", '-d', "DisplayVersion=$Version",
    '-pdbtype', 'none', '-o', $msi, (Join-Path $PSScriptRoot 'y2-remote.wxs')))
Invoke-Checked $wix @('msi', 'validate', $msi)
Invoke-Signing @($msi)
Write-Output "built $msi"
