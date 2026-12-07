# 0016: Process identity, own processes, the freeze journal

Status: accepted, 2026-12-06 (stage 2).

## Context

Freezing and closing other programs is the most dangerous thing Zatvor does. Kordon froze its own panel (K1), acted on a reused PID (K2), and left apps frozen after crashes (K3). Every action must therefore rest on an identity that cannot be mistaken, never touch Zatvor itself, and survive a crash of the daemon. This ADR covers [0015](0015-protection-engine.md)'s process side.

## Decision

### ProcID and verified handles

- A process is identified by `sysapi.ProcID{PID, Created}`: the PID and the creation time. A PID alone is never an identity.
- Every suspend, resume and terminate goes through `sysapi.ProcessControl`. In safe mode it is the `Recorder`, which only writes `proc.suspend`, `proc.resume` and `proc.terminate` records to `safe-mode.jsonl`. In tests it is wrapped so that `testguard.Check` must pass first (ADR 0004): a test acts only on processes it spawned.
- On Windows the real control opens the process with the needed right (`PROCESS_SUSPEND_RESUME` or `PROCESS_TERMINATE`), reads the creation time **on that same handle**, compares it with the ProcID and acts through that handle (`NtSuspendProcess`, `NtResumeProcess`, `TerminateProcess`). A PID reused between the scan and the action is refused and nothing else is touched (K2). Close is `TerminateProcess` on the verified handle, never resume first (K10).
- Product code selects processes only by a matched user rule plus a verified ProcID. Nothing selects by name alone, and nothing acts on the subtree of a process that is not matched.

### Matching and trees

- The process table (`internal/proc/ptable`, Toolhelp32 plus `NtQueryInformationProcess` for the command line) gives PID, parent, creation time, image and command line. A parent link counts only when the parent's creation time is not later than the child's, so a reused parent PID (created after the child) breaks the link. An equal time counts: the Windows creation clock is coarse and a parent that starts a child at once (`cmd /c`, npm `.cmd` shims, launcher stubs) often shares its timestamp (final review I5; a Windows test spawns `cmd /c` with an immediate child). PID cycles terminate and get exactly one root.
- A detail whose image or command line could not be read while the process handle opened is not cached: the next scan reads it again, so an app matched by its path or its arguments is not left unmatched for its life after one failed read.
- A rule is a catalog id, a path, an exe name or an `args:` fragment; exactly one of them per entry (HTTP 422 `bad_app` otherwise). The tree of a match is exhaustive: every descendant, so launcher and renderer children freeze too (K5), with own processes removed. A match is also a root only if it is not own, and the first group that matches a process wins.
- A `zatvor run` tree belongs to its run group only and is excluded from configured groups; the daemon holds a handle on every live tracked run process so the PID cannot be reused, and a child of an exited tracked process is adopted only if it was created before that parent's exit (rulings T11-4, T11-8).

### The own-process set (D1)

Never matched, never suspended, never closed:

- this `zatvord`, its supervisor and its Xray (by ProcID);
- every process whose image is a file directly in Zatvor's install directory (`zatvor-ui.exe`, `zatvor.exe`, `zatvord.exe`, `xray.exe` next to `zatvord.exe`);
- every WebView2 process whose command line holds `--user-data-dir=` equal to our web-view data folder `%LOCALAPPDATA%\dev.zatvor.ui\EBWebView`, case-insensitive, quoted or not.

Never by exe name alone: a copy of `msedgewebview2.exe` elsewhere is an ordinary process (K1). Because identity comes from the install directory and the command line, no start-up race exists before the UI registers. The CI selftest proves it on a real runner: a copy named `msedgewebview2.exe` under a protected `Exe` rule froze about 295 ms after the tunnel was disconnected, while every WebView2 process of the UI stayed unsuspended (suspend count 0 on every thread) and the popup opened with a median of 40.9 to 42.5 ms.

### Elevated processes

If a matched process cannot be opened with `PROCESS_SUSPEND_RESUME` (access denied: it runs elevated or is protected) the freezer reports it as not protected with the reason `elevated`. The UI shows "не защищён: запущен от администратора" and never counts it as protected; the group stays judged by the others (R3.8). A process that exits or whose PID names another process by then is reported `gone`; any other failure `error` and is retried with backoff (ruling T9-7).

### The freeze journal

- `freezes.json` (live mode) and `safe-freezes.json` (safe mode) in the data directory, written with the shared atomic writer (ruling T5-1: separate journals per mode, so a live start never adopts or closes processes the safe mode only recorded). One entry per frozen process: group, ProcID, suspends applied (always one) and time.
- An entry is written **just before** its own `Suspend` call, one process at a time (never earlier for a process later in the batch, so a crash in the middle of a batch leaves no entry for a process that was never suspended, final review M3), and removed only after its resume or terminate succeeded or the process is gone. A journal that cannot be read is an error, never a fresh start. A failed journal write is logged and retried (ruling T5-3).
- **Adopt**: at start the manager asks the freezer to drop the entries whose process is gone (a process counts as alive only with a verified creation time; a zero creation time keeps the entry and does nothing, ruling T9-4) and keeps the rest frozen. Adopt resumes nothing: the adopted group enters `suspect`, runs the close timer and resumes only after a fresh positive probe of the new generation (K3, K11).
- **Give-up** and **uninstall** settle the journal by closing (below); a user quit applies `Protection.OnQuit` ([0015](0015-protection-engine.md)). `giveup.json` per mode names what stays frozen after a give-up with `KeepFrozen`, and the UI shows it until the next start adopts it.
- A hold (`Hold`, `Release`) keeps run-tree processes out of resume and close while their group is not done.

## Consequences

- A crash, a kill or a supervisor give-up never leaves a frozen process nobody knows about: the journal says what was frozen, and adopt, give-up or the next uninstall settle it.
- Safe mode freezes nothing and still shows the full flow: the group goes `suspect`, the recorder logs the actions, and the history shows the pause. That is what runs on Artur's PC.
- Terminating a frozen app loses its unsaved data. This is the cost of "never resume into a leak" and is explained in the UI where the timer is set.
- A process that starts between two scans runs for at most one scan period before it is frozen (0015, leak windows).
