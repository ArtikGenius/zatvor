<#
.SYNOPSIS
CI test of the Windows MSI and the portable zip (stage 1c, task 10). It
installs, upgrades, connects through a local test server in live mode and
uninstalls, so it runs ONLY on GitHub's disposable windows-latest runners:
it refuses unless CI=true and GITHUB_ACTIONS=true. It is never run on a
developer PC.

.PARAMETER Msi
The release MSI (the build under test).

.PARAMETER OldMsis
Two older-version MSIs (oldest first, e.g. 0.0.1 and 0.0.2) built from the
same payload: the second must upgrade the first in place (dev to dev), and
the release MSI the second (dev to release).

.PARAMETER Testserver
tools/testserver built with -tags systemtest (see its package comment).

.PARAMETER Xray
xray.exe for the test server.

.PARAMETER Version
The version zatvord must report (the release version, e.g. 0.1.0-dev.7).

.PARAMETER Zip
The portable safe-only zip (optional).

.PARAMETER LogDir
Where msiexec and daemon logs go (default: msi-test-logs).

.EXAMPLE
installer\test-msi.ps1 -Msi dist\zatvor-0.1.0-dev.7.msi -OldMsis dist\test\zatvor-0.0.1.msi,dist\test\zatvor-0.0.2.msi -Testserver testserver.exe -Xray xray.exe -Version 0.1.0-dev.7 -Zip dist\zatvor-portable-safe-0.1.0-dev.7.zip
#>
param(
    [Parameter(Mandatory)][string]$Msi,
    [Parameter(Mandatory)][string[]]$OldMsis,
    [Parameter(Mandatory)][string]$Testserver,
    [Parameter(Mandatory)][string]$Xray,
    [Parameter(Mandatory)][string]$Version,
    [string]$Zip,
    [string]$LogDir = 'msi-test-logs'
)
$ErrorActionPreference = 'Stop'
if ($env:CI -ne 'true' -or $env:GITHUB_ACTIONS -ne 'true') {
    [Console]::Error.WriteLine('runs only on GitHub Actions runners (CI=true, GITHUB_ACTIONS=true): it installs and removes software')
    exit 2
}
# The live-mode gate of the system tests (ADR 0004, internal/systest): this
# is a CI runner, so live may be allowed. The MSI build is live by itself.
$env:ZATVOR_ALLOW_LIVE = '1'
# The MSI's uninstall action runs in the Windows Installer service, which does
# not see this process's environment, and the system tests of the dev builds
# still need ZATVOR_ALLOW_LIVE. So, on this disposable runner only, the
# variable is also set machine-wide here and removed again in the finally
# block (scenario C removes it to prove the MSI build needs none). Nothing
# shipped (MSI, build.ps1, the binaries) sets it.
function Set-RunnerLiveGate([bool]$On) {
    if ($env:CI -ne 'true' -or $env:GITHUB_ACTIONS -ne 'true') { throw 'machine-level gate only on CI runners' }
    [Environment]::SetEnvironmentVariable('ZATVOR_ALLOW_LIVE', $(if ($On) { '1' } else { $null }), 'Machine')
    # a stopped service starts again with the current machine environment
    Stop-Service -Name msiserver -Force -ErrorAction SilentlyContinue
}
Remove-Item Env:ZATVOR_SAFE -ErrorAction SilentlyContinue

$Msi = (Resolve-Path $Msi).Path
$OldMsis = @($OldMsis | ForEach-Object { (Resolve-Path $_).Path })
if ($OldMsis.Count -ne 2) { throw "-OldMsis wants two MSIs, got $($OldMsis.Count)" }
$Testserver = (Resolve-Path $Testserver).Path
$Xray = (Resolve-Path $Xray).Path
New-Item -ItemType Directory -Force -Path $LogDir | Out-Null
$LogDir = (Resolve-Path $LogDir).Path

$InstallDir = Join-Path $env:ProgramFiles 'Zatvor'
$UserData = Join-Path $env:LOCALAPPDATA 'Zatvor'
$Inet = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Internet Settings'
$RunKey = 'HKLM:\Software\Microsoft\Windows\CurrentVersion\Run'
$failures = New-Object System.Collections.Generic.List[string]

function Check([bool]$Ok, [string]$What) {
    if ($Ok) { Write-Host "ok   $What" } else { Write-Host "FAIL $What"; $failures.Add($What) }
}

function Get-ProxySnapshot {
    $p = Get-ItemProperty -LiteralPath $Inet
    [ordered]@{
        ProxyEnable   = [int]$(if ($null -ne $p.ProxyEnable) { $p.ProxyEnable } else { 0 })
        ProxyServer   = "$($p.ProxyServer)"
        ProxyOverride = "$($p.ProxyOverride)"
        AutoConfigURL = "$($p.AutoConfigURL)"
    }
}
function Format-Snapshot($s) { ($s.GetEnumerator() | ForEach-Object { "$($_.Key)=$($_.Value)" }) -join '; ' }

function Get-Arp {
    foreach ($root in 'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall', 'HKLM:\SOFTWARE\WOW6432Node\Microsoft\Windows\CurrentVersion\Uninstall') {
        foreach ($k in (Get-ChildItem -LiteralPath $root -ErrorAction SilentlyContinue)) {
            $p = Get-ItemProperty -LiteralPath $k.PSPath
            if ("$($p.DisplayName)" -eq 'Zatvor') { [pscustomobject]@{ Code = (Split-Path -Leaf $k.Name); Version = "$($p.DisplayVersion)" } }
        }
    }
}

function Get-MachinePathEntries {
    ([Environment]::GetEnvironmentVariable('Path', 'Machine') -split ';') | Where-Object { $_ } | ForEach-Object { $_.TrimEnd('\') }
}

function Invoke-Msiexec([string[]]$ArgList, [string]$Log) {
    $p = Start-Process -FilePath (Join-Path $env:SystemRoot 'System32\msiexec.exe') -ArgumentList ($ArgList + @('/qn', '/norestart', '/l*v', "`"$Log`"")) -Wait -PassThru
    $p.ExitCode
}
function Install-Msi([string]$Path, [string]$Name) { Invoke-Msiexec @('/i', "`"$Path`"") (Join-Path $LogDir "$Name.log") }
function Uninstall-Zatvor([string]$Name) {
    $arp = @(Get-Arp)
    if ($arp.Count -ne 1) { throw "want one ARP entry to uninstall, found $($arp.Count)" }
    Invoke-Msiexec @('/x', $arp[0].Code) (Join-Path $LogDir "$Name.log")
}

# A new process would read the machine PATH from the registry: do the same.
function Update-SessionPath {
    $env:Path = [Environment]::GetEnvironmentVariable('Path', 'Machine') + ';' + [Environment]::GetEnvironmentVariable('Path', 'User')
}

function Wait-For([scriptblock]$Cond, [int]$Seconds, [string]$What) {
    $sw = [Diagnostics.Stopwatch]::StartNew()
    while ($sw.Elapsed.TotalSeconds -lt $Seconds) {
        if (& $Cond) { return $true }
        Start-Sleep -Milliseconds 250
    }
    Write-Host "timed out waiting for $What"
    $false
}

function Start-Daemon([string]$Name) {
    $exe = Join-Path $InstallDir 'zatvord.exe'
    $p = Start-Process -FilePath $exe -PassThru -WindowStyle Hidden `
        -RedirectStandardOutput (Join-Path $LogDir "$Name.out.log") -RedirectStandardError (Join-Path $LogDir "$Name.err.log")
    $ok = Wait-For { Test-Path -LiteralPath (Join-Path $UserData 'run\api.json') } 60 'the daemon to publish api.json'
    if (-not $ok) { throw 'the installed daemon did not start' }
    $p
}

function Start-TestServer {
    $out = Join-Path $LogDir 'testserver.out.txt'
    $p = Start-Process -FilePath $Testserver -ArgumentList @('-xray', "`"$Xray`"", '-templates', "`"$(Join-Path $PSScriptRoot '..\testdata\e2e')`"") `
        -PassThru -WindowStyle Hidden -RedirectStandardOutput $out -RedirectStandardError (Join-Path $LogDir 'testserver.err.txt')
    $ok = Wait-For { (Test-Path $out) -and ((Get-Content $out -ErrorAction SilentlyContinue) -contains 'ready') } 90 'the test server'
    if (-not $ok) { throw 'the test server did not start' }
    $lines = @(Get-Content $out)
    [pscustomobject]@{ Process = $p; Link = $lines[0]; Echo = ($lines[1] -replace '^echo ', '') }
}

function Show-Logs {
    foreach ($f in Get-ChildItem -LiteralPath $LogDir -File -ErrorAction SilentlyContinue) {
        if ($f.Name -like 'testserver.out*') { continue } # holds the share link
        Write-Host "::group::$($f.Name)"
        if ($f.Name -like '*.log' -and (Get-Content -LiteralPath $f.FullName -TotalCount 1) -match 'Verbose logging') {
            # An msiexec log is long: keep the lines about our actions.
            Select-String -LiteralPath $f.FullName -Pattern 'Zatvor(Uninstall|Cleanup|Helper)|uninstall-cleanup|Action start|Return value [^1]|CustomAction|error|1603|1722' |
                Select-Object -First 80 | ForEach-Object { $_.Line }
        } else {
            Get-Content -LiteralPath $f.FullName -Tail 60 -ErrorAction SilentlyContinue
        }
        Write-Host '::endgroup::'
    }
    $dl = Join-Path $UserData 'logs'
    if (Test-Path $dl) { Get-ChildItem $dl -File | ForEach-Object { Write-Host "::group::daemon $($_.Name)"; Get-Content $_.FullName -Tail 80; Write-Host '::endgroup::' } }
}

function Assert-Gone([string]$When) {
    Check (-not (Test-Path -LiteralPath $InstallDir)) "${When}: install directory is gone"
    Check ($null -eq (Get-ItemProperty -LiteralPath $RunKey -Name Zatvor -ErrorAction SilentlyContinue)) "${When}: Run value is gone"
    Check (-not (@(Get-MachinePathEntries) -contains $InstallDir.TrimEnd('\'))) "${When}: machine PATH has no Zatvor entry"
    Check (@(Get-Arp).Count -eq 0) "${When}: no ARP entry"
    Check (Test-Path -LiteralPath $UserData) "${When}: user data (%LOCALAPPDATA%\Zatvor) kept"
    # Processes running from the install directory (by image path, never by
    # name: the test server's own xray.exe runs from elsewhere).
    $inDir = { @(Get-Process -ErrorAction SilentlyContinue | Where-Object { -not $_.HasExited -and "$($_.Path)" -like "$InstallDir\*" }) }
    # a daemon that was asked to quit may still be on its way out when msiexec returns
    [void](Wait-For { (& $inDir).Count -eq 0 } 20 "the processes of the install directory to exit")
    $left = & $inDir
    Check ($left.Count -eq 0) "${When}: no process of the install directory left ($(($left | ForEach-Object { "$($_.Id) $($_.Path) started $($_.StartTime.ToString('HH:mm:ss'))" }) -join '; '))"
}

# Connects the installed daemon to the test server and returns its mixed address (the registry proxy).
function Connect-ThroughTestServer($ts) {
    $cli = Join-Path $InstallDir 'zatvor.exe'
    $added = $ts.Link | & $cli add 2>&1 | Out-String
    Check ($LASTEXITCODE -eq 0) 'zatvor add (test server link)'
    if ($LASTEXITCODE -ne 0) { throw 'zatvor add failed' }
    $profiles = (& $cli profiles --json | Out-String) | ConvertFrom-Json
    $id = @($profiles.profiles)[0].id
    if (-not $id) { throw 'no profile after add' }
    & $cli connect $id | Out-Host
    Check ($LASTEXITCODE -eq 0) 'zatvor connect'
    if ($LASTEXITCODE -ne 0) { throw 'zatvor connect failed' }
    $snap = Get-ProxySnapshot
    Check ($snap.ProxyEnable -eq 1 -and $snap.ProxyServer -like '127.0.0.1:*') "system proxy is Zatvor's mixed port ($(Format-Snapshot $snap))"
    $snap.ProxyServer
}

# ---- helpers of scenario D (the helper service and its WFP blocks) ----
# Our WFP provider (internal/helper/wfp/ids.go ProviderID).
$OurProvider = '{5a7a7f0e-2ef6-40af-9059-38fa45889436}'

# The filters of our provider in the dump of `netsh wfp show filters`, one
# line each ("filterKey name layer"), or $null when there is no dump. Only
# the <filters> section counts: the dump also lists providers and sublayers,
# and our provider and sublayer exist (with no filter) from the helper's
# first start on, so a plain count of <providerKey> is 2 on a clean install.
function Get-OurFilters {
    $f = Join-Path $LogDir 'wfp-filters.xml'
    Remove-Item -LiteralPath $f -Force -ErrorAction SilentlyContinue
    & netsh.exe wfp show filters file="$f" *> $null
    if (-not (Test-Path -LiteralPath $f)) { return $null }
    try { $doc = [xml][IO.File]::ReadAllText($f) } catch { Write-Host "wfp dump unreadable: $($_.Exception.Message)"; return $null }
    $items = @($doc.SelectNodes('//filters/item') | Where-Object { $null -ne $_ -and "$($_.providerKey)".Trim() -eq $OurProvider })
    , [string[]]@($items | ForEach-Object { "$($_.filterKey) $($_.displayData.name) $($_.layerKey)" })
}
# The number of our filters (-1: no dump); the keys are kept in
# $script:OurFilterKeys for messages (Format-OurFilters).
$script:OurFilterKeys = @()
function Get-OurFilterCount {
    $fl = Get-OurFilters
    if ($null -eq $fl) { $script:OurFilterKeys = @(); return -1 }
    $script:OurFilterKeys = $fl
    $fl.Count
}
function Format-OurFilters { if ($script:OurFilterKeys.Count -eq 0) { 'none' } else { $script:OurFilterKeys -join '; ' } }

function Get-HelperService { Get-Service -Name ZatvorHelper -ErrorAction SilentlyContinue }

function Get-LocalAddress {
    $u = New-Object Net.Sockets.UdpClient
    try { $u.Connect('192.0.2.1', 9); $u.Client.LocalEndPoint.Address.ToString() } finally { $u.Close() }
}

# A listener on addr:0 that answers every connection with a short HTTP "ok".
# Runs in its own runspace; returns the port and what is needed to stop it.
function Start-LanListener([string]$Addr) {
    $l = New-Object Net.Sockets.TcpListener ([Net.IPAddress]::Parse($Addr)), 0
    $l.Start()
    $rs = [runspacefactory]::CreateRunspace()
    $rs.Open()
    $ps = [powershell]::Create()
    $ps.Runspace = $rs
    [void]$ps.AddScript({
        param($l)
        $resp = [Text.Encoding]::ASCII.GetBytes("HTTP/1.1 200 OK`r`nContent-Length: 2`r`nConnection: close`r`n`r`nok")
        while ($true) {
            try { $c = $l.AcceptTcpClient() } catch { break }
            try {
                $c.ReceiveTimeout = 2000
                $st = $c.GetStream()
                $buf = New-Object byte[] 4096
                [void]$st.Read($buf, 0, $buf.Length)
                $st.Write($resp, 0, $resp.Length)
                $st.Flush()
            } catch {} finally { $c.Close() }
        }
    }).AddArgument($l)
    [void]$ps.BeginInvoke()
    [pscustomobject]@{ Port = $l.LocalEndpoint.Port; Listener = $l; Ps = $ps; Runspace = $rs }
}
function Stop-LanListener($x) {
    if (-not $x) { return }
    try { $x.Listener.Stop() } catch {}
    try { $x.Ps.Dispose(); $x.Runspace.Dispose() } catch {}
}

# 0 means the connection worked; 7 (cannot connect) and 28 (timeout) are blocks.
function Invoke-CurlCopy([string]$Exe, [string]$Url, [string]$Proxy) {
    $a = @('-s', '-o', 'NUL', '--max-time', '5')
    if ($Proxy) { $a += @('-x', "http://$Proxy") } else { $a += @('--noproxy', '*') }
    & $Exe @a $Url *> $null
    $LASTEXITCODE
}

function Invoke-DaemonApi([string]$Method, [string]$Path, $Body) {
    $d = Get-Content -Raw -LiteralPath (Join-Path $UserData 'run\api.json') | ConvertFrom-Json
    $tok = (Get-Content -Raw -LiteralPath (Join-Path $UserData 'run\token')).Trim()
    $args2 = @{ Method = $Method; Uri = "http://127.0.0.1:$($d.port)$Path"; Headers = @{ Authorization = "Bearer $tok" }; NoProxy = $true; TimeoutSec = 20 }
    if ($null -ne $Body) { $args2.Body = ($Body | ConvertTo-Json -Depth 10); $args2.ContentType = 'application/json' }
    Invoke-RestMethod @args2
}

# The protection view as JSON, for diagnostics while the daemon still runs.
function Show-ProtectionView([string]$Where) {
    Write-Host "::group::protection view ($Where)"
    try { (Invoke-DaemonApi 'GET' '/v1/protection' $null | ConvertTo-Json -Depth 8) | Out-Host } catch { Write-Host "protection: $($_.Exception.Message)" }
    $dl = Join-Path $UserData 'logs\zatvord.log'
    if (Test-Path -LiteralPath $dl) { Write-Host '--- zatvord.log (last 150 lines)'; Get-Content -LiteralPath $dl -Tail 150 | Out-Host }
    $hl = Join-Path $env:ProgramData 'Zatvor\helper\helper.log'
    if (Test-Path -LiteralPath $hl) { Write-Host '--- helper.log (last 80 lines)'; Get-Content -LiteralPath $hl -Tail 80 | Out-Host }
    Write-Host '::endgroup::'
}

function Show-DDiag([string]$Where) {
    Write-Host "::group::scenario D diagnostics ($Where)"
    $svc = Get-HelperService
    Write-Host "service ZatvorHelper: $(if ($svc) { $svc.Status } else { 'absent' })"
    & sc.exe query ZatvorHelper 2>&1 | Out-Host
    & sc.exe qfailure ZatvorHelper 2>&1 | Out-Host
    $cli = Join-Path $InstallDir 'zatvor.exe'
    if (Test-Path -LiteralPath $cli) { Write-Host '--- zatvor status'; & $cli status 2>&1 | Out-Host }
    $n = Get-OurFilterCount
    Write-Host "filters of our provider: $n ($(Format-OurFilters))"
    try { Write-Host '--- protection'; (Invoke-DaemonApi 'GET' '/v1/protection' $null | ConvertTo-Json -Depth 8) | Out-Host } catch { Write-Host "protection: $($_.Exception.Message)" }
    Get-ChildItem (Join-Path $env:ProgramData 'Zatvor\helper') -ErrorAction SilentlyContinue | ForEach-Object { Write-Host "helper dir: $($_.Name)" }
    Write-Host '::endgroup::'
}

$ts = $null
$ui = $null
$lan = $null
$dCopyDir = $null
$dHold = $null
try {
    Set-RunnerLiveGate $true
    $before = Get-ProxySnapshot
    "system proxy before install: $(Format-Snapshot $before)"
    if ($null -ne (Get-ItemProperty -LiteralPath $RunKey -Name Zatvor -ErrorAction SilentlyContinue) -or @(Get-Arp).Count -gt 0 -or (Test-Path $InstallDir)) {
        throw 'the runner already has a Zatvor install'
    }

    # ---- install, then upgrade in place: dev to dev, dev to release ----
    # The MSI version of the release under test (build.ps1: dev builds are 0.0.<run>).
    $relVer = if ($Version -match '-dev\.(\d+)$') { "0.0.$($Matches[1])" } else { $Version }
    Check ((Install-Msi $OldMsis[0] 'install-old') -eq 0) 'install of the oldest MSI succeeds'
    Check (@(Get-Arp).Count -eq 1) "one ARP entry after the first install ($(@(Get-Arp).Count))"
    Check ((Install-Msi $OldMsis[1] 'upgrade-dev') -eq 0) 'dev to dev upgrade succeeds'
    $arp = @(Get-Arp)
    Check ($arp.Count -eq 1 -and $arp[0].Version -eq '0.0.2') "dev to dev: one ARP entry, version 0.0.2 ($($arp.Count): $(($arp | ForEach-Object { $_.Version }) -join ','))"
    Check ((Install-Msi $Msi 'upgrade') -eq 0) 'upgrade to the release MSI succeeds'
    $arp = @(Get-Arp)
    Check ($arp.Count -eq 1 -and $arp[0].Version -eq $relVer) "dev to release: one ARP entry, version $relVer ($($arp.Count): $(($arp | ForEach-Object { $_.Version }) -join ','))"
    Check ((Install-Msi $OldMsis[0] 'downgrade') -ne 0) 'installing an older MSI over the newer one is refused'
    Check (@(Get-Arp).Count -eq 1) 'still one ARP entry after the refused downgrade'

    # ---- what the install put on the machine ----
    foreach ($f in 'zatvor-ui.exe', 'zatvord.exe', 'zatvor.exe', 'zatvor-helper.exe', 'xray.exe', 'xray-pin.json', 'NOTICE', 'LICENSE',
                   'geo\roscomvpn-geoip.dat', 'geo\roscomvpn-geosite.dat', 'geo\v2fly-geoip.dat', 'geo\v2fly-geosite.dat', 'geo\sources.json') {
        Check (Test-Path -LiteralPath (Join-Path $InstallDir $f)) "installed file $f"
    }
    $run = (Get-ItemProperty -LiteralPath $RunKey -Name Zatvor -ErrorAction SilentlyContinue).Zatvor
    Check ($run -eq "`"$InstallDir\zatvor-ui.exe`" --autostart") "Run value is the UI with --autostart ($run)"
    Check (@(Get-MachinePathEntries) -contains $InstallDir.TrimEnd('\')) 'machine PATH has the install directory'
    Check (Test-Path -LiteralPath (Join-Path $env:ProgramData 'Microsoft\Windows\Start Menu\Programs\Zatvor.lnk')) 'Start-menu shortcut Zatvor'
    Update-SessionPath
    $found = Get-Command zatvord -ErrorAction SilentlyContinue
    Check ($null -ne $found -and $found.Source -eq (Join-Path $InstallDir 'zatvord.exe')) 'zatvord is found on PATH'
    $ver = (& zatvord --version | Out-String).Trim()
    Check ($ver -eq $Version) "zatvord --version from PATH is $Version (got '$ver')"
    $mode = (& zatvord --print-mode | Out-String).Trim()
    Check ($mode -eq 'live (build default)') "the MSI build is live by default (got '$mode')"

    # ---- scenario A: a connected daemon, uninstall quits it and restores the proxy ----
    $ts = Start-TestServer
    $daemon = Start-Daemon 'daemon-a'
    $server = Connect-ThroughTestServer $ts
    # The UI runs during the uninstall, as it does for a real user (Run key).
    # It is started from the installed path; --autostart opens no window.
    $ui = Start-Process -FilePath (Join-Path $InstallDir 'zatvor-ui.exe') -ArgumentList '--autostart' -PassThru
    Start-Sleep -Seconds 5
    Check (-not $ui.HasExited) 'A: the UI is running before the uninstall'
    try {
        $r = Invoke-WebRequest -UseBasicParsing -Proxy "http://$server" -Uri "http://$($ts.Echo)/ip" -TimeoutSec 20
        Check ($r.StatusCode -eq 200) 'a request through the system proxy reaches the echo via the test server'
    } catch { Check $false "a request through the system proxy ($($_.Exception.Message))" }
    Check ((Uninstall-Zatvor 'uninstall-a') -eq 0) 'uninstall with a connected daemon succeeds'
    Copy-Item -LiteralPath (Join-Path $env:TEMP 'zatvor-uninstall-cleanup.log') -Destination (Join-Path $LogDir 'uninstall-cleanup-a.txt') -ErrorAction SilentlyContinue
    Check ($ui.WaitForExit(20000)) 'A: the UI exited by itself (closed through the product)'
    Assert-Gone 'A'
    $after = Get-ProxySnapshot
    Check ((Format-Snapshot $after) -eq (Format-Snapshot $before)) "A: system proxy equals the one before install ($(Format-Snapshot $after))"
    Stop-Process -Id $daemon.Id -Force -ErrorAction SilentlyContinue

    # ---- scenario B: the daemon was killed with the proxy ours; uninstall reverts the journal ----
    Check ((Install-Msi $Msi 'install-b') -eq 0) 'B: fresh install of the release MSI'
    Remove-Item -LiteralPath (Join-Path $UserData 'run\api.json') -Force -ErrorAction SilentlyContinue
    $daemon = Start-Daemon 'daemon-b'
    [void](Connect-ThroughTestServer $ts)
    & taskkill.exe /F /T /PID $daemon.Id | Out-Host # the supervisor and its child at once: nothing reverts
    Start-Sleep -Seconds 2
    $stuck = Get-ProxySnapshot
    Check ($stuck.ProxyEnable -eq 1 -and $stuck.ProxyServer -like '127.0.0.1:*') "B: the killed daemon left the proxy set ($(Format-Snapshot $stuck))"
    Check ((Uninstall-Zatvor 'uninstall-b') -eq 0) 'B: uninstall with no daemon succeeds'
    Copy-Item -LiteralPath (Join-Path $env:TEMP 'zatvor-uninstall-cleanup.log') -Destination (Join-Path $LogDir 'uninstall-cleanup-b.txt') -ErrorAction SilentlyContinue
    Assert-Gone 'B'
    $after = Get-ProxySnapshot
    Check ((Format-Snapshot $after) -eq (Format-Snapshot $before)) "B: system proxy equals the one before install ($(Format-Snapshot $after))"

    # ---- scenario C: a real machine has no ZATVOR_ALLOW_LIVE ----
    # The MSI build is a live build by itself (safemode.LiveBuild, linked by build.ps1), so
    # "zatvord --revert-only --live" must succeed without the variable and the uninstall must
    # take the live journal path, not the safe fallback. The variable is removed machine-level
    # (CI runner only, restored below and in finally) and from this process.
    Check ((Install-Msi $Msi 'install-c') -eq 0) 'C: fresh install of the release MSI'
    Remove-Item -LiteralPath (Join-Path $UserData 'run\api.json') -Force -ErrorAction SilentlyContinue
    try {
        Set-RunnerLiveGate $false
        Remove-Item Env:ZATVOR_ALLOW_LIVE -ErrorAction SilentlyContinue
        $installed = Join-Path $InstallDir 'zatvord.exe'
        if (Test-Path -LiteralPath $installed) {
            & $installed --revert-only --live *> $null
            Check ($LASTEXITCODE -eq 0) "C: zatvord --revert-only --live succeeds without ZATVOR_ALLOW_LIVE (exit $LASTEXITCODE)"
        }
        Check ((Uninstall-Zatvor 'uninstall-c') -eq 0) 'C: uninstall succeeds without ZATVOR_ALLOW_LIVE on the machine'
        Copy-Item -LiteralPath (Join-Path $env:TEMP 'zatvor-uninstall-cleanup.log') -Destination (Join-Path $LogDir 'uninstall-cleanup-c.txt') -ErrorAction SilentlyContinue
        $cleanup = Get-Content -LiteralPath (Join-Path $LogDir 'uninstall-cleanup-c.txt') -ErrorAction SilentlyContinue | Out-String
        Check ($cleanup -notmatch 'reverting the safe journal only') 'C: the cleanup reverted the live journal (no safe fallback)'
    } finally {
        $env:ZATVOR_ALLOW_LIVE = '1'
        Set-RunnerLiveGate $true
    }
    Assert-Gone 'C'
    $after = Get-ProxySnapshot
    Check ((Format-Snapshot $after) -eq (Format-Snapshot $before)) "C: system proxy equals the one before install ($(Format-Snapshot $after))"

    # ---- scenario D: the helper service, WFP blocks, end to end ----
    # The MSI installs and starts ZatvorHelper; with protection on in tunnel
    # (system proxy) mode a copy of curl.exe, protected by exact path, reaches
    # only loopback (our proxy); the block outlives the daemon (killed) and
    # goes away with the uninstall.
    $failuresBeforeD = $failures.Count
    Check ((Install-Msi $Msi 'install-d') -eq 0) 'D: fresh install of the release MSI'
    try {
        Check (Test-Path -LiteralPath (Join-Path $InstallDir 'zatvor-helper.exe')) 'D: zatvor-helper.exe is installed next to zatvord.exe'
        $svc = Get-HelperService
        Check ($null -ne $svc) 'D: service ZatvorHelper is installed'
        if ($svc) { try { $svc.WaitForStatus('Running', [TimeSpan]::FromSeconds(30)) } catch {} ; $svc.Refresh() }
        Check ($svc -and $svc.Status -eq 'Running') "D: service ZatvorHelper is running ($(if ($svc) { $svc.Status } else { 'absent' }))"
        $cfg = (& sc.exe qc ZatvorHelper 2>&1 | Out-String)
        Check ($cfg -match 'AUTO_START' -and $cfg -match 'LocalSystem') 'D: the service starts automatically as LocalSystem'
        $fail = (& sc.exe qfailure ZatvorHelper 2>&1 | Out-String)
        Check (([regex]::Matches($fail, 'RESTART -- Delay = 5000 milliseconds')).Count -ge 3) 'D: failure actions restart after 5 s three times'
        $n = Get-OurFilterCount
        Check ($n -eq 0) "D: no filters of our provider right after the install ($n$(if ($n -ne 0) { ": $(Format-OurFilters)" }))"

        Remove-Item -LiteralPath (Join-Path $UserData 'run\api.json') -Force -ErrorAction SilentlyContinue
        $daemon = Start-Daemon 'daemon-d'
        $server = Connect-ThroughTestServer $ts
        $cli = Join-Path $InstallDir 'zatvor.exe'
        $helperOk = Wait-For { ((& $cli status 2>&1 | Out-String) -match '(?m)^helper:\s+ok\b') } 40 'zatvor status: helper ok'
        Check $helperOk 'D: zatvor status shows "helper: ok"'

        # a copy of curl.exe under a unique name: the only program ever blocked
        $dCopyDir = Join-Path $env:RUNNER_TEMP ('zatvor-d-' + [guid]::NewGuid().ToString('N').Substring(0, 8))
        New-Item -ItemType Directory -Force -Path $dCopyDir | Out-Null
        $copy = Join-Path $dCopyDir ('c' + [guid]::NewGuid().ToString('N').Substring(0, 8) + '.exe')
        Copy-Item -LiteralPath (Join-Path $env:SystemRoot 'System32\curl.exe') -Destination $copy
        $addr = Get-LocalAddress
        $lan = Start-LanListener $addr
        $url = "http://${addr}:$($lan.Port)/"
        "D: listener $url, curl copy $copy, proxy $server"
        Check ((Invoke-CurlCopy $copy $url $null) -eq 0) 'D: before protection the copy reaches the listener directly'
        $preProxy = Invoke-CurlCopy $copy $url $server
        Check ($preProxy -eq 0) "D: before protection the copy reaches the listener through the proxy (curl exit $preProxy)"

        # A second protected copy that keeps running (ping.exe on loopback,
        # one echo a second): a group with a running process is checked and
        # reaches "ok", and the view can show its app at proxy_only. The
        # curl copy alone runs only for seconds at a time, so the group would
        # sit idle or in "checking" while the curl checks run.
        $holder = Join-Path $dCopyDir ('p' + [guid]::NewGuid().ToString('N').Substring(0, 8) + '.exe')
        Copy-Item -LiteralPath (Join-Path $env:SystemRoot 'System32\PING.EXE') -Destination $holder
        $holderName = Split-Path -Leaf $holder
        # -NoNewWindow: no console of its own, so no conhost.exe child (a
        # child outside the app's folder is never in the block, and the app
        # would not read proxy_only)
        $dHold = Start-Process -FilePath $holder -ArgumentList @('-n', '3600', '127.0.0.1') -PassThru -NoNewWindow -RedirectStandardOutput (Join-Path $dCopyDir 'ping.out')

        # protection on, mode tunnel (system proxy), group by exact path. The
        # rule allows every exit address, so the group is ok while connected
        # and stays at proxy-only: a group that is not ok would be cut (D1,
        # D2), and a cut also closes loopback to our proxy's ports.
        $cur = (Invoke-DaemonApi 'GET' '/v1/settings' $null).protection
        $cur.enabled = $true
        $cur.mode = 'tunnel'
        $cur.groups = @(@{ id = 'dtest'; name = 'dtest'; apps = @(@{ path = $copy }, @{ path = $holder }); rule = @{ tunnelOnly = $true; countries = @(); cidrs = @('0.0.0.0/0', '::/0') } })
        [void](Invoke-DaemonApi 'PUT' '/v1/protection' $cur)
        $held = Wait-For { try { $v = Invoke-DaemonApi 'GET' '/v1/protection' $null; @($v.groups | Where-Object { $_.id -eq 'dtest' -and $_.level -eq 'proxy-only' }).Count -eq 1 } catch { $false } } 40 'the helper to confirm proxy-only for the group'
        Check $held 'D: the helper confirmed the proxy-only block for the group'
        $dGroup = {
            try { @((Invoke-DaemonApi 'GET' '/v1/protection' $null).groups | Where-Object { $_.id -eq 'dtest' })[0] } catch { $null }
        }
        $groupOk = Wait-For {
            $g = & $dGroup
            $null -ne $g -and "$($g.state)" -eq 'ok' -and "$($g.level)" -eq 'proxy-only' -and
                @($g.apps | Where-Object { ("$($_.id)" -eq "path:$holder" -or "$($_.name)" -eq $holderName) -and "$($_.status)" -eq 'proxy_only' }).Count -eq 1
        } 90 'the group to be ok with the running copy at proxy_only'
        $g = & $dGroup
        $ha = if ($null -ne $g) { @($g.apps | Where-Object { ("$($_.id)" -eq "path:$holder" -or "$($_.name)" -eq $holderName) })[0] } else { $null }
        Check $groupOk "D: the group is ok and the running copy is held at proxy-only (state $($g.state), reason $($g.reason), level $($g.level), app $($ha.status), $($ha.procs) process(es))"
        $n = Get-OurFilterCount
        Check ($n -gt 0) "D: filters of our provider exist ($n)"
        Check ((Invoke-CurlCopy $copy $url $null) -in 7, 28) 'D: the protected copy cannot reach the primary-IPv4 listener directly'
        $viaProxy = Invoke-CurlCopy $copy $url $server
        $g = & $dGroup
        Check ($viaProxy -eq 0) "D: the protected copy reaches the listener through the proxy (curl exit $viaProxy; group state $($g.state), level $($g.level))"
        # the daemon is killed next: dump its view now if anything failed so far
        if ($failures.Count -gt $failuresBeforeD) { Show-ProtectionView 'scenario D, before the daemon is killed' }

        # the block outlives the daemon
        & taskkill.exe /F /T /PID $daemon.Id | Out-Host
        Start-Sleep -Seconds 2
        Check ((Get-HelperService).Status -eq 'Running') 'D: the helper service still runs after the daemon was killed'
        Check ((Invoke-CurlCopy $copy $url $null) -in 7, 28) 'D: still blocked after the daemon was killed'
        Check ((Get-OurFilterCount) -gt 0) 'D: our filters are still there after the daemon was killed'

        # uninstall: service gone, zero filters, direct access again
        Check ((Uninstall-Zatvor 'uninstall-d') -eq 0) 'D: uninstall succeeds'
        Copy-Item -LiteralPath (Join-Path $env:TEMP 'zatvor-uninstall-cleanup.log') -Destination (Join-Path $LogDir 'uninstall-cleanup-d.txt') -ErrorAction SilentlyContinue
        $gone = Wait-For { $null -eq (Get-HelperService) } 20 'the service to be removed'
        Check $gone 'D: service ZatvorHelper is gone after the uninstall'
        $n = Get-OurFilterCount
        Check ($n -eq 0) "D: zero filters of our provider after the uninstall ($n$(if ($n -ne 0) { ": $(Format-OurFilters)" }))"
        Check ((Invoke-CurlCopy $copy $url $null) -eq 0) 'D: after the uninstall the copy reaches the listener directly'
        Assert-Gone 'D'
        $after = Get-ProxySnapshot
        Check ((Format-Snapshot $after) -eq (Format-Snapshot $before)) "D: system proxy equals the one before install ($(Format-Snapshot $after))"
    } catch {
        $failures.Add("D exception: $($_.Exception.Message)")
        Write-Host "D exception: $($_.Exception.Message)"
        Write-Host $_.ScriptStackTrace
    }
    if ($failures.Count -gt $failuresBeforeD) { Show-DDiag 'after scenario D' }
    Stop-LanListener $lan
    $lan = $null
    if ($dHold -and -not $dHold.HasExited) { Stop-Process -Id $dHold.Id -Force -ErrorAction SilentlyContinue; [void]$dHold.WaitForExit(10000) }
    $dHold = $null
    if ($dCopyDir) { Remove-Item -LiteralPath $dCopyDir -Recurse -Force -ErrorAction SilentlyContinue }
    # leave nothing behind for the portable test, even when D failed half way
    if (@(Get-Arp).Count -gt 0) { [void](Uninstall-Zatvor 'uninstall-d-cleanup') }
    if ($null -ne (Get-HelperService)) { & sc.exe stop ZatvorHelper *> $null; & sc.exe delete ZatvorHelper *> $null }
    [void](Get-OurFilterCount)

    # ---- the portable zip: safe-only, changes nothing ----
    if ($Zip) {
        $dir = Join-Path $env:RUNNER_TEMP 'zatvor-portable'
        Remove-Item -LiteralPath $dir -Recurse -Force -ErrorAction SilentlyContinue
        Expand-Archive -LiteralPath (Resolve-Path $Zip).Path -DestinationPath $dir
        foreach ($f in 'zatvor-ui.exe', 'zatvord.exe', 'zatvor.exe', 'xray.exe', 'README-ru.txt', 'geo\roscomvpn-geoip.dat') {
            Check (Test-Path -LiteralPath (Join-Path $dir $f)) "portable file $f"
        }
        Check (-not (Test-Path -LiteralPath (Join-Path $dir 'zatvor-helper.exe'))) 'portable zip has no zatvor-helper.exe'
        $mode = (& (Join-Path $dir 'zatvord.exe') --print-mode | Out-String).Trim()
        Check ($mode -eq 'safe (build default)') "portable build is safe (got '$mode')"
        $out = & (Join-Path $dir 'zatvord.exe') --live --print-mode 2>&1 | Out-String
        Check ($LASTEXITCODE -eq 2) "portable build refuses --live even with ZATVOR_ALLOW_LIVE=1 (exit $LASTEXITCODE)"
        Check ((Get-ProxySnapshot | ForEach-Object { Format-Snapshot $_ }) -eq (Format-Snapshot $before)) 'system proxy unchanged by the portable build'
        Check ($null -eq (Get-ItemProperty -LiteralPath $RunKey -Name Zatvor -ErrorAction SilentlyContinue)) 'portable build wrote no Run value'
    }
} catch {
    $failures.Add("exception: $($_.Exception.Message)")
    Write-Host "exception: $($_.Exception.Message)"
    Write-Host $_.ScriptStackTrace
} finally {
    try { Set-RunnerLiveGate $false } catch { Write-Host "could not remove the machine-level ZATVOR_ALLOW_LIVE: $($_.Exception.Message)" }
    if ($ui -and -not $ui.HasExited) { Stop-Process -Id $ui.Id -Force -ErrorAction SilentlyContinue }
    Stop-LanListener $lan
    if ($dHold -and -not $dHold.HasExited) { Stop-Process -Id $dHold.Id -Force -ErrorAction SilentlyContinue }
    if ($ts) { Stop-Process -Id $ts.Process.Id -Force -ErrorAction SilentlyContinue }
    if ($failures.Count -gt 0) { Show-Logs }
}
if ($failures.Count -gt 0) {
    "`n$($failures.Count) failure(s):"
    $failures | ForEach-Object { "  - $_" }
    exit 1
}
"`nall checks passed"
exit 0
