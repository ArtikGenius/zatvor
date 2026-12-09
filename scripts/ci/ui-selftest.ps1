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
Connected; K1 (stage 2, task 15): with a protection rule Exe
"msedgewebview2.exe" and a copy of the testguard helper child under that name,
a disconnect freezes the copy and none of our own WebView2 processes (thread
states from the process table), and the popup still opens within 150 ms; a
second zatvor-ui start and the tray's "Open panel" path open the panel; "quit"
(the tray's Quit) reverts the proxy and leaves none of the processes of the
UI's tree; no conhost.exe and no visible console window ever belongs to that
tree. Then the idle budgets (spec section 12): zatvord started alone (no UI
subscribed), connected, protection on with every group ok, 10 minutes idle:
CPU below 0.5 % and private working set at most 60 MB, in the job summary.

Processes are only ever picked by the UI's own PID and its descendants, or
are the helper children this script started, never by name. The one look by
name is read only: before the rule Exe "msedgewebview2.exe" is enabled, every
msedgewebview2.exe on the runner is listed, and if any is neither our own
WebView2 (--user-data-dir %LOCALAPPDATA%\dev.zatvor.ui\EBWebView) nor the
copy, the step fails with a message instead of enabling the rule.

.PARAMETER Msi
The MSI built with `installer\build.ps1 -SelfTest`.

.PARAMETER Testserver
tools/testserver built with -tags systemtest.

.PARAMETER Xray
xray.exe for the test server.

.PARAMETER Pixelwatch
pixelwatch.exe (proto/ui/pixelwatch).

.PARAMETER GuardChild
The testguard helper child (internal/proc/testguard/child): the processes the
protection steps let the daemon freeze are copies of it this script starts.

.PARAMETER Version
The version zatvord must report.

.PARAMETER OutDir
Where the results, the job summary text and logs go (default: ui-selftest-out).

.EXAMPLE
scripts\ci\ui-selftest.ps1 -Msi dist\zatvor-0.1.0-dev.7.msi -Testserver testserver.exe -Xray xray.exe -Pixelwatch pixelwatch.exe -GuardChild guard-child.exe -Version 0.1.0-dev.7
#>
param(
    [Parameter(Mandatory)][string]$Msi,
    [Parameter(Mandatory)][string]$Testserver,
    [Parameter(Mandatory)][string]$Xray,
    [Parameter(Mandatory)][string]$Pixelwatch,
    [Parameter(Mandatory)][string]$GuardChild,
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
$FrozenOpens = 10 # K1: popup opens while the rule Exe "msedgewebview2.exe" holds a frozen copy
$MaxIdleCpuPercent = 0.5 # spec section 12: zatvord idle CPU, protection on, all ok, no UI subscribed
$IdleMinutes = 10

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
$GuardChild = (Resolve-Path $GuardChild).Path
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

# ---- popup opens, measured from outside by pixelwatch ----
# Opens the popup Count times (the tray click's call), each time checks it is
# visible after 800 ms, and returns pixelwatch's screen times.
function Measure-PopupOpens([int]$Count, [string]$Tag, [int]$MaxSeconds) {
    $pixels = Join-Path $OutDir "pixels$Tag.jsonl"
    # Start hidden: a notice (a freeze, for one) may have shown the popup, and
    # popup-open toggles.
    [void](Send-Cmd 'popup-hide')
    Start-Sleep -Milliseconds 500
    $script:pw = Start-Process -FilePath $Pixelwatch -ArgumentList @('-watch', '-title', 'Zatvor', '-out', "`"$pixels`"", '-max', "${MaxSeconds}s") -PassThru -WindowStyle Hidden
    Start-Sleep -Seconds 2
    $samples = New-Object System.Collections.Generic.List[string]
    $notVisible = 0
    for ($i = 1; $i -le $Count; $i++) {
        $r = Send-Cmd 'popup-open'
        if ($null -eq $r -or -not $r.ok) { $failures.Add("popup open $i$Tag failed"); continue }
        $samples.Add(('{"id":' + $i + ',"t0UnixNs":' + [string]$r.t0UnixNs + '}'))
        Start-Sleep -Milliseconds 800
        $s = Send-Cmd 'state'
        if (-not $s.popupVisible) { $notVisible++ }
        [void](Send-Cmd 'popup-hide')
        Start-Sleep -Milliseconds 500
    }
    $metrics = Join-Path $OutDir "metrics$Tag.json"
    $json = '{"samples":[' + ([string]::Join(',', $samples.ToArray())) + ']}'
    [IO.File]::WriteAllText($metrics, $json, (New-Object Text.UTF8Encoding $false))
    Check (Wait-For { $script:pw.HasExited } ($MaxSeconds + 30) 'pixelwatch to finish') "pixelwatch finished$Tag"
    $screen = Join-Path $OutDir "screen$Tag.json"
    & $Pixelwatch -analyze -metrics $metrics -pixels $pixels -out $screen | Out-Null
    $sc = Get-Content -LiteralPath $screen -Raw | ConvertFrom-Json
    $sc.samples | ForEach-Object { Write-Host ("  open {0,2}: {1}" -f $_.id, $_.screenMs) }
    [pscustomobject]@{
        Median = $sc.screenMsMedian; Min = $sc.screenMsMin; Max = $sc.screenMsMax; Measured = [int]$sc.measured
        NotVisible = $notVisible; Complete = ($samples.Count -eq $Count)
    }
}
# pwsh ConvertFrom-Json gives Int64 for a whole number (e.g. 40) and Double otherwise.
function Test-Number($v) { $v -is [double] -or $v -is [int] -or $v -is [long] -or $v -is [decimal] }

# ---- the testguard helper child: the only processes the protection steps let the daemon freeze ----
# The helper writes the token this script made to its own handshake directory,
# then counts in a file every 50 ms; it exits when its stdin (held here) closes.
# It is built for the GUI subsystem (ci.yml), so it has no console host child.
function Start-GuardChild([string]$Exe, [string[]]$ArgList) {
    $tok = [guid]::NewGuid().ToString('N')
    $dir = Join-Path $Work ('guard-' + [guid]::NewGuid().ToString('N'))
    New-Item -ItemType Directory -Force -Path $dir | Out-Null
    $psi = New-Object Diagnostics.ProcessStartInfo
    $psi.FileName = $Exe
    foreach ($a in $ArgList) { $psi.ArgumentList.Add($a) }
    $psi.UseShellExecute = $false
    $psi.RedirectStandardInput = $true
    $psi.CreateNoWindow = $true
    $psi.Environment['ZATVOR_TEST_TOKEN'] = $tok
    $psi.Environment['ZATVOR_GUARD_DIR'] = $dir
    $p = [Diagnostics.Process]::Start($psi)
    $hs = Join-Path $dir 'handshake'
    $ok = Wait-For { (Test-Path -LiteralPath $hs) -and ("$(Get-Content -LiteralPath $hs -Raw -ErrorAction SilentlyContinue)".Trim() -eq $tok) } 30 'the helper child handshake'
    if (-not $ok) { throw "the helper child $Exe did not start" }
    $p
}
function Stop-GuardChild($P) {
    if ($null -eq $P -or $P.HasExited) { return }
    try { $P.StandardInput.Close() } catch {}
    try { $P.Kill() } catch {}
    [void]$P.WaitForExit(10000)
}
function Read-Counter([string]$Path) {
    $t = "$(Get-Content -LiteralPath $Path -Raw -ErrorAction SilentlyContinue)".Trim()
    if ($t -match '^\d+$') { [int]$t } else { -1 }
}
# Whether a counter moves within 2 s (its process runs).
function Test-Counting([string]$Path) {
    $a = Read-Counter $Path
    Wait-For { (Read-Counter $Path) -gt $a } 2 "counter $(Split-Path -Leaf $Path) to move"
}

# Thread suspend counts, read only: the thread list comes from the process
# table (System.Diagnostics.Process reads it with NtQuerySystemInformation),
# each thread's suspend count from NtQueryInformationThread(ThreadSuspendCount)
# on a query-only handle. NtSuspendProcess (how the daemon freezes) raises the
# count of every thread, also of one that waits in the kernel, which the wait
# reason "Suspended" alone does not show. Held: threads with a count of 1 or
# more; Unread: threads whose count could not be read (one that just exited);
# WaitSuspended: threads the process table shows waiting suspended.
Add-Type -TypeDefinition @'
using System;
using System.Runtime.InteropServices;
public static class ThreadProbe {
    [DllImport("kernel32.dll", SetLastError = true)] static extern IntPtr OpenThread(uint access, bool inherit, uint tid);
    [DllImport("kernel32.dll")] static extern bool CloseHandle(IntPtr h);
    [DllImport("ntdll.dll")] static extern int NtQueryInformationThread(IntPtr h, int cls, out uint info, int len, IntPtr retLen);
    const int ThreadSuspendCount = 35;
    // The suspend count of thread tid, or -1 when it cannot be read.
    public static int SuspendCount(uint tid) {
        foreach (uint access in new uint[] { 0x0800, 0x0040 }) { // THREAD_QUERY_LIMITED_INFORMATION, THREAD_QUERY_INFORMATION
            IntPtr h = OpenThread(access, false, tid);
            if (h == IntPtr.Zero) continue;
            uint n;
            int st = NtQueryInformationThread(h, ThreadSuspendCount, out n, 4, IntPtr.Zero);
            CloseHandle(h);
            if (st == 0) return (int)n;
        }
        return -1;
    }
}
'@
function Get-ThreadStates([int]$ProcId) {
    $p = Get-Process -Id $ProcId -ErrorAction SilentlyContinue
    if ($null -eq $p) { return $null }
    $threads = @($p.Threads)
    $held = 0; $unread = 0
    foreach ($t in $threads) {
        $n = [ThreadProbe]::SuspendCount([uint32]$t.Id)
        if ($n -lt 0) { $unread++ } elseif ($n -gt 0) { $held++ }
    }
    $waitSusp = @($threads | Where-Object { $_.ThreadState -eq [Diagnostics.ThreadState]::Wait -and $_.WaitReason -eq [Diagnostics.ThreadWaitReason]::Suspended }).Count
    [pscustomobject]@{ Pid = $ProcId; Threads = $threads.Count; Held = $held; Unread = $unread; WaitSuspended = $waitSusp }
}
# Frozen: every thread whose count could be read is held (and at least one was read).
function Test-Frozen($S) { $null -ne $S -and ($S.Threads - $S.Unread) -ge 1 -and $S.Held -eq ($S.Threads - $S.Unread) }
# Untouched: no thread held and none waiting suspended.
function Test-Untouched($S) { $null -ne $S -and $S.Held -eq 0 -and $S.WaitSuspended -eq 0 }
function Format-Threads($S) { "$($S.Held) of $($S.Threads) threads with a suspend count, $($S.Unread) unread, $($S.WaitSuspended) waiting suspended" }

# Our own WebView2: the msedgewebview2.exe processes of the UI's tree.
function Get-OwnWebViews([int]$UiPid) {
    $tree = Get-Tree $UiPid # an array returned as one object: enumerate it from a variable
    , @($tree | Where-Object { "$($_.Name)" -eq 'msedgewebview2.exe' } | ForEach-Object { [int]$_.ProcessId })
}
# Read only: every msedgewebview2.exe on the runner that is neither one of
# ours (its command line carries our --user-data-dir) nor the test copy. A
# rule by that name must not be enabled while one runs: it would be frozen.
function Get-ForeignWebViews([int]$UiPid, [int]$CopyPid, [string]$WvDir) {
    $inTree = @{}
    $tree = Get-Tree $UiPid
    foreach ($p in $tree) { $inTree[[int]$p.ProcessId] = $true }
    $flags = @(('--user-data-dir=' + $WvDir).ToLowerInvariant(), ('--user-data-dir="' + $WvDir + '"').ToLowerInvariant())
    $out = New-Object System.Collections.Generic.List[string]
    foreach ($p in @(Get-CimInstance Win32_Process -Filter "Name='msedgewebview2.exe'")) {
        $id = [int]$p.ProcessId
        if ($id -eq $CopyPid) { continue }
        $cmd = "$($p.CommandLine)".ToLowerInvariant()
        if (@($flags | Where-Object { $cmd.Contains($_) }).Count -gt 0) { continue }
        $out.Add("pid $id (parent $($p.ParentProcessId), in the UI's tree: $($inTree.ContainsKey($id)), command line: $(if ($p.CommandLine) { 'without our --user-data-dir' } else { 'unreadable' }))")
    }
    , $out.ToArray()
}
function Get-ProtectionView {
    $r = Send-Cmd 'protection'
    if ($null -eq $r -or -not $r.ok) { return $null }
    $r.view
}
function Set-Protection($Settings) {
    $f = Join-Path $Work ([guid]::NewGuid().ToString('N') + '.json')
    [IO.File]::WriteAllText($f, ($Settings | ConvertTo-Json -Depth 8 -Compress), (New-Object Text.UTF8Encoding $false))
    Send-Cmd "protection-put $f"
}
# OnProblem (stage 3a, D1): "block" is the default with the helper installed
# (a failed check cuts the group's network, nothing is frozen); K1 asks for
# "freeze" to test the stage 2 freeze, then "block" in a short phase of its own.
function New-Protection([bool]$Enabled, $Groups, [string]$OnProblem = 'block') {
    [ordered]@{ enabled = $Enabled; mode = 'tunnel'; keepFrozen = $false; onQuit = 'close'; onProblem = $OnProblem; closeAfterSec = 600; groups = @($Groups); trusted = @() }
}

# ---- the daemon alone (idle budgets): its own API with its token, no UI ----
function Invoke-Daemon([string]$Method, [string]$Path, $Body) {
    $info = Get-Content -LiteralPath (Join-Path $UserData 'run\api.json') -Raw | ConvertFrom-Json
    $tok = "$(Get-Content -LiteralPath (Join-Path $UserData 'run\token') -Raw)".Trim()
    $req = @{ Method = $Method; Uri = "http://127.0.0.1:$($info.port)/v1/$Path"; Headers = @{ Authorization = "Bearer $tok" }; TimeoutSec = 180; NoProxy = $true }
    if ($null -ne $Body) { $req.Body = ($Body | ConvertTo-Json -Depth 8 -Compress); $req.ContentType = 'application/json' }
    Invoke-RestMethod @req
}
# CPU time (s) and private working set (MB) summed over the zatvord images of a tree.
function Get-ZatvordUsage([int]$RootPid) {
    $tree = Get-Tree $RootPid # an array returned as one object: enumerate it from a variable
    $ids = @($tree | Where-Object { "$($_.Name)" -eq 'zatvord.exe' } | ForEach-Object { [int]$_.ProcessId })
    $cpu = 0.0
    foreach ($id in $ids) { $p = Get-Process -Id $id -ErrorAction SilentlyContinue; if ($p) { $cpu += $p.TotalProcessorTime.TotalSeconds } }
    $perf = @(Get-CimInstance Win32_PerfFormattedData_PerfProc_Process | Where-Object { $ids -contains [int]$_.IDProcess })
    [pscustomobject]@{ Pids = $ids; CpuSeconds = $cpu; PrivateMB = [math]::Round((($perf | Measure-Object -Property WorkingSetPrivate -Sum).Sum) / 1MB, 1) }
}

$ts = $null
$ui = $null
$pw = $null
$arpCode = $null
$copy = $null      # the K1 copy of the helper child
$k1On = $false     # the K1 rule is enabled (turned off again in finally if a check threw)
$idle = $null      # zatvord started alone for the idle budgets
$idleChild = $null # the helper child the idle budgets' group protects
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
    $m = Measure-PopupOpens $Opens '' 60
    Check ($m.NotVisible -eq 0) "the popup was visible 800 ms after each of $Opens opens ($($m.NotVisible) were not)"
    if ($m.Complete) {
        Test-PageReport ((Send-Cmd 'page').pages) 'popup'
    }
    $median = $m.Median
    $results.popupMedianMs = $median
    $results.popupMinMs = $m.Min
    $results.popupMaxMs = $m.Max
    $results.popupMeasured = $m.Measured
    Check ((Test-Number $median) -and $m.Measured -ge ($Opens - 2) -and [double]$median -le $MaxPopupMedianMs) "popup open median $median ms <= $MaxPopupMedianMs ms ($($m.Measured) of $Opens measured; min $($m.Min), max $($m.Max))"
    $summary.Add("| popup open from hidden, median of $($m.Measured) (min $($m.Min), max $($m.Max)) | $median ms | <= $MaxPopupMedianMs ms |")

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

    # ---- K1: a rule Exe "msedgewebview2.exe" never freezes our own WebView2 ----
    # The rule under test is a user-configured one that matches by file name. The
    # only process it may freeze here is a copy of the testguard helper child named
    # msedgewebview2.exe that this script started; if anything else of that name
    # runs on the runner (not ours by --user-data-dir), the rule is not enabled.
    $wvDir = Join-Path $env:LOCALAPPDATA 'dev.zatvor.ui\EBWebView'
    $copyDir = Join-Path $Work 'wv'
    New-Item -ItemType Directory -Force -Path $copyDir | Out-Null
    $copyExe = Join-Path $copyDir 'msedgewebview2.exe'
    Copy-Item -LiteralPath $GuardChild -Destination $copyExe
    $copyCounter = Join-Path $Work 'wv-counter'
    $copy = Start-GuardChild $copyExe @('-counter', $copyCounter, '-life', '30m')
    Check (Test-Counting $copyCounter) "K1: the msedgewebview2.exe copy of the helper child runs (pid $($copy.Id))"
    $ownWv = Get-OwnWebViews $uiPid
    Check ($ownWv.Count -ge 1) "K1: our WebView2 processes are in the UI's tree ($($ownWv.Count): $($ownWv -join ','))"
    $foreign = Get-ForeignWebViews $uiPid $copy.Id $wvDir
    if ($foreign.Count -gt 0) {
        Check $false "K1: not enabling the rule Exe msedgewebview2.exe: an msedgewebview2.exe that is neither ours (--user-data-dir $wvDir) nor the test copy runs on the runner and would be frozen: $($foreign -join '; ')"
    } else {
        $k1Group = [ordered]@{ id = 'k1'; name = 'K1 webview'; apps = @(@{ exe = 'msedgewebview2.exe' }); rule = [ordered]@{ tunnelOnly = $true; countries = @(); cidrs = @() } }
        $k1On = $true
        # onProblem "freeze": with the helper installed the default ("block")
        # would cut the copy's network instead of freezing it (D1).
        $put = Set-Protection (New-Protection $true @($k1Group) 'freeze')
        Check ($null -ne $put -and $put.ok -and $put.groups -eq 1) "K1: protection on with the rule Exe msedgewebview2.exe, onProblem freeze (step $($put.step), code $($put.code))"
        [void](Wait-For { $v = Get-ProtectionView; $null -ne $v -and @($v.groups).Count -eq 1 -and "$($v.groups[0].state)" -ne 'checking' } 60 'the K1 group to be checked')
        $v = Get-ProtectionView
        $g = @($v.groups)[0]
        Write-Host "  K1 group while connected: state $($g.state), app $($g.apps[0].status), $($g.apps[0].procs) process(es)"
        Check ($g.apps[0].procs -eq 1) "K1: the rule matches the copy only, none of our $($ownWv.Count) WebView2 processes ($($g.apps[0].procs) matched)"

        $foreign = Get-ForeignWebViews $uiPid $copy.Id $wvDir # again, just before anything can freeze
        Check ($foreign.Count -eq 0) "K1: still no foreign msedgewebview2.exe before the disconnect ($($foreign -join '; '))"
        $sw = [Diagnostics.Stopwatch]::StartNew()
        $dc = Send-Cmd 'disconnect' 60
        Check ($null -ne $dc -and $dc.ok) "K1: disconnect through the UI core (phase $($dc.phase), code $($dc.code))"
        $frozen = Wait-For { Test-Frozen (Get-ThreadStates $copy.Id) } 15 'the copy to be frozen'
        $frozenMs = [math]::Round($sw.Elapsed.TotalMilliseconds)
        $c = Get-ThreadStates $copy.Id
        Check $frozen "K1: the disconnect froze the copy: $(Format-Threads $c) (seen $frozenMs ms after the disconnect was sent)"
        Check (-not (Test-Counting $copyCounter)) 'K1: the frozen copy does not run (its counter stands)'
        # The freeze notice shows the popup (portable builds; the toast where an
        # AUMID shortcut exists): the UI answered while the rule was frozen.
        $results.k1PopupShownByFreezeNotice = [bool](Send-Cmd 'state').popupVisible
        $results.k1FrozenSeenMs = $frozenMs
        $summary.Add("| K1: the copy frozen after the disconnect (seen by polling its threads; our $($ownWv.Count) WebView2 processes: suspend counts 0) | $frozenMs ms | - |")
        $v = Get-ProtectionView
        $g = @($v.groups)[0]
        Check ("$($g.state)" -eq 'suspect' -and "$($g.apps[0].status)" -eq 'frozen' -and $g.apps[0].procs -eq 1) "K1: the group is frozen with the copy only (state $($g.state), reason $($g.reason), app $($g.apps[0].status), $($g.apps[0].procs) process(es))"
        $ownStates = { foreach ($id in (Get-OwnWebViews $uiPid)) { Get-ThreadStates $id } }
        $own = @(& $ownStates | Where-Object { $null -ne $_ })
        $own | ForEach-Object { Write-Host ("  our WebView2 {0,6}: {1}" -f $_.Pid, (Format-Threads $_)) }
        Check ($own.Count -ge 1 -and @($own | Where-Object { -not (Test-Untouched $_) }).Count -eq 0) "K1: none of our $($own.Count) WebView2 processes has a suspended thread (suspend counts all 0)"
        $results.k1OwnWebViews = @($own)

        $m = Measure-PopupOpens $FrozenOpens '-k1' 45
        Check ($m.NotVisible -eq 0) "K1: the popup was visible 800 ms after each of $FrozenOpens opens while the copy is frozen ($($m.NotVisible) were not)"
        Check ((Test-Number $m.Median) -and $m.Measured -ge ($FrozenOpens - 1) -and [double]$m.Median -le $MaxPopupMedianMs) "K1: popup open median $($m.Median) ms <= $MaxPopupMedianMs ms while the copy is frozen ($($m.Measured) of $FrozenOpens measured; min $($m.Min), max $($m.Max))"
        $summary.Add("| K1: popup open while a rule Exe msedgewebview2.exe holds a frozen copy, median of $($m.Measured) (min $($m.Min), max $($m.Max)) | $($m.Median) ms | <= $MaxPopupMedianMs ms |")
        $results.k1PopupMedianMs = $m.Median
        $own = @(& $ownStates | Where-Object { $null -ne $_ })
        Check ($own.Count -ge 1 -and @($own | Where-Object { -not (Test-Untouched $_) }).Count -eq 0) "K1: after the opens, none of our $($own.Count) WebView2 processes has a suspended thread"
        $c = Get-ThreadStates $copy.Id
        Check (Test-Frozen $c) "K1: the copy stayed frozen ($(Format-Threads $c))"
        $foreign = Get-ForeignWebViews $uiPid $copy.Id $wvDir
        Check ($foreign.Count -eq 0) "K1: no foreign msedgewebview2.exe appeared while the rule was on ($($foreign -join '; '))"

        $put = Set-Protection (New-Protection $false @())
        Check ($null -ne $put -and $put.ok) "K1: protection off again (code $($put.code))"
        if ($null -ne $put -and $put.ok) { $k1On = $false }
        Check (Wait-For { Test-Counting $copyCounter } 15 'the copy to run again') 'K1: turning protection off resumed the copy'

        # onProblem "block" (D1, the default with the helper): still
        # disconnected, so the group's check fails at once; its network is
        # cut through the helper and nothing is frozen, ours least of all.
        $k1On = $true
        $put = Set-Protection (New-Protection $true @($k1Group) 'block')
        $cutSeen = $false
        if ($null -ne $put -and $put.ok) {
            $cutSeen = Wait-For { $v = Get-ProtectionView; $null -ne $v -and @($v.groups).Count -eq 1 -and "$(@(@($v.groups)[0].apps)[0].status)" -eq 'cut' } 60 'the K1 group to cut the copy'
        }
        $v = Get-ProtectionView
        $g = if ($null -ne $v) { @($v.groups)[0] } else { $null }
        $k1App = if ($null -ne $g) { @($g.apps)[0] } else { $null }
        $own = @(& $ownStates | Where-Object { $null -ne $_ })
        $c = Get-ThreadStates $copy.Id
        $ownOk = $own.Count -ge 1 -and @($own | Where-Object { -not (Test-Untouched $_) }).Count -eq 0
        Check ($cutSeen -and "$($k1App.status)" -eq 'cut' -and $ownOk -and (Test-Untouched $c)) "K1: with onProblem block the group cuts the copy, nothing frozen (put ok $($put.ok), state $($g.state), reason $($g.reason), level $($g.level), app $($k1App.status); copy $(Format-Threads $c); none of our $($own.Count) WebView2 processes suspended: $ownOk)"
        $put = Set-Protection (New-Protection $false @())
        if ($null -ne $put -and $put.ok) { $k1On = $false } else { Write-Host "K1: protection off after the block phase failed (code $($put.code))" }
    }
    Stop-GuardChild $copy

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
    # Every section of the panel renders with the live daemon's data (the page
    # script opens each in turn once the panel is visible).
    $swept = Wait-For { @((Send-Cmd 'page').pages.panel.sections).Count -ge 10 } 40 'the panel section sweep'
    Check $swept 'the panel opened every section in turn'
    foreach ($s in @((Send-Cmd 'page').pages.panel.sections)) {
        Check ($s.heading -and -not $s.sectionError -and -not $s.empty) "panel section '$($s.section)' rendered (heading $($s.heading), section error $($s.sectionError), empty $($s.empty))"
    }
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

    # ---- idle budgets (spec section 12): zatvord alone, protection on, all ok, no UI ----
    # The installed zatvord is started the way the UI starts it, but with no UI: no
    # one subscribes to its events. It connects to the test server, protects one
    # group (a copy of the helper child this script started, by its exact path),
    # and once that group is ok, sits idle for $IdleMinutes minutes.
    [void](Wait-For { -not (Test-Path (Join-Path $UserData 'run\api.json')) } 20 'the UI daemon to remove api.json')
    $idle = Start-Process -FilePath (Join-Path $InstallDir 'zatvord.exe') -PassThru -WindowStyle Hidden `
        -RedirectStandardOutput (Join-Path $Work 'idle-zatvord.out.txt') -RedirectStandardError (Join-Path $Work 'idle-zatvord.err.txt')
    Check (Wait-For { Test-Path (Join-Path $UserData 'run\api.json') } 60 'zatvord alone to publish api.json') 'idle: zatvord started alone (no UI)'
    $idleDir = Join-Path $Work 'idle'
    New-Item -ItemType Directory -Force -Path $idleDir | Out-Null
    $idleExe = Join-Path $idleDir 'zatvor-idle-guard.exe'
    Copy-Item -LiteralPath $GuardChild -Destination $idleExe
    $idleCounter = Join-Path $Work 'idle-counter'
    $idleChild = Start-GuardChild $idleExe @('-counter', $idleCounter, '-life', '40m')
    $prof = @((Invoke-Daemon 'GET' 'profiles' $null).profiles)
    Check ($prof.Count -ge 1) "idle: the profile imported through the UI is there ($($prof.Count))"
    $st = Invoke-Daemon 'POST' 'connect' @{ profile = $prof[0].id }
    Check ("$($st.phase)" -eq 'connected') "idle: connected to the test server (phase $($st.phase))"
    $idleGroup = [ordered]@{ id = 'idle'; name = 'Idle'; apps = @(@{ path = $idleExe }); rule = [ordered]@{ tunnelOnly = $true; countries = @(); cidrs = @() } }
    [void](Invoke-Daemon 'PUT' 'protection' (New-Protection $true @($idleGroup)))
    $okAll = Wait-For { $v = Invoke-Daemon 'GET' 'protection' $null; @($v.groups).Count -eq 1 -and "$($v.groups[0].state)" -eq 'ok' } 120 'the idle group to be ok'
    $v = Invoke-Daemon 'GET' 'protection' $null
    $g = @($v.groups)[0]
    Check ($okAll -and $g.apps[0].procs -eq 1) "idle: protection on, the group ok with its one process (state $($g.state), reason $($g.reason), $($g.apps[0].procs) process(es))"
    if ($okAll) {
        Start-Sleep -Seconds 30 # past the connect's own work (route check, first rounds)
        $wall = [Diagnostics.Stopwatch]::StartNew()
        $u0 = Get-ZatvordUsage $idle.Id
        $peakMB = $u0.PrivateMB
        $since = [DateTime]::UtcNow
        for ($minute = 1; $minute -le $IdleMinutes; $minute++) {
            Start-Sleep -Seconds 60
            $u = Get-ZatvordUsage $idle.Id
            $peakMB = [math]::Max($peakMB, $u.PrivateMB)
            Write-Host ("  idle minute {0,2}: zatvord CPU {1:N2} s so far, private working set {2} MB" -f $minute, ($u.CpuSeconds - $u0.CpuSeconds), $u.PrivateMB)
        }
        $u1 = Get-ZatvordUsage $idle.Id
        $secs = $wall.Elapsed.TotalSeconds
        $cpuPct = [math]::Round(($u1.CpuSeconds - $u0.CpuSeconds) / $secs * 100, 3)
        $peakMB = [math]::Max($peakMB, $u1.PrivateMB)
        $v = Invoke-Daemon 'GET' 'protection' $null
        $g = @($v.groups)[0]
        $hist = @((Invoke-Daemon 'GET' 'history' $null).events | Where-Object { ([DateTimeOffset]$_.at).UtcDateTime -ge $since -and @('frozen', 'closed', 'resumed', 'leak') -contains "$($_.kind)" })
        Check ("$($g.state)" -eq 'ok' -and $hist.Count -eq 0 -and (Test-Counting $idleCounter)) "idle: all ok for the whole window (state $($g.state); $($hist.Count) freeze/close/leak events; the protected process runs)"
        $results.idle = [ordered]@{ minutes = [math]::Round($secs / 60, 1); zatvordPids = @($u1.Pids); cpuSeconds = [math]::Round($u1.CpuSeconds - $u0.CpuSeconds, 2); cpuPercent = $cpuPct; privateWorkingSetMBPeak = $peakMB; privateWorkingSetMBEnd = $u1.PrivateMB }
        Write-Host "  idle: $($u1.Pids.Count) zatvord process(es), CPU $cpuPct % over $([math]::Round($secs)) s, private working set peak $peakMB MB (end $($u1.PrivateMB) MB)"
        Check ($u1.Pids.Count -ge 1 -and $cpuPct -lt $MaxIdleCpuPercent) "idle: zatvord CPU $cpuPct % < $MaxIdleCpuPercent % over $([math]::Round($secs / 60, 1)) min (protection on, all ok, no UI)"
        Check ($u1.Pids.Count -ge 1 -and $peakMB -le $MaxZatvordMB) "idle: zatvord private working set peak $peakMB MB <= $MaxZatvordMB MB"
        $summary.Add("| zatvord idle CPU, $([math]::Round($secs / 60, 1)) min, protection on, all ok, no UI ($($u1.Pids.Count) process(es)) | $cpuPct % | < $MaxIdleCpuPercent % |")
        $summary.Add("| zatvord idle private working set, peak of per-minute samples (end $($u1.PrivateMB) MB) | $peakMB MB | <= $MaxZatvordMB MB |")
    }
    [void](Invoke-Daemon 'PUT' 'protection' (New-Protection $false @()))
    try { [void](Invoke-Daemon 'POST' 'quit' $null) } catch { Write-Host "idle: quit: $($_.Exception.Message)" }
    Check ($idle.WaitForExit(40000)) 'idle: zatvord exited after quit'
    Stop-GuardChild $idleChild
    $after = Get-ProxySnapshot
    Check ((Format-Snapshot $after) -eq (Format-Snapshot $before)) "idle: the quit restored the system proxy ($(Format-Snapshot $after))"
} catch {
    $failures.Add("exception: $($_.Exception.Message)")
    Write-Host "exception: $($_.Exception.Message)"
    Write-Host $_.ScriptStackTrace
} finally {
    if ($k1On -and $ui -and -not $ui.HasExited) {
        # A check threw with the K1 rule on: turn it off while the UI still runs.
        try { [void](Set-Protection (New-Protection $false @())) } catch { Write-Host "K1: could not turn protection off: $($_.Exception.Message)" }
    }
    Stop-GuardChild $copy
    if ($idle -and -not $idle.HasExited) {
        try { [void](Invoke-Daemon 'PUT' 'protection' (New-Protection $false @())); [void](Invoke-Daemon 'POST' 'quit' $null) } catch {}
        if (-not $idle.WaitForExit(30000)) { & taskkill.exe /F /T /PID $idle.Id | Out-Null }
    }
    Stop-GuardChild $idleChild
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
