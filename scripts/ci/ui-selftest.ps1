<#
.SYNOPSIS
Live UI self-test on the GitHub windows-latest runner (stage 1c, task 11). It
installs the MSI built with the cargo feature `selftest`, starts
`zatvor-ui --autostart` and checks the budgets and behaviour of the real UI.
It installs software and sets the proxy, so it runs ONLY on GitHub's
disposable runners: it refuses unless CI=true and GITHUB_ACTIONS=true.

Checks: the daemon comes up through the UI; after 50 s hidden the UI tree's
private working set is at most 120 MB; 20 programmatic popup opens, measured
from outside by pixelwatch (screen pixels), have a median of at most 150 ms;
both pages report styles=ok and made no network request; a connect through the
UI's own API calls to the test server reaches Connected with the tray showing
Connected; a second zatvor-ui start and the tray's "Open panel" path open the
panel; "quit" (the tray's Quit) reverts the proxy and leaves none of the
processes of the UI's tree; no conhost.exe and no visible console window ever
belongs to that tree. Processes are only ever picked by the UI's own PID and
its descendants, never by name.

.PARAMETER Msi
The MSI built with `installer\build.ps1 -SelfTest`.

.PARAMETER Testserver
tools/testserver built with -tags systemtest.

.PARAMETER Xray
xray.exe for the test server.

.PARAMETER Pixelwatch
pixelwatch.exe (proto/ui/pixelwatch).

.PARAMETER Version
The version zatvord must report.

.PARAMETER OutDir
Where the results, the job summary text and logs go (default: ui-selftest-out).

.EXAMPLE
scripts\ci\ui-selftest.ps1 -Msi dist\zatvor-0.1.0-dev.7.msi -Testserver testserver.exe -Xray xray.exe -Pixelwatch pixelwatch.exe -Version 0.1.0-dev.7
#>
param(
    [Parameter(Mandatory)][string]$Msi,
    [Parameter(Mandatory)][string]$Testserver,
    [Parameter(Mandatory)][string]$Xray,
    [Parameter(Mandatory)][string]$Pixelwatch,
    [Parameter(Mandatory)][string]$Version,
    [string]$OutDir = 'ui-selftest-out'
)
$ErrorActionPreference = 'Stop'
if ($env:CI -ne 'true' -or $env:GITHUB_ACTIONS -ne 'true') {
    [Console]::Error.WriteLine('runs only on GitHub Actions runners (CI=true, GITHUB_ACTIONS=true): it installs software and sets the system proxy')
    exit 2
}
# Budgets (spec section 12).
$MaxWorkingSetMB = 120
$MaxPopupMedianMs = 150
$MaxZatvordMB = 60 # spec section 12: zatvord memory after a connect, as PRIVATE working set (the same measure as the UI budget); the total working set, which also counts the shared pages of the executable and DLLs, is recorded beside it
$HiddenSeconds = 50
$Opens = 20

# The daemon's live gate, the same way installer/test-msi.ps1 sets it: runner
# only, machine-level, removed in the finally block. Nothing shipped sets it.
$env:ZATVOR_ALLOW_LIVE = '1'
function Set-RunnerLiveGate([bool]$On) {
    if ($env:CI -ne 'true' -or $env:GITHUB_ACTIONS -ne 'true') { throw 'machine-level gate only on CI runners' }
    [Environment]::SetEnvironmentVariable('ZATVOR_ALLOW_LIVE', $(if ($On) { '1' } else { $null }), 'Machine')
    Stop-Service -Name msiserver -Force -ErrorAction SilentlyContinue
}
Remove-Item Env:ZATVOR_SAFE -ErrorAction SilentlyContinue

$Msi = (Resolve-Path $Msi).Path
$Testserver = (Resolve-Path $Testserver).Path
$Xray = (Resolve-Path $Xray).Path
$Pixelwatch = (Resolve-Path $Pixelwatch).Path
New-Item -ItemType Directory -Force -Path $OutDir | Out-Null
$OutDir = (Resolve-Path $OutDir).Path
# Not uploaded: the control directory and the test server's output hold the share link.
$Work = Join-Path $env:RUNNER_TEMP 'zatvor-selftest'
Remove-Item -LiteralPath $Work -Recurse -Force -ErrorAction SilentlyContinue
New-Item -ItemType Directory -Force -Path $Work | Out-Null

$InstallDir = Join-Path $env:ProgramFiles 'Zatvor'
$UserData = Join-Path $env:LOCALAPPDATA 'Zatvor'
$Inet = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Internet Settings'
$failures = New-Object System.Collections.Generic.List[string]
$results = [ordered]@{}
$summary = New-Object System.Collections.Generic.List[string]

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
function Wait-For([scriptblock]$Cond, [int]$Seconds, [string]$What) {
    $sw = [Diagnostics.Stopwatch]::StartNew()
    while ($sw.Elapsed.TotalSeconds -lt $Seconds) {
        if (& $Cond) { return $true }
        Start-Sleep -Milliseconds 250
    }
    Write-Host "timed out waiting for $What"
    $false
}
function Get-Arp {
    foreach ($root in 'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall', 'HKLM:\SOFTWARE\WOW6432Node\Microsoft\Windows\CurrentVersion\Uninstall') {
        foreach ($k in (Get-ChildItem -LiteralPath $root -ErrorAction SilentlyContinue)) {
            $p = Get-ItemProperty -LiteralPath $k.PSPath
            if ("$($p.DisplayName)" -eq 'Zatvor') { [pscustomobject]@{ Code = (Split-Path -Leaf $k.Name); Version = "$($p.DisplayVersion)" } }
        }
    }
}
function Invoke-Msiexec([string[]]$ArgList, [string]$Log) {
    $p = Start-Process -FilePath (Join-Path $env:SystemRoot 'System32\msiexec.exe') -ArgumentList ($ArgList + @('/qn', '/norestart', '/l*v', "`"$Log`"")) -Wait -PassThru
    $p.ExitCode
}

# ---- the UI's own process tree (by PID and parentage only, never by name) ----
Add-Type -TypeDefinition @'
using System;
using System.Collections.Generic;
using System.Runtime.InteropServices;
using System.Text;
public static class WinProbe {
    delegate bool EnumProc(IntPtr h, IntPtr l);
    [DllImport("user32.dll")] static extern bool EnumWindows(EnumProc p, IntPtr l);
    [DllImport("user32.dll")] static extern uint GetWindowThreadProcessId(IntPtr h, out uint pid);
    [DllImport("user32.dll")] static extern bool IsWindowVisible(IntPtr h);
    [DllImport("user32.dll", CharSet = CharSet.Unicode)] static extern int GetClassName(IntPtr h, StringBuilder s, int n);
    // "pid:class" of every visible console window (classic or pseudo) owned by one of pids.
    public static string[] VisibleConsoles(uint[] pids) {
        var set = new HashSet<uint>(pids);
        var found = new List<string>();
        EnumWindows((h, l) => {
            uint pid; GetWindowThreadProcessId(h, out pid);
            if (!set.Contains(pid) || !IsWindowVisible(h)) return true;
            var sb = new StringBuilder(256); GetClassName(h, sb, 256);
            var c = sb.ToString();
            if (c == "ConsoleWindowClass" || c == "PseudoConsoleWindow" || c == "CASCADIA_HOSTING_WINDOW_CLASS") found.Add(pid + ":" + c);
            return true;
        }, IntPtr.Zero);
        return found.ToArray();
    }
}
'@

function Get-Tree([int]$RootPid) {
    $all = @(Get-CimInstance Win32_Process)
    $byPid = @{}
    foreach ($p in $all) { $byPid[[int]$p.ProcessId] = $p }
    $out = New-Object System.Collections.Generic.List[object]
    if (-not $byPid.ContainsKey($RootPid)) { return @() }
    $seen = @{ $RootPid = $true }
    $queue = New-Object System.Collections.Queue
    $queue.Enqueue($byPid[$RootPid])
    while ($queue.Count -gt 0) {
        $cur = $queue.Dequeue()
        $out.Add($cur)
        foreach ($c in $all) {
            $cp = [int]$c.ProcessId
            if ($cp -eq 0 -or $seen.ContainsKey($cp) -or [int]$c.ParentProcessId -ne [int]$cur.ProcessId) { continue }
            if ($c.CreationDate -lt $cur.CreationDate) { continue } # a reused parent PID: the child is older than it
            $seen[$cp] = $true
            $queue.Enqueue($c)
        }
    }
    , $out.ToArray()
}
# Everything the UI tree ever contained: to prove at the end that none of it is left.
$everSeen = @{}
function Remember-Tree($tree) { foreach ($p in $tree) { $everSeen[[int]$p.ProcessId] = $p.CreationDate } }

function Test-NoConsole([int]$UiPid, [string]$When) {
    $tree = Get-Tree $UiPid
    Remember-Tree $tree
    $ids = [uint32[]]@($tree | ForEach-Object { [uint32]$_.ProcessId })
    # CREATE_NO_WINDOW (Task 6: how the UI starts zatvord) gives the supervisor a windowless
    # console host. That one conhost (its parent a zatvord of the tree) is expected; any
    # other conhost, or any visible console window, is a failure.
    $conhost = @($tree | Where-Object { $_.Name -eq 'conhost.exe' })
    $stray = @($conhost | Where-Object { $pp = $_.ParentProcessId; -not (@($tree | Where-Object { [int]$_.ProcessId -eq [int]$pp -and $_.Name -eq 'zatvord.exe' })) })
    if ($conhost.Count -gt 0) { Write-Host "  ${When}: $($conhost.Count) windowless console host(s) of zatvord (CREATE_NO_WINDOW)" }
    Check ($stray.Count -eq 0) "${When}: no conhost.exe in the UI's process tree besides the windowless host of the daemon ($($tree.Count) processes, $($stray.Count) other)"
    $vis = @([WinProbe]::VisibleConsoles($ids))
    Check ($vis.Count -eq 0) "${When}: no visible console window of the UI's process tree ($($vis -join ','))"
}

# ---- the control channel of the selftest build ----
function Send-Cmd([string]$Line, [int]$Timeout = 30) {
    $id = [guid]::NewGuid().ToString('N')
    $tmp = Join-Path $Work "$id.tmp"
    [IO.File]::WriteAllText($tmp, $Line, (New-Object Text.UTF8Encoding $false))
    Move-Item -LiteralPath $tmp -Destination (Join-Path $Work "$id.cmd")
    $outFile = Join-Path $Work "$id.out"
    if (-not (Wait-For { Test-Path -LiteralPath $outFile } $Timeout "the UI to answer '$(($Line -split ' ')[0])'")) { return $null }
    $o = Get-Content -LiteralPath $outFile -Raw | ConvertFrom-Json
    Remove-Item -LiteralPath $outFile -Force -ErrorAction SilentlyContinue
    $o
}

function Start-TestServer {
    $out = Join-Path $Work 'testserver.out.txt' # holds the share link: never printed, never uploaded
    $p = Start-Process -FilePath $Testserver -ArgumentList @('-xray', "`"$Xray`"", '-templates', "`"$(Join-Path $PSScriptRoot '..\..\testdata\e2e')`"") `
        -PassThru -WindowStyle Hidden -RedirectStandardOutput $out -RedirectStandardError (Join-Path $Work 'testserver.err.txt')
    $ok = Wait-For { (Test-Path $out) -and ((Get-Content $out -ErrorAction SilentlyContinue) -contains 'ready') } 90 'the test server'
    if (-not $ok) { throw 'the test server did not start' }
    $lines = @(Get-Content $out)
    [pscustomobject]@{ Process = $p; Link = $lines[0]; Echo = ($lines[1] -replace '^echo ', '') }
}

function Test-PageReport($Pages, [string]$Label) {
    $r = $Pages.$Label
    if ($null -eq $r) { Check $false "page '$Label' reported"; return }
    Check ($r.styles -eq 'ok') "page '$Label': styles=ok (background $($r.background), Onest loaded: $($r.fontLoaded))"
    Check (@($r.requests).Count -eq 0) "page '$Label': no network request ($(@($r.requests).Count))"
    Check ($r.cspViolations -eq 0) "page '$Label': no CSP violation ($($r.cspViolations))"
    Check ($r.root) "page '$Label': rendered its app"
}

$ts = $null
$ui = $null
$pw = $null
$arpCode = $null
try {
    Set-RunnerLiveGate $true
    $before = Get-ProxySnapshot
    "system proxy before install: $(Format-Snapshot $before)"
    if (@(Get-Arp).Count -gt 0 -or (Test-Path $InstallDir)) { throw 'the runner already has a Zatvor install' }
    Remove-Item -LiteralPath (Join-Path $UserData 'run') -Recurse -Force -ErrorAction SilentlyContinue

    # ---- install the selftest MSI ----
    Check ((Invoke-Msiexec @('/i', "`"$Msi`"") (Join-Path $OutDir 'install.log')) -eq 0) 'install of the selftest MSI succeeds'
    $arp = @(Get-Arp)
    $arpCode = if ($arp.Count -eq 1) { $arp[0].Code } else { $null }
    $uiExe = Join-Path $InstallDir 'zatvor-ui.exe'
    Check (Test-Path -LiteralPath $uiExe) 'zatvor-ui.exe is installed'
    $v = (& (Join-Path $InstallDir 'zatvord.exe') --version | Out-String).Trim()
    Check ($v -eq $Version) "zatvord --version is $Version (got '$v')"
    Check (-not (Test-Path (Join-Path $UserData 'run\api.json'))) 'no daemon is running before the UI starts'

    # ---- start the UI the way the Run key does ----
    $env:ZATVOR_SELFTEST_DIR = $Work
    $clock = [Diagnostics.Stopwatch]::StartNew()
    $ui = Start-Process -FilePath $uiExe -ArgumentList '--autostart' -PassThru
    Remove-Item Env:ZATVOR_SELFTEST_DIR
    $uiPid = $ui.Id

    $st = $null
    [void](Wait-For { $script:st = Send-Cmd 'status' 10; $null -ne $script:st -and $script:st.ok } 90 'the daemon to answer through the UI')
    $st = $script:st
    Check ($null -ne $st -and $st.ok) "the daemon came up through the UI (status ok, phase $($st.phase))"
    Check ((Test-Path (Join-Path $UserData 'run\api.json'))) 'the daemon published api.json'
    $daemonPid = [int]((Get-Content (Join-Path $UserData 'run\api.json') -Raw | ConvertFrom-Json).pid)
    $tree = Get-Tree $uiPid
    Remember-Tree $tree
    Check (@($tree | Where-Object { [int]$_.ProcessId -eq $daemonPid }).Count -eq 1) 'the daemon is a child of the UI (started by it)'
    $s0 = Send-Cmd 'state'
    Check ((-not $s0.popupVisible) -and (-not $s0.panelVisible)) '--autostart shows no window'
    Test-NoConsole $uiPid 'after start'

    # ---- hidden memory at 50 s ----
    $left = $HiddenSeconds - $clock.Elapsed.TotalSeconds
    if ($left -gt 0) { Start-Sleep -Seconds ([math]::Ceiling($left)) }
    $tree = Get-Tree $uiPid
    Remember-Tree $tree
    $ids = @($tree | ForEach-Object { [int]$_.ProcessId })
    $perf = @(Get-CimInstance Win32_PerfFormattedData_PerfProc_Process | Where-Object { $ids -contains [int]$_.IDProcess })
    $procs = foreach ($p in $perf) {
        [pscustomobject]@{ pid = [int]$p.IDProcess; name = $p.Name; privateWorkingSetMB = [math]::Round($p.WorkingSetPrivate / 1MB, 1) }
    }
    $sumMB = [math]::Round((($procs | Measure-Object -Property privateWorkingSetMB -Sum).Sum), 1)
    $results.hiddenPrivateWorkingSetMB = $sumMB
    $results.hiddenProcesses = @($procs)
    $procs | ForEach-Object { Write-Host ("  {0,6} {1,-28} {2,7} MB" -f $_.pid, $_.name, $_.privateWorkingSetMB) }
    Check ($perf.Count -ge 2 -and $sumMB -le $MaxWorkingSetMB) "hidden UI tree private working set $sumMB MB <= $MaxWorkingSetMB MB ($($perf.Count) processes, $([math]::Round($clock.Elapsed.TotalSeconds)) s after start)"
    $summary.Add("| hidden private working set (UI tree, $($perf.Count) processes) | $sumMB MB | <= $MaxWorkingSetMB MB |")

    # ---- 20 popup opens, measured from outside by pixelwatch ----
    $pixels = Join-Path $OutDir 'pixels.jsonl'
    $pw = Start-Process -FilePath $Pixelwatch -ArgumentList @('-watch', '-title', 'Zatvor', '-out', "`"$pixels`"", '-max', '60s') -PassThru -WindowStyle Hidden
    Start-Sleep -Seconds 2
    $samples = New-Object System.Collections.Generic.List[string]
    $notVisible = 0
    for ($i = 1; $i -le $Opens; $i++) {
        $r = Send-Cmd 'popup-open'
        if ($null -eq $r -or -not $r.ok) { $failures.Add("popup open $i failed"); continue }
        $samples.Add(('{"id":' + $i + ',"t0UnixNs":' + [string]$r.t0UnixNs + '}'))
        Start-Sleep -Milliseconds 800
        $s = Send-Cmd 'state'
        if (-not $s.popupVisible) { $notVisible++ }
        [void](Send-Cmd 'popup-hide')
        Start-Sleep -Milliseconds 500
    }
    Check ($notVisible -eq 0) "the popup was visible 800 ms after each of $Opens opens ($notVisible were not)"
    if ($i -eq $Opens + 1 -and $samples.Count -eq $Opens) {
        Test-PageReport ((Send-Cmd 'page').pages) 'popup'
    }
    $metrics = Join-Path $OutDir 'metrics.json'
    $json = '{"samples":[' + ([string]::Join(',', $samples.ToArray())) + ']}'
    [IO.File]::WriteAllText($metrics, $json, (New-Object Text.UTF8Encoding $false))
    Check (Wait-For { $pw.HasExited } 90 'pixelwatch to finish') 'pixelwatch finished'
    $screen = Join-Path $OutDir 'screen.json'
    & $Pixelwatch -analyze -metrics $metrics -pixels $pixels -out $screen | Out-Null
    $sc = Get-Content -LiteralPath $screen -Raw | ConvertFrom-Json
    $median = $sc.screenMsMedian
    $measured = [int]$sc.measured
    $results.popupMedianMs = $median
    $results.popupMinMs = $sc.screenMsMin
    $results.popupMaxMs = $sc.screenMsMax
    $results.popupMeasured = $measured
    $sc.samples | ForEach-Object { Write-Host ("  open {0,2}: {1}" -f $_.id, $_.screenMs) }
    # pwsh ConvertFrom-Json gives Int64 for a whole number (e.g. 40) and Double otherwise.
    Check (($median -is [double] -or $median -is [int] -or $median -is [long] -or $median -is [decimal]) -and $measured -ge ($Opens - 2) -and [double]$median -le $MaxPopupMedianMs) "popup open median $median ms <= $MaxPopupMedianMs ms ($measured of $Opens measured; min $($sc.screenMsMin), max $($sc.screenMsMax))"
    $summary.Add("| popup open from hidden, median of $measured (min $($sc.screenMsMin), max $($sc.screenMsMax)) | $median ms | <= $MaxPopupMedianMs ms |")

    # ---- connect through the UI's API calls to the test server ----
    $ts = Start-TestServer
    $linkFile = Join-Path $Work 'link.txt'
    [IO.File]::WriteAllText($linkFile, $ts.Link, (New-Object Text.UTF8Encoding $false))
    $c = Send-Cmd "link $linkFile" 150
    Check ($null -ne $c -and $c.ok) "import and connect through the UI core (step $($c.step), code $($c.code), phase $($c.phase))"
    $trayOk = Wait-For { (Send-Cmd 'state').tray -eq 'Connected' } 60 'the tray to show Connected'
    $s = Send-Cmd 'state'
    Check $trayOk "tray icon state is Connected (tray '$($s.tray)', tooltip '$($s.tooltip)')"
    $snap = Get-ProxySnapshot
    Check ($snap.ProxyEnable -eq 1 -and $snap.ProxyServer -like '127.0.0.1:*') "system proxy is Zatvor's mixed port ($(Format-Snapshot $snap))"
    try {
        $r = Invoke-WebRequest -UseBasicParsing -Proxy "http://$($snap.ProxyServer)" -Uri "http://$($ts.Echo)/ip" -TimeoutSec 20
        Check ($r.StatusCode -eq 200) 'a request through the system proxy reaches the echo via the test server'
    } catch { Check $false "a request through the system proxy ($($_.Exception.Message))" }
    Test-NoConsole $uiPid 'connected (xray running)'

    # ---- zatvord's own memory after a connect (the country table is loaded by now) ----
    # The daemon's processes are the zatvord.exe images inside the UI's own process
    # tree (found by parentage from the UI's PID), never looked up in the system by name.
    Start-Sleep -Seconds 10
    $dtree = Get-Tree $uiPid # an array returned as one object: enumerate it from a variable
    $dids = @($dtree | Where-Object { "$($_.Name)" -eq 'zatvord.exe' } | ForEach-Object { [int]$_.ProcessId })
    $dprocs = @(Get-CimInstance Win32_PerfFormattedData_PerfProc_Process | Where-Object { $dids -contains [int]$_.IDProcess })
    $dws = [math]::Round((($dprocs | Measure-Object -Property WorkingSet -Sum).Sum) / 1MB, 1)
    $dpriv = [math]::Round((($dprocs | Measure-Object -Property WorkingSetPrivate -Sum).Sum) / 1MB, 1)
    $results.zatvordWorkingSetMB = $dws
    $results.zatvordPrivateWorkingSetMB = $dpriv
    Write-Host "  zatvord after connect: $($dprocs.Count) process(es), working set $dws MB, private $dpriv MB"
    Check ($dprocs.Count -ge 1 -and $dpriv -le $MaxZatvordMB) "zatvord private working set after a connect $dpriv MB (total working set $dws MB) <= $MaxZatvordMB MB ($($dprocs.Count) process(es))"
    $summary.Add("| zatvord private working set after a connect (total working set $dws MB, $($dprocs.Count) process(es)) | $dpriv MB | <= $MaxZatvordMB MB |")

    # ---- the panel: second start, then the tray's Open panel ----
    Check (-not (Send-Cmd 'state').panelVisible) 'the panel is not open yet'
    $second = Start-Process -FilePath $uiExe -PassThru
    Check ($second.WaitForExit(30000)) 'the second zatvor-ui start exits (single instance)'
    Check (Wait-For { (Send-Cmd 'state').panelVisible } 20 'the panel to open') 'the second start opened the panel'
    $pagesOk = Wait-For { $null -ne (Send-Cmd 'page').pages.panel } 30 'the panel page report'
    Test-PageReport ((Send-Cmd 'page').pages) 'panel'
    [void](Send-Cmd 'panel-hide')
    Check (-not (Send-Cmd 'state').panelVisible) 'the panel is hidden again'
    $po = Send-Cmd 'panel-open'
    Check ($po.ok -and $po.panelVisible) 'the tray "Open panel" path opens the panel'
    Test-NoConsole $uiPid 'panel open'
    $results.pages = (Send-Cmd 'page').pages

    # ---- quit through the tray's Quit: reverts and leaves nothing ----
    $tree = Get-Tree $uiPid
    Remember-Tree $tree
    [void](Send-Cmd 'quit')
    Check ($ui.WaitForExit(40000)) 'the UI exited after quit'
    $gone = Wait-For {
        $alive = @(Get-CimInstance Win32_Process | Where-Object { $everSeen.ContainsKey([int]$_.ProcessId) -and $_.CreationDate -eq $everSeen[[int]$_.ProcessId] })
        $alive.Count -eq 0
    } 30 'the UI tree to be gone'
    $alive = @(Get-CimInstance Win32_Process | Where-Object { $everSeen.ContainsKey([int]$_.ProcessId) -and $_.CreationDate -eq $everSeen[[int]$_.ProcessId] })
    Check $gone "no process of the UI's tree is left ($($everSeen.Count) seen; left: $(($alive | ForEach-Object { $_.Name + ':' + $_.ProcessId }) -join ','))"
    $after = Get-ProxySnapshot
    Check ((Format-Snapshot $after) -eq (Format-Snapshot $before)) "quit restored the system proxy ($(Format-Snapshot $after))"
} catch {
    $failures.Add("exception: $($_.Exception.Message)")
    Write-Host "exception: $($_.Exception.Message)"
    Write-Host $_.ScriptStackTrace
} finally {
    if ($ui -and -not $ui.HasExited) { & taskkill.exe /F /T /PID $ui.Id | Out-Null }
    if ($pw -and -not $pw.HasExited) { Stop-Process -Id $pw.Id -Force -ErrorAction SilentlyContinue }
    if ($ts) { Stop-Process -Id $ts.Process.Id -Force -ErrorAction SilentlyContinue }
    try {
        if ($arpCode) { [void](Invoke-Msiexec @('/x', $arpCode) (Join-Path $OutDir 'uninstall.log')) }
    } catch { Write-Host "uninstall failed: $($_.Exception.Message)" }
    try { Set-RunnerLiveGate $false } catch { Write-Host "could not remove the machine-level ZATVOR_ALLOW_LIVE: $($_.Exception.Message)" }
    if ($failures.Count -gt 0) {
        $dl = Join-Path $UserData 'logs'
        if (Test-Path $dl) { Get-ChildItem $dl -File | ForEach-Object { Write-Host "::group::daemon $($_.Name)"; Get-Content $_.FullName -Tail 80; Write-Host '::endgroup::' } }
    }
    Remove-Item -LiteralPath $Work -Recurse -Force -ErrorAction SilentlyContinue
}

$results.failures = @($failures)
$results | ConvertTo-Json -Depth 6 | Set-Content -Encoding utf8 (Join-Path $OutDir 'results.json')
$md = @('### UI self-test (windows-latest)', '', '| check | measured | budget |', '|---|---|---|') + @($summary) + @('', $(if ($failures.Count -eq 0) { 'all checks passed' } else { "$($failures.Count) failure(s): " + ($failures -join '; ') }))
$md | Set-Content -Encoding utf8 (Join-Path $OutDir 'summary.md')
if ($env:GITHUB_STEP_SUMMARY) { $md | Add-Content -Encoding utf8 $env:GITHUB_STEP_SUMMARY }
if ($failures.Count -gt 0) {
    "`n$($failures.Count) failure(s):"
    $failures | ForEach-Object { "  - $_" }
    exit 1
}
"`nall checks passed"
exit 0
