<#
.SYNOPSIS
Builds the Windows release files of Zatvor: the MSI (live build) and the
portable zip (safe-only build), with SHA256SUMS. Run by the package-windows
CI job; it only builds, it installs nothing.

.PARAMETER Version
Release version: a tag (v0.1.0, 0.1.0) or 0.1.0-dev.<run>. The MSI gets the
numeric form (0.1.0, and 0.1.0.<run> for a dev version).

.PARAMETER Out
Output directory (default dist).

.PARAMETER XrayDir
Directory with xray.exe (tools/xrayfetch -platform windows-amd64 output).

.PARAMETER GeoDir
Directory with the geo files (tools/geofetch output).

.PARAMETER TestMsiVersions
Extra MSI versions (MSI form x.y.z, lower than the release) built from the same live payload into <Out>\test (for
the upgrade test; never released).

.PARAMETER SelfTest
Builds zatvor-ui with the cargo feature `selftest` (hooks for
scripts/ci/ui-selftest.ps1). Only for the CI self-test job: it refuses a
release version (a tag), so a released build never carries the feature.

.EXAMPLE
installer\build.ps1 -Version 0.1.0-dev.7 -TestMsiVersions 0.0.1,0.0.2
#>
param(
    [Parameter(Mandatory)][string]$Version,
    [string]$Out = 'dist',
    [string]$XrayDir = 'third_party/xray/bin/windows-amd64',
    [string]$GeoDir = 'third_party/geo/files',
    [string[]]$TestMsiVersions = @(),
    [switch]$SelfTest
)
$ErrorActionPreference = 'Stop'
$root = (Resolve-Path (Join-Path $PSScriptRoot '..')).Path
Set-Location $root

function Invoke-Native([string]$What, [scriptblock]$Block) {
    & $Block
    if ($LASTEXITCODE -ne 0) { throw "$What failed with exit code $LASTEXITCODE" }
}

# 0.1.0 or v0.1.0 -> MSI 0.1.0; 0.1.0-dev.12 -> MSI 0.0.12. Windows Installer
# ignores the 4th field when comparing for upgrades, so the CI run number is
# the 3rd: dev builds upgrade each other in place, and every release (>= 0.1.0)
# is newer than any dev build (the run number stays below 65536).
$Version = $Version.TrimStart('v')
if ($SelfTest -and $Version -notmatch '-dev\.\d+$') { throw '-SelfTest builds are dev builds only (x.y.z-dev.N), never a release' }
if ($Version -notmatch '^(\d+)\.(\d+)\.(\d+)(?:-dev\.(\d+))?$') { throw "bad version '$Version' (want x.y.z or x.y.z-dev.N)" }
$msiVersion = "$($Matches[1]).$($Matches[2]).$($Matches[3])"
if ($Matches[4]) {
    if ([int]$Matches[4] -gt 65535) { throw "run number $($Matches[4]) does not fit the MSI version" }
    $msiVersion = "0.0.$($Matches[4])"
}

$Out = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($Out)
Remove-Item -LiteralPath $Out -Recurse -Force -ErrorAction SilentlyContinue
New-Item -ItemType Directory -Force -Path $Out | Out-Null
$xray = Join-Path $XrayDir 'xray.exe'
foreach ($f in @($xray, (Join-Path $GeoDir 'sources.json'))) { if (-not (Test-Path -LiteralPath $f)) { throw "missing $f (run tools/xrayfetch and tools/geofetch first)" } }

# 1. The page and the Tauri core (one zatvor-ui.exe for both packages).
Push-Location ui
try {
    Invoke-Native 'npm ci' { npm ci }
    if ($SelfTest) { Invoke-Native 'tauri build (selftest)' { npm run tauri -- build --no-bundle --features selftest } }
    else { Invoke-Native 'tauri build' { npm run tauri -- build --no-bundle } }
} finally { Pop-Location }
$uiExe = Join-Path $root 'ui/src-tauri/target/release/zatvor-ui.exe'
if (-not (Test-Path -LiteralPath $uiExe)) { throw "tauri build did not produce $uiExe" }

# 2. The Go binaries, once per build mode (ADR 0004 "Release builds").
function New-Payload([string]$Name, [string]$BuildDefault) {
    $dir = Join-Path $Out $Name
    New-Item -ItemType Directory -Force -Path (Join-Path $dir 'geo') | Out-Null
    $env:GOOS = 'windows'; $env:GOARCH = 'amd64'; $env:CGO_ENABLED = '0'
    $ld = "-s -w -X github.com/ArtikGenius/zatvor/internal/safemode.buildDefault=$BuildDefault -X main.version=$Version"
    # Only the MSI (live) payload is a live build: it passes the daemon's liveGate without ZATVOR_ALLOW_LIVE.
    if ($BuildDefault -eq 'live') { $ld += ' -X github.com/ArtikGenius/zatvor/internal/safemode.liveBuild=1' }
    $ldCli = '-s -w'
    if ($BuildDefault -eq 'live') { $ldCli += ' -X github.com/ArtikGenius/zatvor/internal/safemode.liveBuild=1' }
    Invoke-Native "go build zatvord ($BuildDefault)" { go build -trimpath -ldflags $ld -o (Join-Path $dir 'zatvord.exe') ./cmd/zatvord }
    # The helper service is MSI-only (the portable zip has none): the live payload alone carries it.
    if ($BuildDefault -eq 'live') { Invoke-Native 'go build zatvor-helper' { go build -trimpath -ldflags $ldCli -o (Join-Path $dir 'zatvor-helper.exe') ./cmd/zatvor-helper } }
    Invoke-Native 'go build zatvor' { go build -trimpath -ldflags $ldCli -o (Join-Path $dir 'zatvor.exe') ./cmd/zatvor }
    Copy-Item -LiteralPath $uiExe -Destination (Join-Path $dir 'zatvor-ui.exe')
    Copy-Item -LiteralPath $xray -Destination (Join-Path $dir 'xray.exe')
    Copy-Item -LiteralPath 'third_party/xray/pin.json' -Destination (Join-Path $dir 'xray-pin.json')
    foreach ($g in 'roscomvpn-geoip.dat', 'roscomvpn-geosite.dat', 'v2fly-geoip.dat', 'v2fly-geosite.dat', 'sources.json') {
        Copy-Item -LiteralPath (Join-Path $GeoDir $g) -Destination (Join-Path (Join-Path $dir 'geo') $g)
    }
    Copy-Item -LiteralPath 'NOTICE', 'LICENSE' -Destination $dir
    $dir
}
$live = New-Payload 'payload-live' 'live'
$safe = New-Payload 'payload-safe' 'safe-only'

# 3. The MSI (and the test MSIs of other versions from the same payload).
function New-Msi([string]$MsiVer, [string]$Path) {
    New-Item -ItemType Directory -Force -Path (Split-Path -Parent $Path) | Out-Null
    Invoke-Native "wix build $MsiVer" { wix build installer/zatvor.wxs -arch x64 -ext WixToolset.Util.wixext -d "Version=$MsiVer" -d "SrcDir=$live" -o $Path }
}
$msi = Join-Path $Out "zatvor-$Version.msi"
New-Msi $msiVersion $msi
foreach ($v in $TestMsiVersions) { New-Msi $v (Join-Path (Join-Path $Out 'test') "zatvor-$v.msi") }

# 4. The portable safe-only zip.
Copy-Item -LiteralPath 'installer/portable/README-ru.txt' -Destination $safe
$zip = Join-Path $Out "zatvor-portable-safe-$Version.zip"
Compress-Archive -Path (Join-Path $safe '*') -DestinationPath $zip -CompressionLevel Optimal

# 5. SHA256SUMS (two spaces, the sha256sum format).
$sums = foreach ($f in $msi, $zip) { '{0}  {1}' -f (Get-FileHash -LiteralPath $f -Algorithm SHA256).Hash.ToLowerInvariant(), (Split-Path -Leaf $f) }
[IO.File]::WriteAllText((Join-Path $Out 'SHA256SUMS'), ($sums -join "`n") + "`n", (New-Object Text.UTF8Encoding $false))
Get-Content (Join-Path $Out 'SHA256SUMS')
"msi version $msiVersion"
