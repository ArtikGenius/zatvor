# Stage 3a: Privileged helper and per-app network blocks (Windows) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

## Stage 3 as a whole

Brief §13 stage 3: "Windows: TUN with per-app rules, kill switch and a network block for protected apps (with it polite close), auto-update, full uninstaller", plus what 1c moved here (local-port-only mode, `zatvor://` deep link, QR from screen, signed release) and the release blocker `liveGate`. It is split into three sub-stages, each with its own plan, PR and checklist:

- **3a (this plan):** `liveGate` fix; `zatvor-helper` Windows service with a narrow, caller-verified named-pipe API; WFP per-app network blocks owned by the helper; protection using the block (network cut instead of, or before, freezing); polite close; elevated processes frozen through the helper (R3.8); MSI installs the service; CI proves it on runners.
- **3b:** TUN mode (Xray `tun` inbound started by the helper, B5), per-app routing rules in TUN, per-app TUN-only blocks so protected apps stay fail-closed across an Xray crash (ADR 0003), the opt-in system-wide kill switch (R3.11), other-VPN/TUN detection with a warning (stage 2 lesson: VPN inside Happ's TUN fails), DNS cache flush, local-port-only mode, Wintun licence check, TUN checks in Windows Sandbox.
- **3c:** updater (signed `SHA256SUMS`, Ed25519, helper verifies and installs), release workflow, full uninstaller (Active Setup per-user cleanup, B8), `zatvor://` deep link, QR from screen.

**Goal (3a):** With the service installed, protected apps cannot send a single byte past Zatvor: in system-proxy mode they may reach only loopback (our proxy) at all times, and whenever their group is not OK their network is cut at the kernel level in under a millisecond, with existing connections reset. The app stays open and usable offline (Artur's choice pending, D1). Polite close (save prompt) becomes possible because the network is cut. Elevated protected apps are protected through the service. Without the service (portable build, safe mode, service stopped) everything works as in stage 2.

**Architecture:** A new binary `cmd/zatvor-helper` runs as a LocalSystem Windows service installed by the MSI in Program Files. It listens on `\\.\pipe\zatvor-helper` (DACL: SYSTEM and Administrators full, interactive users read/write) and accepts only a client whose process image is `zatvord.exe` in the helper's own directory. It owns WFP objects under a fixed provider and sublayer (`internal/helper/wfp`, built on `github.com/tailscale/wf`, BSD-3), keeps its desired state in `%ProgramData%\Zatvor\helper\state.json` and reconciles on start. Blocks are non-persistent WFP filters added in a non-dynamic session: they outlive the helper process and zatvord (fail-closed) but not a reboot. zatvord talks to it through `internal/helper/client`, behind a new `sysapi.NetBlocker` (Recorder in safe mode). `protect.Manager` computes the desired block set from group states and pushes it.

**Tech Stack:** Go 1.27.4, `golang.org/x/sys/windows` (+`svc`, `svc/mgr`, `svc/eventlog`), `github.com/tailscale/wf` (pinned commit, BSD-3-Clause, NOTICE), own synchronous named-pipe server on `CreateNamedPipe`/`ConnectNamedPipe`/`GetNamedPipeClientProcessId`/`ImpersonateNamedPipeClient`, `SetTcpEntry` (connection reset), `EnumWindows`/`PostMessage(WM_CLOSE)`; WiX 5 `ServiceInstall`/`ServiceControl`; Rust/Tauri UI as in stage 2.

**Spec:** `docs/superpowers/specs/2026-11-19-zatvor-design.md` §4.1 (helper), §7.4, §7.5, §7.7, §7.8, §8, §16 Q2.4, R3.8, R3.9, B5, B8. Brief §5.2 ("В TUN-режиме ... отключать сеть"), §7 (privileged service), §11 (Artur's PC rules). ADRs 0003, 0004, 0006, 0012, 0015, 0016. Handoff `stage-3/handoff-from-stage-2.md`.

## Global Constraints

- Everything in the stage 1 and 2 Global Constraints still holds (safe mode default on Artur's PC, journal before change, loopback only, no secrets in logs/errors/API/diag, ru/en for every error code, freezing safety, own-process exclusion, tri-state results).
- **The helper is narrow.** Its API is exactly the ops of Task 3. It never touches HKCU, the system proxy, user files or processes outside the caller's own user. Every op is validated (sizes, counts, path shape) before any system call. No op takes a command line or an arbitrary executable to run (TUN in 3b starts only the `xray.exe` next to the helper).
- **Caller check.** A pipe client is served only if `GetNamedPipeClientProcessId` → open process → `QueryFullProcessImageName` equals (case-insensitive, after `GetFinalPathNameByHandle` on both) `<helper dir>\zatvord.exe`. The owner key of a client is its token user SID plus logon-session LUID (via `ImpersonateNamedPipeClient`); a client can see and change only its own owner's state. `zatvor.exe` (CLI) gets only `hello` and `status`.
- **Process ops through the helper** (R3.8) act only on a process whose token user SID equals the caller's and whose session id equals the caller's session; never on session 0, never on SYSTEM/LocalService/NetworkService, never on a protected process. They take a `ProcID` and re-check the creation time on the handle (K2), like `proc/freeze`.
- **WFP ownership.** All filters live under provider `{5A7A7F0E-…}` and sublayer `{5A7A7F0E-…}` (fixed GUIDs generated once, in `wfp/ids.go`). Cleanup = delete every filter of our provider, then sublayer, then provider. Nothing outside our provider is ever deleted or changed. Filters are added non-persistent in a non-dynamic session (survive helper exit, not reboot). Every change is one WFP transaction.
- **Tests never block real apps.** WFP system tests block only executables the test copied to a fresh temp directory under a unique name (app ID = full path), and remove the provider in cleanup. Unit tests compile rules from a pure model with no WFP calls. `go test ./...` has no side effects.
- **Artur's PC:** only the portable safe build, which has no helper; the client there is the Recorder. The service, WFP and polite close are verified on GitHub Windows runners (admin) only. Nothing in 3a is installed on Artur's PC.
- Working mode: per-task review only for Tasks 2, 3, 4, 6 and 7 (rules compile, helper server and caller check, WFP apply, manager blocks, polite close/elevated). Other tasks get no separate review; the final whole-branch review covers everything.

## Review Focus

1. A non-Zatvor process (another user's process, a renamed copy of zatvord in a user-writable folder, the CLI) connects to the pipe and changes blocks or suspends a process. It is refused before any op runs. Owners: Task 3.
2. zatvord crashes, is killed or the helper restarts while a group is cut off. The block stays (fail-closed); a restarted zatvord re-pushes its desired state; a helper restart re-applies `state.json` for owners whose logon session still exists; nothing survives reboot or logoff. Owners: Tasks 3, 4, 6.
3. A protected app keeps an established connection when its group goes bad. Existing TCP connections of the group's processes are reset right after the block; the block is applied before the freeze and before any probe. Owners: Tasks 4, 6.
4. The block set is replaced while traffic flows: no window where the old rules are gone and the new ones not yet in (one transaction: add new, delete old). Owner: Task 4.
5. The helper is missing, stopped, of another protocol version, or an op fails. Protection falls back to stage 2 freezing at once, the UI says why, and nothing is shown as "сеть отключена" unless the helper confirmed it. Owners: Tasks 5, 6.
6. A protected app runs elevated: the helper freezes/blocks it; without the helper it stays "не защищён: запущен от администратора" (R3.8). Owner: Task 7.

Each line has its test in the owning task.

## Decisions this plan takes (for Artur's review)

- **D1 What happens on a problem with the service installed** (decision card posted 2026-12-08; recommended and implemented as default until he answers): `Protection.OnProblem` = `block` (default with the service): the group's network is cut, apps stay open, no freeze and no automatic close; «Закрыть» closes politely. `block+freeze`: cut, then freeze, close politely after `CloseAfterSec`. `freeze`: stage 2 behaviour. Without a working helper every value acts as `freeze`.
- **D2 Block levels.** `none`; `proxy-only` (system-proxy mode, always on while protection is on and the helper works: loopback allowed, everything else blocked; this also closes proxy-ignoring apps, §7.8); `cut` (group not OK, any mode: everything blocked except loopback to ports other than our inbound ports). Spec Q2.4 said "loopback to our inbound only" for `proxy-only`; we allow all loopback because Claude Code and IDEs talk to local servers over loopback (MCP, the VS Code bridge), and a loopback-only app cannot reach a public address by itself. Loopback to our own inbound ports is closed in `cut`, because our proxy may be what exits with the wrong address.
- **D3 Paths.** WFP matches by executable path (app ID). The set of a group = installed catalog paths + exact-path rules + every image path seen in its matched process trees (added on the scan that sees it, ≤ 250 ms while not OK). Processes matched only by `args:` (e.g. `node.exe` with an argument) cannot be blocked without blocking every `node.exe`: they keep freezing (stage 2) and the UI says so.
- **D4 Persistence.** Blocks outlive zatvord and the helper but not reboot or logoff. On a user quit, `OnQuit` decides for groups that are cut at that moment: `close` closes them (politely when cut), `keep` leaves the cut in place until Zatvor starts again, `resume` lifts it. All other blocks are lifted on quit. A supervisor give-up leaves cuts in place (fail-closed, no freeze needed).
- **D5 Proxy-ignoring CLIs in system-proxy mode.** With `proxy-only` on, Claude Code, Codex and Gemini CLI have no network unless dev-tool routing is on. The Программы panel shows "без «Маршрутизации для инструментов» у программы нет сети" for such catalog apps, with a one-click switch.
- **D6 Polite close.** Resume (if frozen), post `WM_CLOSE` to every visible top-level window of the tree's processes, wait 30 s; if processes remain, they stay running with the network cut and the group shows «Не закрылась: ждёт ответа в окне программы». Never `TerminateProcess` after a polite close. Without a cut, close stays stage 2 (terminate while frozen).
- **D7 Helper protocol** is versioned (`proto: 1`); helper and zatvord ship in one MSI and must match; a mismatch is treated as "helper unavailable".
- **D8 liveGate** (approved by Artur 2026-12-03): `safemode.LiveBuild()` (a link-time flag set only by the MSI build) replaces `ZATVOR_ALLOW_LIVE` on Windows; the variable keeps working for CI and dev builds.

---

## File Structure

- `internal/safemode`, `internal/daemon/daemon.go`, `installer/build.ps1`: `LiveBuild` (Task 1).
- `internal/helper/rules` (new, pure): block model → ordered WFP rule list (Task 2).
- `internal/helper/proto` (new, pure): framing, request/response types, validation (Task 3).
- `internal/helper/server` (new): op dispatch, owners, state file, reconcile (pure core + Windows parts) (Task 3).
- `internal/helper/pipe` (new, Windows): named-pipe listener with DACL and client identity (Task 3).
- `internal/helper/wfp` (new, Windows): apply rule lists through `tailscale/wf`, cleanup (Task 4).
- `internal/helper/connreset` (new, Windows): reset TCP connections of PIDs (Task 4).
- `cmd/zatvor-helper` (new): service main, `--cleanup`, `--console` (Task 3).
- `internal/helper/client` (new): zatvord side, reconnect, desired-state replay; `sysapi.NetBlocker` (Task 5).
- `internal/sysapi`: `NetBlocker`, `BlockRule`, Recorder support (Task 5).
- `internal/protect` (manager, view), `internal/protect/freezer`, `internal/settings` (v4: `OnProblem`): Task 6.
- `internal/proc/politeclose` (new, Windows + stub): Task 7.
- `internal/api`, `cmd/zatvor`, `ui/`: Task 8.
- `installer/zatvor.wxs`, `installer/build.ps1`, `installer/test-msi.ps1`, `.github/workflows/ci.yml`: Tasks 9, 10.
- Docs: Task 11.

---

### Task 1: liveGate fix (release blocker)

**Files:** Modify `internal/safemode/safemode.go`, `internal/daemon/daemon.go`, `cmd/zatvord/main.go`, `installer/build.ps1`, `installer/test-msi.ps1`; tests.

**Interfaces:**
- Produces: `safemode.LiveBuild() bool` (true only when the binary was linked with `-X github.com/ArtikGenius/zatvor/internal/safemode.liveBuild=1`); `daemon.Options.LiveBuild bool`.
- The daemon's `liveGate` passes when `Options.LiveBuild` is true on Windows, or `ZATVOR_ALLOW_LIVE=1` as before. Off Windows `live` still resolves to safe (ADR 0004).
- MSI build (`build.ps1 -Mode live`) links `liveBuild=1` into `zatvord.exe` and `zatvor.exe`; the portable safe build never does.

- [ ] **Step 1: Failing tests:** `TestLiveGateLiveBuild` (Options.LiveBuild true, env unset → live allowed on windows, safe elsewhere), `TestLiveGateEnvStillWorks`, `TestLiveGatePortableRefuses` (LiveBuild false, env unset → exit 4 as today).
- [ ] **Step 2:** Fail. **Step 3:** Implement; `test-msi.ps1` scenario C now expects `--revert-only --live` to succeed without the variable. **Step 4:** Pass. **Step 5: Commit** `fix(daemon): MSI builds run live without ZATVOR_ALLOW_LIVE (liveGate)`.

### Task 2: Block rules model (pure)

**Files:** Create `internal/helper/rules/{rules.go,rules_test.go}`.

**Interfaces:**
- Produces:
  ```go
  type Level string // "none" | "proxy-only" | "cut"
  type GroupBlock struct {
      Group             string   // stable group id
      Paths             []string // absolute exe paths, Windows form
      Level             Level
      DenyLoopbackPorts []uint16 // used only by "cut"
  }
  type Action string // "permit" | "block"
  type Layer string  // "connect4" | "connect6" | "accept4" | "accept6"
  type Rule struct {
      Key      string // deterministic: hash of (owner, group, path, layer, kind, port)
      Layer    Layer
      Path     string
      Action   Action
      Weight   uint64
      Loopback bool    // condition: FWP_CONDITION_FLAG_IS_LOOPBACK set
      Port     uint16  // remote port condition, 0 = none
  }
  func Validate(bs []GroupBlock) error // ≤ 64 groups, ≤ 256 paths per group, absolute, no "..", ≤ 32 ports, no duplicates
  func Compile(owner string, bs []GroupBlock) []Rule
  ```
- Per path and per layer: `cut` emits block(loopback, port p) at weight 30 for each deny port (connect layers only), permit(loopback) at 20, block at 10; `proxy-only` emits permit(loopback) at 20 and block at 10; `none` emits nothing. Paths are de-duplicated case-insensitively across groups of one owner (the strongest level wins: cut > proxy-only > none).

- [ ] **Step 1: Failing tests:** `TestCompileProxyOnly`, `TestCompileCutDeniesOurPorts`, `TestStrongestLevelWins` (one path in two groups), `TestKeysStable` (same input, same keys; owner in key), `TestValidateRejects` (relative path, `..`, too many, empty group id), `TestNoneEmitsNothing`.
- [ ] **Step 2–4.** **Step 5: Commit** `feat(helper): pure per-app block rule model`.

### Task 3: Helper service, pipe API and caller check

**Files:** Create `internal/helper/proto/*`, `internal/helper/server/*`, `internal/helper/pipe/{pipe_windows.go,pipe_other.go}`, `cmd/zatvor-helper/{main.go,main_windows.go,main_other.go}`; tests.

**Interfaces:**
- Wire: 4-byte little-endian length + JSON, max 1 MiB per message. Request `{"id":n,"op":"...","args":{...}}`; response `{"id":n,"ok":true,"result":{...}}` or `{"id":n,"ok":false,"error":{"code":"...","message":"..."}}`. Codes: `bad_request`, `forbidden`, `unsupported_version`, `not_found`, `access_denied`, `gone`, `internal`.
- Ops (proto 1): `hello {proto}` → `{proto, version}`; `status` → `{version, owners, blocks (own only), wfp: "ok"|"error"}`; `blocks.set {blocks: []GroupBlock}` (replaces the caller owner's whole set); `conns.reset {pids: []int}` (only pids owned by the caller's user and session); `proc.suspend|proc.resume|proc.terminate {pid, created}`.
- `server.Server` (pure core, cross-platform): `New(deps Deps) *Server`, `Serve(conn Conn)`, where `Deps{Verify func(Conn) (Client, error); Apply func([]rules.Rule) error; Reset func([]int) error; Proc ProcOps; State StateStore; Sessions func() map[string]bool; Clock}` and `Client{Owner string; SID string; Session uint32; Full bool}` (`Full` false = CLI, hello/status only).
- State: `state.json` `{boot: <boot time unix>, owners: {owner: {sid, session, blocks}}}` written with `atomicfile.Write` under `%ProgramData%\Zatvor\helper` (directory ACL: SYSTEM and Administrators only, set by the helper on start). On start: if `boot` differs from this boot, empty it; drop owners whose logon session is gone; apply the union. On `SERVICE_CONTROL_SESSIONCHANGE` logoff: drop that session's owners.
- `cmd/zatvor-helper`: `zatvor-helper` (run as service, `svc.Run`, accepts stop, shutdown, sessionchange; on stop it keeps blocks: they are state, not process); `--cleanup` (remove all WFP objects of our provider and `state.json`; used by the uninstaller); `--console` (foreground, for system tests only, refused unless `ZATVOR_HELPER_CONSOLE_TEST=1` and the process is elevated).
- Pipe (Windows): `pipe.Listen(name, sddl)` with SDDL `D:P(A;;GA;;;SY)(A;;GA;;;BA)(A;;GRGW;;;IU)`, `PIPE_REJECT_REMOTE_CLIENTS`, one goroutine per connection, synchronous I/O; `Conn` exposes `ClientPID()`, `Impersonate(func(token windows.Token) error)`. Close cancels pending `ConnectNamedPipe` with a self-connect.

- [ ] **Step 1: Failing tests** (server over `net.Pipe` with fake deps):
  - `TestRefusesUnverified`: Verify error → connection gets `forbidden` and no dep is called.
  - `TestCLIOnlyHelloStatus`: `Full` false → `blocks.set` gets `forbidden`.
  - `TestOwnersIsolated`: owner A's `blocks.set` never changes B's rules; `status` shows only own blocks; Apply receives the union.
  - `TestBadRequestBeforeApply`: invalid GroupBlock → `bad_request`, Apply not called.
  - `TestStateReplayOnStart`, `TestStateDroppedOnNewBoot`, `TestLogoffDropsOwner`, `TestOversizeMessageClosed` (> 1 MiB), `TestProtoMismatch`.
  - `TestApplyFailureKeepsOldState`: Apply error → state file unchanged, error `internal`.
  - Windows (tag `systemtest`): `TestPipeCallerCheck`: an in-process server whose Verify uses the real check with "expected path" = a copied test helper binary path: a client process started from that copy is served; the same binary started from another path is refused; `TestPipeDACLNoRemote`.
- [ ] **Step 2–4.** **Step 5: Commit** `feat(helper): zatvor-helper service with a caller-verified pipe API`.

### Task 4: WFP apply and connection reset

**Files:** Create `internal/helper/wfp/{ids.go,wfp_windows.go,wfp_other.go,wfp_systemtest_test.go}`, `internal/helper/connreset/{reset_windows.go,reset_other.go,reset_systemtest_test.go}`; add `github.com/tailscale/wf` to `go.mod`; NOTICE.

**Interfaces:**
- Produces: `wfp.Open() (*Engine, error)` (non-dynamic session; adds provider and sublayer if missing, sublayer weight 0xFFFF); `(*Engine) Apply(rs []rules.Rule) error`: in one transaction add every rule whose key is not present, delete every rule of our provider whose key is not in `rs` (rule keys map to deterministic filter GUIDs); `(*Engine) Cleanup() error`; `(*Engine) Close()`. App IDs via `wf.AppID(path)`; a path whose file does not exist is skipped (logged), never fails the whole set.
- Produces: `connreset.Reset(pids []int) (n int, err error)`: for each IPv4/IPv6 TCP row of the given PIDs in `ESTABLISHED` with a non-loopback remote, `SetTcpEntry` with `MIB_TCP_STATE_DELETE_TCB` (IPv6: `SetPerTcp6ConnectionEStats` is not a reset; for IPv6 rows we report them as not reset, logged; IPv6 relies on the block plus freeze fallback).

- [ ] **Step 1: Failing system tests** (Windows runner, admin, tag `systemtest`): copy `curl.exe` to `%TEMP%\zatvor-wfp-<rand>\c<rand>.exe`; start a local TCP listener on a LAN-ish address (the runner's primary IPv4) and one on `127.0.0.1`.
  - `TestProxyOnlyBlocksRemoteAllowsLoopback`: `proxy-only` for the copy: connect to the primary IPv4 listener fails (curl exit 7/28), `127.0.0.1` succeeds; system `curl.exe` (another path) still reaches the primary IPv4 listener.
  - `TestCutDeniesOurPort`: `cut` with deny port = listener A on loopback: A refused, loopback listener B allowed.
  - `TestApplyReplaceNoGap`: switch `cut` → `proxy-only` in a loop 200 times while a goroutine runs the copy against the remote listener every 20 ms: zero successful remote connects.
  - `TestSurvivesProcessExit`: apply in a child helper process (`--console` test mode), kill it, the block still holds; `Cleanup` removes every filter of our provider (enumerate: zero left) and nothing else (count of filters of other providers unchanged).
  - `TestResetKillsEstablished`: the copy holds a connection to the primary IPv4 listener (a long download); `Reset(pid)` → the server sees the connection closed within 1 s.
- [ ] **Step 2–4** (unit: `wfp_other.go` returns `ErrUnsupported`). **Step 5: Commit** `feat(helper): WFP per-app blocks and connection reset`.

### Task 5: zatvord helper client and sysapi.NetBlocker

**Files:** Modify `internal/sysapi/{sysapi.go,recorder.go}`; create `internal/helper/client/{client.go,dial_windows.go,dial_other.go,client_test.go}`; modify `internal/daemon` wiring.

**Interfaces:**
- Produces in `sysapi`:
  ```go
  type BlockRule = rules.GroupBlock // re-export, no import cycle (rules is pure)
  type NetBlocker interface {
      // SetBlocks replaces this user's whole desired set; it returns only after
      // the helper confirmed it (or an error).
      SetBlocks(ctx context.Context, bs []BlockRule) error
      ResetConns(ctx context.Context, pids []int) error
      // ProcessControl for processes we cannot open ourselves (elevated).
      Elevated() ProcessControl
      Status() HelperStatus // {State: "ok"|"absent"|"stopped"|"version"|"error"; Version string; Since time.Time}
  }
  ```
  Recorder: records `SetBlocks`/`ResetConns` into `safe-mode.jsonl`, reports `Status` `absent` with reason `safe_mode`.
- Produces: `client.New(opts) *Client` implementing `NetBlocker`: dial `\\.\pipe\zatvor-helper` with a 2 s timeout, `hello` on connect, one request at a time, reconnect with backoff 1 s → 30 s, and after every reconnect re-send the last desired set. `Status` changes are published to a channel the daemon fans out (SSE `helper`).
- Daemon: live mode on Windows uses `client.New`; safe mode and non-Windows use the Recorder. `GET /v1/helper` returns `HelperStatus`.

- [ ] **Step 1: Failing tests:** `TestClientReplaysAfterReconnect` (fake server drops the connection; the next connection receives the last set before any new call), `TestClientSerializes`, `TestClientAbsent` (no pipe → `absent`, `SetBlocks` returns `ErrHelperUnavailable` fast), `TestClientVersionMismatch` (→ `version`), `TestRecorderRecordsBlocks`.
- [ ] **Step 2–4.** **Step 5: Commit** `feat(daemon): helper client behind sysapi.NetBlocker`.

### Task 6: Protection with network blocks

**Files:** Modify `internal/settings` (v4), `internal/protect/{manager.go,view.go,validate.go}`, `internal/protect/match`, `internal/protect/freezer`, `internal/protect/fsm` (only if a per-group `keepFrozen` override is needed); tests.

**Interfaces:**
- Settings v4: `Protection.OnProblem string` (`"block"` default when empty, `"block+freeze"`, `"freeze"`); migration v3 → v4 sets nothing (empty reads as default).
- `protect.Deps.Blocker sysapi.NetBlocker` (nil = none).
- Each scan computes the desired `[]BlockRule`: per group with protection enabled and not paused/off/trusted: `Paths` per D3, `Level` = `cut` when the group's fsm state is `suspect` or `closed` (and OnProblem ≠ `freeze`), else `proxy-only` in system-proxy mode (`Mode == "tunnel"`), else `none`; `DenyLoopbackPorts` = our mixed and dev-tools inbound ports. If it differs from the last confirmed set, call `SetBlocks`.
- On the fsm `Freeze` action: (1) if helper `ok` and OnProblem ≠ `freeze`: `SetBlocks` with this group at `cut`, then `ResetConns(pids of the group)`; mark the group `cut` only after both returned; (2) if OnProblem is `block`: do not suspend (args-only processes of the group are suspended as before); `block+freeze`: also suspend; (3) if (1) failed for any reason: suspend as in stage 2 (fail-closed), record why in the view.
- With OnProblem `block` and a confirmed cut, the fsm close timer is disabled for that group (`Configure(closeAfter, keepFrozen=true)` while cut); «Закрыть сейчас» runs the polite close (Task 7).
- On `Resume`: lift the cut (back to the group's base level) before resuming any suspended process.
- On quit: D4. On adopt after a crash: the helper still holds the cut; the manager reads `status` blocks for its owner and treats those groups as cut until a fresh ok verdict (no resume without a probe, K11).
- View: `GroupView.Isolation` = `"cut"|"frozen"|"cut+frozen"|""`; `AppView.Status` adds `"cut"` («Сеть отключена»), `"proxy_only"` («Только через Затвор»), `"needs_devtools"` (D5), `"not_blockable_args"` (D3). Bypass detection (§7.8) reports nothing for a group under `proxy-only` (the kernel blocks it).

- [ ] **Step 1: Failing tests** (manager harness with a fake `NetBlocker` that records calls with timestamps and can fail):
  - `TestBadVerdictCutsBeforeFreeze` (block+freeze): calls in order `SetBlocks(cut)`, `ResetConns`, `Suspend`.
  - `TestBlockModeNoFreezeNoClose`: OnProblem `block`, bad verdict → cut, no `Suspend`, and after 10 min no `Terminate`.
  - `TestHelperFailFallsBackToFreeze`: `SetBlocks` error → `Suspend` at once, view says why.
  - `TestProxyOnlyInTunnelMode`: protection on, all OK, mode tunnel → every group at `proxy-only`; mode protection-only → `none`.
  - `TestNewTreePathAddedNextScan`: a child with a new image path appears in a cut group → the next `SetBlocks` includes it within one scan.
  - `TestArgsOnlyFrozen`: an `args:` app in a cut group is suspended even in `block` mode; the view says `not_blockable_args`.
  - `TestResumeLiftsCutFirst`, `TestQuitPolicies` (close/keep/resume per D4), `TestAdoptKeepsCut` (no lift before a fresh ok verdict), `TestOldGenerationDoesNotLift` (K14).
  - `TestPausedOrOffLiftsAll`: pause → every group `none` (and `proxy-only` lifted: pausing protection means apps work without it).
- [ ] **Step 2–4.** **Step 5: Commit** `feat(protect): cut protected apps' network through the helper`.

### Task 7: Polite close and elevated processes

**Files:** Create `internal/proc/politeclose/{close.go,close_windows.go,close_other.go}`; modify `internal/protect/freezer`, `internal/protect/manager.go`; tests.

**Interfaces:**
- Produces: `politeclose.Close(ids []sysapi.ProcID, grace time.Duration) (closed, remaining []sysapi.ProcID)`: verifies each ProcID on a handle, `EnumWindows` for visible top-level windows owned by those PIDs, `PostMessage(WM_CLOSE)`, waits on the process handles up to `grace`. Never terminates.
- Freezer: `ClosePolitely(group string) (closed, remaining int, err error)`: resume the group's suspended processes (journal updated), then `politeclose.Close` with 30 s. Used only when the group is cut (Task 6); otherwise `Close` (stage 2 terminate-in-freeze).
- Elevated (R3.8): when `Suspend`/`Resume`/`Terminate` returns `ErrAccessDenied` and the helper is `ok`, the freezer retries through `Blocker.Elevated()`; the journal entry records `via: "helper"`; the app shows as protected. Without the helper: stage 2 behaviour.

- [ ] **Step 1: Failing tests:** unit with fakes: `TestPoliteCloseOnlyWhenCut`, `TestPoliteCloseNeverTerminates` (remaining processes stay, status `close_pending`), `TestElevatedViaHelper`, `TestElevatedWithoutHelperNotProtected`. Windows systemtest: `TestPoliteCloseWindow` spawns a `testguard` child that opens a top-level window (new `-window` flag in `testguard/child`) and exits on `WM_CLOSE`; `Close` returns it in `closed` within 5 s; a child with a window that ignores `WM_CLOSE` (`-window-ignore-close`) is in `remaining` after the grace and still running. `TestHelperSuspendsElevatedChild` (runner is elevated; the test starts the helper core in-process and a medium-integrity zatvord-side client cannot be simulated on the runner: covered by unit tests plus the session/SID checks in Task 3's `TestProcOpsOwnUserOnly`).
- [ ] **Step 2–4.** **Step 5: Commit** `feat(protect): polite close under a network cut; elevated apps through the helper`.

### Task 8: API, CLI and UI

**Files:** Modify `internal/api` (routes, codes, catalog ru/en), `cmd/zatvor` (`status` shows the helper line), `ui/src` (panel Программы, Настройки, Проверка, popup texts), `ui/src-tauri` (types), tests.

**Interfaces:**
- API: `GET /v1/helper`; SSE `helper`; `PATCH /v1/protection` accepts `onProblem`; protection view fields from Task 6.
- UI texts (ru/en): popup with a cut group: «Сеть программ отключена — VPN недоступен» with «Закрыть программы» (polite) and no countdown in `block` mode; Программы rows: «Только через Затвор», «Сеть отключена», «Нужна маршрутизация для инструментов» (+ switch), «Будет заморожена: выбрана по аргументам»; Настройки → Защита: «Когда что-то не так» (Отключать сеть / Отключать сеть и замораживать / Только замораживать), disabled with the reason when the helper is not `ok`; Проверка: a «Служба Затвора» row (работает / не установлена (портативная версия) / остановлена / другой версии).
- CLI `zatvor status`: `helper: ok 0.x.y` / `helper: absent`.

- [ ] **Step 1: Failing tests:** API route tests, vitest for the new rows and the setting, Playwright screenshot baselines for the popup with a cut group (light/dark, ru), Rust type test.
- [ ] **Step 2–4.** **Step 5: Commit** `feat(ui): network cut status, helper status and the on-problem setting`.

### Task 9: MSI installs the service

**Files:** Modify `installer/zatvor.wxs`, `installer/build.ps1`, `installer/test-msi.ps1`, `cmd/zatvor/uninstall.go`.

**Interfaces:**
- MSI: component `HelperExe` with `zatvor-helper.exe`, `ServiceInstall` (name `ZatvorHelper`, display «Служба Затвора», `Start="auto"`, `Account="LocalSystem"`, `ErrorControl="normal"`, `Vital="yes"`, failure actions restart after 5 s ×3 via `util:ServiceConfig`), `ServiceControl` (start on install, stop + remove on uninstall, stop before upgrade). Uninstall custom action runs `zatvor-helper.exe --cleanup` after the service stops (`Return="check"`, ignored if the exe is gone).
- `test-msi.ps1`: new scenario D: install; service running; `zatvor status` shows `helper: ok`; with a live daemon (no variable after Task 1) configure protection for a copied `curl.exe` and mode tunnel; the copy cannot reach the primary IPv4 listener but reaches it through the proxy; stop the daemon (kill) → still blocked; uninstall → service gone, zero filters of our provider, copy reaches the listener directly.
- Portable build: no helper exe in the zip (unchanged), `status` says `absent`.

- [ ] **Step 1:** Scenario D written first (fails on the current MSI). **Step 2–4.** **Step 5: Commit** `feat(installer): install and remove the helper service`.

### Task 10: CI

**Files:** Modify `.github/workflows/ci.yml`.

- [ ] **Step 1:** `systemtest-windows` matrix gets `./internal/helper/...` and the new protect/politeclose packages; `package-windows` builds and packs `zatvor-helper.exe`; the MSI test job runs scenario D.
- [ ] **Step 2:** Push; CI green twice in a row on the branch (record run ids). **Step 3: Commit** `ci: helper system tests and the MSI service scenario`.

### Task 11: Docs and the acceptance checklist

**Files:** Create `docs/decisions/0017-helper-and-network-blocks.md`, `docs/checklists/stage-3a.md` (Russian); modify `docs/STATUS.md`, `CHANGELOG.md`, `README.md`, `README.en.md` (what the service does; "Что Zatvor меняет в системе"), `docs/known-pitfalls.md`, `NOTICE` (`tailscale/wf`), spec §16 Q2.4 note pointing at D2.

- [ ] **Step 1:** ADR 0017: helper API and caller check, owners, WFP layout and lifetime, block levels, fallback, D1–D7.
- [ ] **Step 2:** Checklist (Russian), Artur's PC, portable safe build only: the Проверка row shows «Служба: не установлена (портативная версия)», the new setting is shown disabled with the reason, nothing else changes. What was verified on the runners and how (run ids). Nothing is installed on his PC.
- [ ] **Step 3:** STATUS, CHANGELOG, README. **Step 4: Commit** `docs: stage 3a helper, network blocks, checklist`.
