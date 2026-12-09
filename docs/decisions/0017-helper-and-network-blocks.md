# 0017: Helper service and per-app network blocks

Status: accepted, 2026-12-09 (stage 3a). D1 is still waiting for the owner's answer on the decision card; the default `block` is implemented. D2 to D8 come with the plan; the rulings below were taken during the stage and are recorded in the stage ledger.

## Context

Freezing (stage 2, [0015](0015-protection-engine.md)) leaves an app open but cannot stop a byte that is already on its way, cannot ask it to save and close, and cannot touch an elevated app. A kernel-level network block per app can. It needs a privileged component, because Windows Filtering Platform (WFP) filters can be added only by an administrator. Spec §4.1, §7.4, §7.8, §16 Q2.4; pitfalls entries 72 and 78 (the privileged part is minimal, authenticated, versioned).

## Decision

### The helper

`cmd/zatvor-helper` is a LocalSystem service, name `ZatvorHelper`, display name "Zatvor Helper" (ASCII: the MSI code page 1252, ruling R9-1; the UI calls it «Служба Затвора»), installed by the MSI next to `zatvord.exe` in Program Files. It starts with the installation and stops on uninstall. The helper and zatvord ship in one MSI.

- **Pipe** `\\.\pipe\zatvor-helper`: byte mode, remote clients rejected, first instance flagged so the name cannot be squatted while the service runs, DACL for SYSTEM, Administrators and interactive users. The client (`internal/helper/client`) checks with `GetNamedPipeServerProcessId` that the server runs as LocalSystem before it sends anything (R3-2).
- **Protocol** `proto: 1`, 4-byte little-endian length plus JSON, 1 MiB at most (a larger frame is refused without reading the body). Strict decoding: unknown fields and trailing data are errors. `hello` comes first; a version mismatch is `unsupported_version` and zatvord treats the helper as unavailable (D7).
- **Ops, and only these:** `hello`, `status`, `blocks.set`, `conns.reset`, `proc.suspend`, `proc.resume`, `proc.terminate`. No op takes a command line or an executable to run. Every argument is validated for size, count and path shape before any system call.
- **Caller check.** The client's process id comes from `GetNamedPipeClientProcessId`; its image from `QueryFullProcessImageName` on a handle. Both sides go through `GetFinalPathNameByHandle`, with 8.3 short names expanded by `GetLongPathName` on the helper's own side and compared case-insensitively against `<helper dir>\zatvord.exe` (full API) or `<helper dir>\zatvor.exe` (the CLI: `hello` and `status` only). The helper never resolves the client's path through reparse points. The first frame is read before the check, because Windows impersonates a pipe client only after a read. Connection caps and a first-frame deadline bound what an unauthenticated client can hold, and a CLI connection is closed 10 s after it was verified, so it cannot hold one of the 32 slots; a panic closes only its own connection.
- **Owners.** The owner key is the token user SID plus the logon-session LUID (read through `ImpersonateNamedPipeClient`, and required to match the client process token). A client sees and changes only its own owner's state. At most 64 owners.
- **State** in `%ProgramData%\Zatvor\helper\state.json` (created by the helper with a restrictive ACL; an untrusted pre-existing directory is moved aside). On start the helper replays it: owners whose logon is gone or whose stored blocks no longer validate are dropped. The boot identity is a random id in a volatile HKLM key (R3-4), not the tick count, so clock jumps never lift a cut; if the stored boot differs, the state is emptied (WFP filters do not survive a reboot either).
- **Process ops** (R3.8, rulings P1, R3-5): `proc.suspend`, `proc.resume` and `proc.terminate` act only on a process whose token user SID equals the caller's, whose session equals the caller's (never session 0), and whose integrity level is at most High; never on SYSTEM, LocalService or NetworkService, a protected process (PP/PPL) or the helper itself. The helper does not compare the target's integrity with the caller's: a Medium zatvord may act on its own user's High (elevated) process, which is the point of R3.8. They take a `ProcID` and re-check the creation time on the handle that acts (K2). `conns.reset` makes the same checks except protection, since resetting connections does not act on the process.
- **Threat model.** An attacker who already runs as the same user can ask zatvord, over its loopback API, to do anything zatvord can do. The helper adds no power beyond per-user WFP blocks (filters that match only that user's processes, never a path in Zatvor's own install directory) and process ops on that user's own processes of at most High integrity in the same session.

### WFP layout and lifetime

- Own provider and sublayer with fixed GUIDs (`internal/helper/wfp/ids.go`, built on `github.com/tailscale/wf`, BSD-3-Clause, in NOTICE). Every filter belongs to them. Cleanup deletes the filters of our provider, then the sublayer, then the provider; nothing else is ever touched.
- Filters are non-persistent and the session is non-dynamic: they survive the helper and zatvord exiting, but not a reboot or logoff. Each change is one transaction that enumerates ours, deletes the extra, adds the missing. A session that fails is reopened once.
- **Conditions of every filter:** the application ID, and `ALE_USER_ID` with a security descriptor for the owner's SID, plus ACEs for AppContainer packages (R3-1). A standard user can therefore cut only their own processes' traffic, never `svchost` for the machine.
- **Loopback** is matched by remote address `127.0.0.0/8` and `::1`, not by the loopback flag (reviewed deviation).
- **App IDs in every spelling** (ruling R4-1). The kernel keeps the image path as launched, which may be the 8.3 short form; this was found on the CI runner (run 48213720768: nothing was blocked until both forms were added). The helper adds the `GetLongPathName` form and the short form whenever they differ, so a path blocked by one spelling is not escaped by another.
- Block filters are hard; permit filters are soft. When a cut or `proxy-only` is first confirmed for a path, the helper resets the established non-loopback TCP connections of the group's processes (`SetTcpEntry`, IPv4). Windows has no reset for IPv6: `conns.reset` returns the pids that keep an IPv6 connection (all of them when the IPv6 table cannot be read), and such a process does not count as covered (frozen on a cut, bypass-checked under `proxy-only`) until a later reset, at most every 5 s, finds none.
- Paths in Zatvor's own install directory (the helper's directory: `zatvord.exe`, `zatvor.exe`, Xray, the helper) are never blocked: zatvord leaves them out of the set, and the helper refuses a `blocks.set` that names one (`rules.ValidateOutside`; the comparison undoes `\\?\`, separators, `.` elements and trailing dots and spaces, not 8.3 names).

### Block levels (D2)

`none`; `proxy-only` (system-proxy mode while protection is on and the helper works: loopback allowed, everything else blocked; this also closes proxy-ignoring apps, §7.8); `cut` (the group is not OK, in any mode: everything blocked, and loopback to our own inbound ports too). Spec Q2.4 said loopback to our inbound only for `proxy-only`; all loopback is allowed because Claude Code and IDEs talk to local servers over loopback (MCP, the VS Code bridge), and such an app cannot reach a public address by loopback alone. Our inbound ports are closed in `cut`, because our proxy may be what exits with the wrong address.

### Which processes a block covers (D3, rulings R6-1, R6-4)

WFP matches by image path, so the set of a group is paths, not processes: installed catalog exes, exact-path rules, and the image paths seen in the group's matched trees, added on the scan that sees them (at most 250 ms while the group is not OK).

- **R6-1:** a child image joins the set only if it lies inside the install directory tree of a matched root app of the group (case-insensitive prefix). `git.exe`, `node.exe`, `powershell.exe` and system binaries never enter the set: a path block is per user and covers that exe everywhere, so blocking `git.exe` for Cursor would cut git for the user. Such children behave like args-only processes.
- **R6-4:** the install directory used for that must not be a broad folder (drive root, Program Files, `%WINDIR%` and below, the profile, `%LOCALAPPDATA%`, `%APPDATA%`, `%TEMP%`, the Users directory, the `WindowsApps` root). For a root there, only the root exe itself joins the set.
- Processes matched only by their command line (`args:`) cannot be blocked without blocking every such exe; they keep freezing, and the UI says so. In 3a `zatvor run` groups stay freeze-only (R6-3).
- **Coverage is per process** (K11, R6-5): a process counts as covered by a confirmed cut or `proxy-only` only after the helper confirmed its path and all of its connections were reset (or it started after that). In block mode K11 means "no un-isolated resume": a covered process under a confirmed cut may be resumed before a fresh ok verdict, because the kernel cut holds. An uncovered process is frozen.

### Protection with blocks (D1)

`Protection.OnProblem` (settings v4; empty reads as `block`):

| Value | What happens when a group is not OK |
|---|---|
| `block` (default with the service) | network cut, apps stay open, no freeze and no automatic close; args-only and uncovered processes are frozen; «Закрыть» closes politely |
| `block+freeze` | cut, then freeze everything; polite close after `CloseAfterSec` |
| `freeze` | stage 2 behaviour |

Without a working helper every value acts as `freeze`, and the view carries a `cutError` (`helper_unavailable`, `helper_timeout`, `helper_failed`). The manager pushes the block set after every scan, only when it differs from the last confirmed set, with a 2 s timeout per helper call; after a failure it waits 1 s, so another group that turns bad in that time freezes at once. A manager that starts reads the helper's held blocks first and sends nothing until it did; a cut the helper still holds is adopted (K11). Args-only processes frozen in block mode with no close timer are accepted (R6-2).

### Polite close (D6)

Resume (if frozen), post `WM_CLOSE` to every visible, unowned top-level window of the tree's processes, wait 30 s. Whatever remains stays running with the network cut; the app shows «Не закрылась: ждёт ответа в окне программы» (`close_pending`). Zatvor never calls `TerminateProcess` after it has asked. A polite close runs only under a confirmed cut; without one, close is the stage 2 close (terminate while frozen). The cut is kept while the close waits, after a fresh ok and after a pause; a leftover process that a lost cut no longer covers is frozen and resumed when covered again (`holdPending`).

### Persistence on quit and give-up (D4)

On a user quit, `OnQuit` decides for groups cut at that moment: `close` closes them (politely when cut), `keep` leaves the cut until Zatvor starts again, `resume` lifts it. All other blocks are lifted on quit. A signal or service stop leaves blocks as they are. A supervisor give-up leaves cuts in place (fail-closed). Uninstall runs `zatvor-helper --cleanup` (every step tried, exit 1 on any failure).

Exceptions:

- **Quitting while the helper is down** (stopped, unreachable or another version): nothing can be sent, so every block the helper holds for this user, cuts and `proxy-only` alike, stays until Zatvor starts again (which reads and settles them, K11) or until reboot or logoff. With `close`, no cut is confirmed, so no polite close runs: the groups cut at the last confirmed set are closed the stage 2 way (frozen, then terminated while frozen). Frozen apps are settled by `OnQuit` as in stage 2. An entry frozen through the helper (elevated) cannot be resumed or closed without it and stays in the journal for the next start.
- **A supervisor give-up ignores the helper.** It never calls it: the blocks it holds stay (fail-closed), and the frozen apps are settled by the stage 2 rules (terminated while frozen, or kept frozen with `KeepFrozen`, listed in the give-up marker). An entry marked pending (a polite close asked it) is never terminated, and an entry frozen through the helper cannot be acted on: both stay frozen and are listed in the marker.

### Elevated processes

A process the table marks elevated is frozen through the helper when the helper is ok; so is a freeze that was denied for access. The journal entry carries `via: helper` and is saved before the helper call; resume, close and adopt go the same way, also after a restart. Without a working helper the app is shown «не защищён: запущен от администратора» as in stage 2.

### Other decisions

- **D5** Proxy-ignoring CLIs in system-proxy mode: with `proxy-only` on, Claude Code, Codex and Gemini CLI have no network unless dev-tool routing is on; the Программы panel says so with a one-click switch.
- **D7** one MSI, matched versions; a mismatch means "helper unavailable".
- **D8** `liveGate` is fixed (Task 1): `safemode.LiveBuild()`, a link-time flag set only by the MSI build, replaces `ZATVOR_ALLOW_LIVE` on Windows; the variable still works for CI and dev builds. The release blocker is closed.

### What the tests prove

Windows runners only, as admin, on executables the tests copy to a fresh temp directory under a unique name; they remove the provider at the end. Unit tests compile rules from a pure model with no WFP calls, and `go test ./...` has no side effects.

## Consequences

- Blocks do not survive a reboot or logoff. Filters persist only until then; zatvord re-sends the set when it starts again.
- Limits of polite close: console apps and UWP frames get no `WM_CLOSE` and show `close_pending`; with `OnQuit` = `close` a quit can take up to 30 s.
- Args-only processes and children outside their root's install directory cannot be path-blocked; they are frozen, and may stay frozen through a long outage.
- A path block is per user and per exe: a second protected group that uses the same exe shares its cut. Overlapping groups are not specially handled.
- Deferred minor findings (not blocking): helper listener close with no accept pending; stop does not drain connections; status reply could exceed the frame limit; `Apply` resolves app IDs for every path on every call; sockets inherited across processes are not reset; `KindResumed` is recorded on failed resumes; CLI and UWP windows never get `WM_CLOSE`.
- Evidence: Windows CI runs 48213720768 (WFP blocks, including the 8.3 finding), 48225206691 (polite close, elevated) and `<MSI run id>` (MSI installs and removes the service). Artur's PC has only the portable safe build and no helper; see [the checklist](../checklists/stage-3a.md).
