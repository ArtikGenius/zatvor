# Stage 2: App protection (Windows) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Apps the user marks as protected (Claude, Claude Code, Codex, Cursor, browsers, any exe) never reach the network with a wrong address. When the tunnel drops, the exit leaves the allowed set or a protected service sees the wrong address, their whole process trees freeze at once and resume only after a fresh positive check from the current network. If the address does not return in 60 s, they are closed while still frozen. The same protection works with an external VPN ("только защита"), for one command (`zatvor run`), and it is visible and controllable in the tray popup, the panel and the CLI, with history, VPN health and quiet notifications.

**Architecture:** A new `internal/protect` package in zatvord owns protection. A pure per-group automaton (`protect/fsm`) decides; it has no I/O and runs on fake clocks in tests. Around it sit the inputs: the process table and matcher (`proc/ptable`, `protect/match`), probes (`probe`), network and power events (`netwatch`) and engine state. The output is the freezer (`protect/freezer`), which acts only through `sysapi.ProcessControl` on verified handles and keeps a freeze journal. In safe mode `ProcessControl` is the Recorder, so nothing is frozen on a developer's or Artur's PC. `protect.Manager` schedules the cadences, serves the API and feeds `history` (events, stats, notification policy). The UI and CLI only read and command through the local API.

**Tech Stack:** Go 1.27.4 (`golang.org/x/sys/windows`: Toolhelp32, `NtQueryInformationProcess`, `GetExtendedTcpTable`, `NotifyIpInterfaceChange`/`NotifyRouteChange2`, `PowerRegisterSuspendResumeNotification`, `GetIpNetTable2`, WinHTTP `WinHttpGetProxyForUrl`); Rust 1.97.0 with tauri 2.12.7 and `tauri-plugin-notification` (2.x matching tauri, Windows backend WinRT via `tauri-winrt-notification`, checked in `Cargo.lock`); Vite + TypeScript + Preact, Vitest, Playwright as in 1c. CLDR `windowsZones.xml` (Unicode licence, added to `NOTICE`) as embedded data.

**Spec:** `docs/superpowers/specs/2026-11-19-zatvor-design.md` §7 (all), §8, §9, §10, §12, §13, §16 (Q2.3, Q2.4, Q2.7, Q2.8, R3.7–R3.10, B1). Brief `brief/BRIEF.md` §2.1 (Kordon: what to take), §5.2, §5.5, §6 (Заморозка программ, Windows), §13 stage 2. `docs/known-pitfalls.md` §0 (K1–K29). ADRs 0004, 0012, 0013, 0014. Approved mockups: `ui/design/{Main,TrayPaused,TrayLight,FirstRunApps,Panel}.dc.html`.

## Global Constraints

- Everything in the 1b and 1c Global Constraints still holds (safe mode default, journal before change, loopback only, no secrets in logs/errors/API bodies/diag, one action = one request, no telemetry, CSP and no-inline-style rules, ru/en for every error code).
- **Freezing safety.** Every suspend, resume and terminate goes through `sysapi.ProcessControl`. In safe mode it is the Recorder. In tests it is wrapped so that `testguard.Check` must pass first (ADR 0004): no test touches a process it did not spawn. Product code never selects a process to act on by anything but a matched rule plus a verified `ProcID` (PID + creation time, re-checked on the same handle before acting, K2).
- **Never our own processes (K1, R3.9).** Own set = this zatvord, its supervisor, its Xray, every process whose image path is a file in Zatvor's own install directory (`zatvor-ui.exe`, `zatvor.exe`, `zatvord.exe`, `xray.exe` next to `zatvord.exe`), and every WebView2 process whose command line holds `--user-data-dir=` equal to our web-view data folder (`%LOCALAPPDATA%\dev.zatvor.ui\EBWebView`, case-insensitive). Never excluded by exe name alone and never by subtree of a non-own process.
- **Cadences (spec §7.3, §7.4).** Process scan every 250 ms while any group is not OK, 2 s while all OK. Our tunnel modes: tunnel check every 60 s while OK; route check every 2 min and at once on connect, profile/routing change, network change and wake. Protection-only: IP check every 5 s; route check every 2 min + events. Trouble: 2 s for the first minute, then 10 s (K24). DNS `whoami.akamai.net`: one A query at most every 10 min and on network change, never TXT (K23). Offline: one retry after 2 s before declaring offline (K18). Every probe uses a new HTTP client without keep-alive and is stamped with the network generation (K14).
- **Close in freeze (§7.5).** After 60 s frozen without a positive verdict, close while still frozen (TerminateProcess on the verified handle, never resume first). The setting "Не закрывать программы" keeps them frozen; "Закрыть сейчас" closes at once. No polite close in stage 2.
- **Results are tri-state** (ok / bad / unknown, K13). Unknown never becomes OK; a stale-generation result is dropped (K14); any answer outside the allowed set, however late within the probe window, counts (K15); answers inside one allowed country agree (K17); IPv4 and IPv6 are judged separately (K16).
- **Allow-list (§7.6).** Never auto-filled, home IP never auto-allowed, IPv6 confirmed separately, last local change undoable (K19–K21). Trusted networks only from the panel with a confirmation, with a warning in proxy mode (K22).
- **Elevated processes (R3.8):** if a matched process cannot be opened with `PROCESS_SUSPEND_RESUME`, it is shown "не защищён: запущен от администратора" and never counted as protected.
- **Budgets (§12):** zatvord idle CPU < 0.5 % average over 10 min with protection on, all groups OK and no UI subscribed; zatvord private working set ≤ 60 MB (as measured in 1c).
- **Notifications are local only.** MSI build: WinRT toasts with the AppUserModelID `dev.zatvor.ui` set on the Start-menu shortcut. Portable build: no toast (it writes no shortcut); the popup shows the message instead. A short tunnel drop gives one quiet "VPN моргнул на N с"; the same leak kind at most once per 24 h.
- **Artur's PC:** only the portable safe-only build. Real freezing is verified on GitHub Windows runners only, on processes the test spawned.
- Working mode: per-task review only for Tasks 3, 4, 5, 6, 9 and 11 (automaton, own-process exclusion, freezer, probes, manager, `zatvor run`). Other tasks get no separate review; the final whole-branch review covers everything.

## Review Focus

1. A user rule matches our own UI or its WebView2 children (protect "msedgewebview2.exe", or an `args:` that also occurs in our command lines). Our processes are never suspended, the popup still opens while the group is frozen (K1). Owners: Task 4 (unit), Task 15 (selftest).
2. zatvord crashes or is killed while apps are frozen, once or in a loop. A restarted daemon adopts the journal, keeps them frozen and resumes only after a fresh positive check; a supervisor that gives up closes them (or keeps them with "Не закрывать"), and none stays frozen until reboot (K3, K11, Q2.3). Owners: Tasks 5, 9.
3. The network changes or the PC sleeps while a probe is in flight. The old answer never releases a group; after wake nothing resumes before a probe of the new generation (K11, K14). Owners: Tasks 3, 9.
4. A PID is reused between the scan and the action, or a protected app exits and another starts with its PID. The action is refused and nothing else is touched (K2). Owner: Task 5.
5. A protected app is started while its group is frozen, or runs elevated. The new process is frozen within one scan period (250 ms + scan time); the elevated one is shown "не защищён", never "защищён" (K6, R3.8). Owner: Task 9.

Each line has its test in the owning task.

## Decisions this plan takes (for Artur's review)

- **D1 Own processes** are identified as in Global Constraints (install directory + our WebView2 `--user-data-dir`), so no start-up race exists before the UI registers.
- **D2 "Пауза" in the popup (Artur's choice, 2026-12-03)** turns protection off for 15 minutes or 1 hour, after a warning and a confirmation ("Программы будут выходить в сеть без проверки адреса"). Frozen apps are resumed, nothing is frozen or closed while paused, the popup and tray show the time left, and "Включить защиту" ends it early. When the pause ends, every group with running apps goes to `checking` and needs a fresh probe like after a network change; an app running at that moment is frozen only on a bad verdict. Turning protection off for good is a panel switch with its own confirmation.
- **D3 The 60 s close timer** runs in every frozen state, including before the first positive check of a session.
- **D4 Proxy-ignoring apps (§7.8)** are detected from the TCP table: in system-proxy mode a protected process with an established TCP connection to a non-loopback address bypasses the proxy. It is shown "не защищён: идёт мимо прокси" with the offers of §7.8.
- **D5 DNS (§7.2):** a freeze comes only from the config analysis (a protected service's domains resolved outside the proxy path). The runtime `whoami.akamai.net` check is a warning.
- **D6 Tunnel volume probe** (stage 1 finding: XHTTP passed a tiny check and then hung): after every connect and recovery the engine downloads 128 KiB through the tunnel from `https://speed.cloudflare.com/__down?bytes=131072`; failure means not connected. Added to "What Zatvor sends".
- **D7 Failover (R3.7)** goes only to profiles the user put on a fallback list, in order, and only when that profile's last confirmed exit country is allowed by every group with protected apps running. Off by default.
- **D8 `zatvor run` with no daemon** exits 69 (the address cannot be confirmed).

---

## File Structure

- `internal/atomicfile` (new): the one temp-file + fsync + rename writer; `daemon`, `api`, `settings`, `store`, `devtools`, `journal`, `geo/assets` use it.
- `internal/settings`: v3 with `Protection`.
- `internal/protect/rules` (new): allow-list evaluation, suggestions.
- `internal/protect/fsm` (new): the per-group automaton.
- `internal/proc/ptable` (new): process snapshot (Windows; fake elsewhere).
- `internal/protect/catalog` (new): embedded app presets (`catalog.json`), installed detection.
- `internal/protect/match` (new): rules → matched process trees, own-process exclusion.
- `internal/proc/freeze`: `Terminate`, elevation check. `internal/protect/freezer` (new): tree actions, freeze journal, adopt, give-up policy.
- `internal/probe` (new): IP checks per family, route trace, DNS, time zone, probe paths (our inbound, system proxy via WinHTTP, env, Claude settings).
- `internal/netwatch` (new): address/route change, suspend/resume, default gateway MAC.
- `internal/engine`: periodic check, volume probe, network events, failover.
- `internal/protect` (new): `Manager`; `internal/history` (new): event log, stats, notification policy.
- `internal/api`, `internal/daemon`, `internal/supervisor`, `internal/diag`, `cmd/zatvor`, `cmd/zatvord`.
- `ui/`: popup, paused popup, first-run step 3, panel sections Программы, Разрешённые адреса, Сети, Проверка, Статистика и история; tray; notifications.
- `installer/zatvor.wxs` (AUMID on the shortcut), `.github/workflows/ci.yml`, `scripts/ci/ui-selftest.ps1`.
- Docs: ADR 0015 (protection engine), ADR 0016 (process identity and own-process exclusion), README/README.en "What Zatvor sends", `docs/checklists/stage-2.md`, STATUS, CHANGELOG.

---

### Task 1: One atomic writer, and the deferred routing-edit test

**Files:** Create `internal/atomicfile/atomicfile.go` (+ test); modify the seven copies (`daemon/daemon.go:590`, `settings/settings.go:155`, `geo/assets/assets.go:694`, `api`, `store`, `devtools`, `journal`); `internal/subsvc` test.

**Interfaces:**
- Produces: `atomicfile.Write(path string, data []byte, perm fs.FileMode) error` (temp file in the same dir, write, fsync, close, rename, fsync dir where the OS allows) and `atomicfile.WriteWithBackup(path string, data []byte, perm fs.FileMode, bak string) error` (copies the current file to `bak` first, as `settings` does). An empty `data` over a non-empty file returns `atomicfile.ErrRefuseEmpty`.

- [ ] **Step 1: Failing tests.** `TestWriteReplaces`; `TestWriteRefusesEmptyOverData`; `TestCrashBeforeRenameKeepsOld` (hook between write and rename returns an error: the old content stays, no temp file is left); `TestBackupKeptBeforeReplace`. In `subsvc`: `TestRoutingEditDuringFetchSurvives` (STATUS deferred 1c: an `Edit` of routing while a fetch is in flight is not lost when the fetch saves).
- [ ] **Step 2:** `go test ./internal/atomicfile/... ./internal/subsvc/...` fails.
- [ ] **Step 3:** Implement; replace the seven copies; fix the subsvc race by merging the routing choice from the current store document at save time.
- [ ] **Step 4:** `go test ./...` and `go vet ./...` pass.
- [ ] **Step 5: Commit** `refactor: one atomic file writer; keep a routing edit made during a fetch`.

### Task 2: Settings v3 and the allow rules

**Files:** Modify `internal/settings/settings.go`; create `internal/protect/rules/rules.go`; tests.

**Interfaces:**
- Produces in `settings`: `CurrentVersion = 3`; `Settings.Protection Protection`;
  `Protection{Enabled bool; Mode string ("tunnel"|"protection-only"); KeepFrozen bool; CloseAfterSec int (60); Groups []Group; Trusted []TrustedNet; Failover Failover}`;
  `Group{ID, Name string; Apps []AppRef; Rule Rule}`; `AppRef{Catalog, Path, Exe, Args string}` (exactly one set);
  `Rule{TunnelOnly bool; Countries []string; CIDRs []string}`; `TrustedNet{MAC, Name string}`; `Failover{Enabled bool; Profiles []string}`.
  v2 → v3 migration: `Protection{Enabled:false, Mode:"tunnel", CloseAfterSec:60}`, no groups.
- Produces in `rules`: `type Verdict string` (`"ok"|"bad"|"unknown"`); `Evaluate(r settings.Rule, obs Observation) Verdict` with `Observation{Family int (4|6); Answers []Answer; TunnelUp bool; TunnelExit []netip.Addr; TunnelCountry string; Country func(netip.Addr) string}` and `Answer{Service string; Addr netip.Addr}`; `Suggest(r settings.Rule, exitV4, exitV6 netip.Addr, country string) []Suggestion` with `Suggestion{Kind ("country"|"ipv4"|"ipv6"); Value string}`.

- [ ] **Step 1: Failing tests.**
  - `TestMigrateV2ToV3`: v2 file → v3, protection off, `CloseAfterSec 60`, other fields kept; every protection field round-trips save → load (K31).
  - `TestEvaluateCountry`: rule `Countries ["NL"]`; answers 185.12.40.17 and 185.12.41.9 (both NL, different IPs) → ok (K17); one more late answer 5.8.1.1 (RU) → bad (K15); zero or one answer → unknown.
  - `TestEvaluateCIDR`: `CIDRs ["185.12.40.0/24"]` allows 185.12.40.17, not 185.12.41.9; a v6 CIDR does not allow any v4 and the reverse (K20).
  - `TestEvaluateTunnelOnly`: `TunnelOnly` with TunnelUp and the answer equal to a tunnel exit, or in the tunnel exit country → ok; TunnelUp false → bad; answer in another country → bad.
  - `TestEmptyRuleNeverOK`: a rule with nothing set → bad for any answer (never auto-filled, K19).
  - `TestSuggestNeverHome`: `Suggest` only proposes the given tunnel exit values; IPv4 and IPv6 come as separate suggestions; values already allowed are not proposed.
- [ ] **Step 2:** Tests fail. **Step 3:** Implement. **Step 4:** Pass. **Step 5: Commit** `feat(settings,protect): settings v3 and allow rules`.

### Task 3: The protection automaton

**Files:** Create `internal/protect/fsm/fsm.go`, `fsm_test.go`, `fsm_prop_test.go`.

**Interfaces:**
- Produces: `type State string` = `"idle"` (no matched process running), `"checking"` (running, no verdict of this generation yet, not frozen), `"ok"`, `"suspect"` (frozen, waiting), `"paused"` (protection paused by the user until a time; nothing frozen), `"closed"` (closed after the timer, until the next positive verdict), `"off"` (protection disabled or the network is trusted).
- Produces: `type Input struct{Kind InputKind; At time.Time; Gen uint64; Verdict rules.Verdict}` with kinds `AppsRunning`, `AppsGone`, `Verdict`, `TunnelDown`, `NetChange`, `Sleep`, `Wake`, `UserPause`, `UserResume`, `CloseNow`, `Tick`, `Disable`, `Enable`, `Trusted`, `Untrusted`.
- Produces: `type Group struct` (unexported state) with `New(closeAfter time.Duration, keepFrozen bool) *Group`, `(*Group) Step(in Input) []Action` and `(*Group) View() View`; `Action` kinds `Freeze`, `Resume`, `Close`, `WantProbe` (fast cadence), `Notify`; `View{State State; Since time.Time; CloseAt *time.Time; Reason string; Gen uint64}`.
- Transition rules (the tests pin them): `checking`/`suspect` + `Verdict ok` of the current generation → `ok` (+`Resume` if frozen); `ok` + `Verdict bad` → `suspect` + `Freeze`; `ok` + `Verdict unknown` → stays `ok`, `WantProbe`, and a second consecutive unknown of the same generation → `suspect` + `Freeze` (K18); `TunnelDown`, `Sleep` → `suspect` + `Freeze` at once; `NetChange`/`Wake` → generation bump, `ok` → `checking` (no freeze, `WantProbe`), frozen stays frozen; a verdict with `Gen` < current is ignored (K14); `Tick` with `At ≥ Since+closeAfter` in `suspect` and not `keepFrozen` → `closed` + `Close`; `CloseNow` in `suspect` → `closed` + `Close`; `UserPause{Until}` from any state but `off` → `paused` (+`Resume` if frozen), no verdict, tunnel or network input changes it; `Tick` with `At ≥ Until` or `UserResume` → `checking` with a generation bump (`WantProbe`), or `idle` when no app runs; `AppsGone` → `idle` (no notification, K7); `AppsRunning` in `idle` → `checking`, or `suspect` + `Freeze` if the last verdict of this generation was not ok (K6).

- [ ] **Step 1: Failing tests** (table-driven, fake times): one test per rule above, named `TestOKBadFreezes`, `TestUnknownTwiceFreezes`, `TestStaleVerdictIgnored`, `TestWakeNeedsFreshProbe`, `TestCloseAfter60s`, `TestKeepFrozenNeverCloses`, `TestPauseResumesAndIgnoresTunnel`, `TestPauseEndsInChecking`, `TestPauseEndBadFreezes`, `TestAppsGoneNoNotify`, `TestNewProcessWhileFrozen`.
- [ ] **Step 2: Property test** `TestEveryStateHasExit` (random input sequences, seeded, 10 000 runs): from every reached state except `off`, a fresh-generation `Verdict ok` followed by `AppsRunning` leads to `ok` within 2 steps (K8); no step goes to `ok` from a stale generation; `unknown` never produces `ok`; the number of `Freeze` actions minus `Resume` and `Close` is 0 or 1 at all times, and 0 whenever the state is `paused`.
- [ ] **Step 3:** Tests fail. **Step 4:** Implement (no I/O, no goroutines, no clock reads). **Step 5:** Pass with `-race -count=3`. **Commit** `feat(protect): per-group protection automaton`.

### Task 4: Process table, catalog and matching with own-process exclusion

**Files:** Create `internal/proc/ptable/{ptable.go,ptable_windows.go,ptable_other.go}`, `internal/protect/catalog/{catalog.go,catalog.json}`, `internal/protect/match/match.go`; tests.

**Interfaces:**
- Produces: `ptable.Proc{ID sysapi.ProcID; PPID int; Image string (full path, "" if not readable); Cmdline string ("" if not readable); Elevated bool}`; `type Table interface{ Snapshot() ([]Proc, error) }`; `ptable.New() Table` (Windows: `CreateToolhelp32Snapshot`, then per new `ProcID` once: `QueryFullProcessImageNameW`, `NtQueryInformationProcess(ProcessCommandLineInformation)`, and `Elevated = true` when `OpenProcess(PROCESS_SUSPEND_RESUME)` fails with access denied; cached by `ProcID`, the cache pruned to live entries each snapshot).
- Produces: `catalog.Load() []App` with `App{ID, Name, NameEN, Category ("ai"|"work"|"freelance"|"crypto"|"messengers"|"browsers"); Exe []string; Args []string; Paths []string (with `%LOCALAPPDATA%` etc.); Services []string (trace hosts); Proxy ("system"|"env")}`; `catalog.Installed(a App, env func(string) string) bool` (any `Paths` entry exists; read-only).
  Minimum catalog: Claude (`claude.exe` under `%LOCALAPPDATA%\AnthropicClaude`; services `claude.ai`, `api.anthropic.com`), Claude Code (`args:@anthropic-ai/claude-code` and `%USERPROFILE%\.local\bin\claude.exe`; `api.anthropic.com`; env), ChatGPT (`ChatGPT.exe`; `chatgpt.com`), Codex (`codex.exe`, `args:@openai/codex`; `api.openai.com`, `chatgpt.com`; env), Cursor (`Cursor.exe`), Gemini CLI (`args:@google/gemini-cli`; env), browsers (`chrome.exe`, `msedge.exe`, `firefox.exe`, `brave.exe`, `opera.exe`), messengers (`Telegram.exe`, `Discord.exe`, `WhatsApp.exe`), work (`slack.exe`, `Zoom.exe`, `Notion.exe`).
- Produces: `match.Own{InstallDir string; WebViewDataDir string; PIDs []sysapi.ProcID}`; `match.Match(procs []ptable.Proc, groups []settings.Group, cat []catalog.App, own match.Own) map[string][]Tree` (group ID → trees) with `Tree{Root ptable.Proc; All []ptable.Proc}`. A process matches by exact image path, by exe base name (case-insensitive), or by `args:` substring of the command line. A tree is the matched process plus every descendant (verified by parent PID and a parent creation time earlier than the child's), minus own processes; a process in two groups belongs to the first. Own processes are never in any tree, wherever they sit.

- [ ] **Step 1: Failing tests** (fake process lists):
  - `TestOwnWebViewNeverMatched`: group with `Exe "msedgewebview2.exe"`; processes: our UI at `<install>\zatvor-ui.exe`, two `msedgewebview2.exe` with `--user-data-dir="C:\Users\Тест Пользователь\AppData\Local\dev.zatvor.ui\EBWebView"` (Cyrillic, spaces, quoted), one foreign `msedgewebview2.exe` with another data dir → only the foreign one matches (K1).
  - `TestOwnByInstallDirNotName`: a foreign `zatvor-ui.exe` outside the install dir is not own; `xray.exe` from another folder (Happ's) is not own.
  - `TestArgsMatch`: `node.exe` with `...\node_modules\@anthropic-ai\claude-code\cli.js` matches `args:@anthropic-ai/claude-code` (slash-insensitive); a plain `node.exe` does not.
  - `TestTreeIncludesDescendants` (MCP servers, `git`, `curl` under Claude Code) and `TestPidReuseBreaksParentLink` (child whose PPID names a process created after it is not in the tree, K2/K5).
  - `TestZatvorRunExcluded`: `zatvor.exe run` from the install dir inside a protected terminal is own; its child command is in the terminal's tree (R3.9).
  - `TestInstalledReadOnly`: `Installed` with a temp `%LOCALAPPDATA%` containing the Claude path → true; no file is created.
  - Windows-only unit test `TestSnapshotSelf` (runs on the runner without the systemtest tag: reads only): the snapshot contains this test process with its own image path and command line.
- [ ] **Step 2:** Fail. **Step 3:** Implement. **Step 4:** Pass; `GOOS=windows go vet ./...`. **Step 5: Commit** `feat(protect): process table, app catalog, matching without our own processes`.

### Task 5: Freezer: tree actions, journal, adopt, give-up policy

**Files:** Modify `internal/proc/freeze/{freeze.go,freeze_windows.go}`, `internal/sysapi/{sysapi.go,recorder.go}`; create `internal/protect/freezer/freezer.go`; modify `internal/supervisor/supervisor.go`, `cmd/zatvord`; tests.

**Interfaces:**
- Produces: `freeze.Terminate(id sysapi.ProcID) error` (same verified-handle pattern; `PROCESS_TERMINATE`); a real `sysapi.ProcessControl` for live mode: `freeze.Control{}`.
- Produces: `freezer.New(pc sysapi.ProcessControl, path string) (*Freezer, error)` (journal `freezes.json` in the data dir, written with `atomicfile.Write`); `(*Freezer) Freeze(group string, procs []ptable.Proc) (frozen []sysapi.ProcID, notProtected []NotProtected)`; `Resume(group string) error`; `Close(group string) (closed int, err error)`; `Adopt(alive func(sysapi.ProcID) bool) map[string][]sysapi.ProcID` (start-up: entries whose process is gone are dropped, the rest stay frozen and are returned per group; nothing is resumed); `Frozen() map[string][]sysapi.ProcID`. `NotProtected{ID sysapi.ProcID; Why ("elevated"|"gone"|"error")}`.
- The journal holds per process the group, `ProcID`, how many suspends we applied (exactly one) and the time. Resume and Close remove entries only after the action succeeded or the process is gone.
- Supervisor: on give-up it reads `freezes.json` and, by the policy in settings (`KeepFrozen` false: terminate each verified entry; true: leave them and write a give-up marker the UI shows), then reverts the change journal as before (Q2.3).

- [ ] **Step 1: Failing tests** (fake `ProcessControl` that records calls and can fail per PID):
  - `TestFreezeWholeTreeJournaledFirst`: the journal entry for a process is written before its `Suspend` call (crash-safe order).
  - `TestResumeExactlyOnce`, `TestCloseWhileFrozenNeverResumes` (calls are `Suspend…, Terminate…`; no `Resume`).
  - `TestElevatedNotProtected`: `Suspend` returns access denied → reported `elevated`, not journaled.
  - `TestAdoptKeepsFrozen`: a journal from a crashed run with two live and one gone process → returns two, drops one, makes no `Resume` call (K3/K11).
  - `TestPidReuseRefused`: a `ProcID` whose creation time no longer matches → the fake reports mismatch, nothing else is acted on (K2).
  - `TestSupervisorGiveUpCloses` and `TestSupervisorGiveUpKeepFrozen` (supervisor package, fake control).
  - systemtest (Windows, tag `systemtest`): `TestFreezeCloseOwnChildren` spawns two `testguard` children (parent and grandchild tree), freezes them through `freezer` with a `testguard`-checked control, asserts the counter stops, closes them, asserts both exited and the journal is empty.
- [ ] **Step 2:** Fail. **Step 3:** Implement. **Step 4:** Pass (unit locally, systemtest on CI). **Step 5: Commit** `feat(protect): freezer with journal, adopt and supervisor give-up policy`.

### Task 6: Probes

**Files:** Create `internal/probe/{ip.go,trace.go,dns.go,tz.go,path.go,path_windows.go,windowszones.go}`; move the engine's IP check onto it; tests.

**Interfaces:**
- Produces: `probe.Path` (how a probe reaches the network): `Via(socksAddr, user, pass)` (our probe or mixed inbound), `SystemProxy()` (Windows: WinHTTP `WinHttpGetProxyForUrl` per URL, auto-detect and PAC included; re-read each probe), `EnvProxy(url string)`, `Direct()`.
- Produces: `probe.IPv4Services = []string{"https://api.ipify.org", "https://ipv4.icanhazip.com", "https://v4.ident.me"}`, `probe.IPv6Services = []string{"https://api6.ipify.org", "https://ipv6.icanhazip.com", "https://v6.ident.me"}`; `probe.IP(ctx, p Path, family int, services []string, gen uint64) Result` that waits for every service up to 10 s (no early return, K15) and returns `Result{Gen uint64; At time.Time; Answers []rules.Answer; Status ("ok"|"bad"|"unknown"|"none")}` (`none`: no service of that family reachable and the path has no route of that family, shown as "IPv6 нет").
- Produces: `probe.Trace(ctx, p Path, host string, gen uint64) TraceResult{Gen; At; IP netip.Addr; Loc string; Status}` (GET `https://<host>/cdn-cgi/trace`, parse `ip=` and `loc=`; a 404 or missing fields → unknown, never bad).
- Produces: `probe.Resolver(ctx, gen) DNSResult{Gen; At; Resolver netip.Addr; Status}` (one A query of `whoami.akamai.net` through the system resolver).
- Produces: `probe.TimeZoneCountry() string` (Windows: `GetDynamicTimeZoneInformation` key → territory via embedded CLDR `windowsZones`; re-read on every call, K29).
- Produces: `probe.WithRetry(ctx, f func() Result) Result`: one retry after 2 s when the first result is unknown (K18).
- The engine's `TunnelCheck` becomes a thin call of `probe.IP` (family 4 decides; family 6 is reported as `CheckResult.IPv6Status`).

- [ ] **Step 1: Failing tests** (httptest servers, a fake SOCKS dialer):
  - `TestIPWaitsForLateAnswer`: two services answer A in 10 ms, the third answers B in 3 s → `Answers` holds all three (K15).
  - `TestIPFreshClientNoKeepAlive`: two probes open two connections to the test server (no reuse).
  - `TestIPv6None`: v6 services unreachable on a v4-only fake path → `none`.
  - `TestTraceParse`: body with `ip=185.12.40.17\nloc=NL` → ok; 404 → unknown; body without `ip=` → unknown.
  - `TestRetryOnce`: unknown then ok → ok, exactly two calls, 2 s on a fake clock.
  - `TestTimeZoneTable`: `"Russian Standard Time"` → `RU`, `"W. Europe Standard Time"` → `DE` (CLDR default territory `001` mapping), unknown key → "".
  - `TestEnginesCheckUsesProbe`: engine tests stay green with the IP check now from `probe`.
  - Windows-only `TestSystemProxyReadsEachTime`: two calls with the proxy setting changed in between (via a fake WinHTTP seam) return two different paths.
- [ ] **Step 2:** Fail. **Step 3:** Implement. **Step 4:** Pass. **Step 5: Commit** `feat(probe): IP per family, route trace, DNS, time zone, probe paths`.

### Task 7: Network and power events

**Files:** Create `internal/netwatch/{netwatch.go,netwatch_windows.go,netwatch_other.go}`; tests.

**Interfaces:**
- Produces: `netwatch.Event{Kind ("net"|"sleep"|"wake"); At time.Time}`; `netwatch.Start(ctx) (<-chan Event, error)` (Windows: `NotifyIpInterfaceChange` + `NotifyRouteChange2` coalesced over 500 ms into one `net`; `PowerRegisterSuspendResumeNotification` with `DEVICE_NOTIFY_CALLBACK`: `PBT_APMSUSPEND` → `sleep`, `PBT_APMRESUMEAUTOMATIC` → `wake`); `netwatch.GatewayMAC() (string, error)` (default IPv4 route via `GetBestRoute2` to 0.0.0.0, then `GetIpNetTable2` entry for the next hop; lower-case `aa:bb:…`). Other OSes: a channel that never fires, `GatewayMAC` returns `ErrUnsupported`.
- Virtual and container adapters (Hyper-V `vEthernet`, WSL, Docker, Wintun of other VPNs is *not* ignored) are ignored for `net` events by interface type/description (brief §6).

- [ ] **Step 1: Failing tests:** `TestCoalesce` (five raw notifications within 200 ms → one event; a seam feeds raw notifications); `TestIgnoreVirtualAdapters`; Windows-only (no tag, read-only) `TestGatewayMACShape` (on the runner: a MAC of the right shape or `ErrNoGateway`).
- [ ] **Step 2:** Fail. **Step 3:** Implement. **Step 4:** Pass. **Step 5: Commit** `feat(netwatch): network change, sleep/wake and gateway MAC`.

### Task 8: Engine: health check, volume probe, events, failover

**Files:** Modify `internal/engine/{engine.go,engine_session.go,engine_state.go}`; tests.

**Interfaces:**
- Consumes: `probe.IP`, `netwatch.Event`.
- Produces: `engine.Deps.NetEvents <-chan netwatch.Event` (net/wake: bump the network generation and re-check at once; sleep: nothing, protection handles it); `engine.Deps.Volume func(ctx, dial) error` (default: GET the D6 URL through the probe inbound, read 131072 bytes within 15 s); `State.NetGen uint64`; `State.Check.IPv6Status string`; failover via `Deps.Failover func() (next profile.Profile, ok bool)` asked after 30 s in Degraded with a failed recovery.
- While Connected: a tunnel check every 60 s; a failed or unknown check (after the K18 retry) degrades as a recovery failure does today.

- [ ] **Step 1: Failing tests** (fake clock, fake checker):
  - `TestPeriodicCheck60s`: three checks in 180 fake seconds while connected, none while disconnected.
  - `TestVolumeProbeAfterConnect`: a checker that answers but a volume probe that stalls → Connect fails with the new code `tunnel_check_volume` (catalog ru/en added), proxy never applied; after recovery the same rule.
  - `TestNetEventBumpsGenAndRechecks`; `TestStaleCheckDropped` (a check started before a `net` event does not set State).
  - `TestFailoverOnlyListed`: Degraded 30 s, `Failover` returns profile B → Connect(B); `Failover` returns ok=false → stays Degraded.
- [ ] **Step 2:** Fail. **Step 3:** Implement. **Step 4:** `go test ./internal/engine/... -race`. **Step 5: Commit** `feat(engine): 60 s health check, volume probe, network events, failover`.

### Task 9: Protection manager, API and daemon wiring

**Files:** Create `internal/protect/{manager.go,schedule.go,bypass.go,bypass_windows.go,dnscfg.go}`; modify `internal/daemon/{daemon.go,backend.go}`, `internal/api/{routes.go,sse.go,codes.go}`; tests.

**Interfaces:**
- Consumes: everything from Tasks 2–8.
- Produces: `protect.New(d protect.Deps) *Manager` with `Deps{Settings func() settings.Protection; Save func(settings.Protection) error; Table ptable.Table; Freezer *freezer.Freezer; Engine EngineView; Net <-chan netwatch.Event; Clock xrayrun.Clock; Own func() match.Own; Probe ProbeSet; History *history.Log; Bypass func(pids []int) map[int]bool}`; `(*Manager) Run(ctx)`; `View() protect.View`; `Pause(d time.Duration)` (15 or 60 minutes only), `Resume()`, `CloseNow(group string)`, `Configure(p settings.Protection) error`, `Undo() error`, `StartRun(spec RunSpec) (RunHandle, error)` (Task 11).
- `protect.View{Enabled; Mode; Groups []GroupView; Checks Checks; Suggestions []rules.Suggestion; Trusted bool}`; `GroupView{ID, Name, State fsm.State, Since, CloseAt, Reason string; Apps []AppView}`; `AppView{ID, Name, Status ("running"|"not_running"|"frozen"|"closed"|"elevated"|"bypass"), Procs int}`; `Checks{Tunnel, IPv6, Route []TraceView, DNS, TimeZone}` each with status, value, `At` and `Gen`.
- Bypass (D4): `bypass_windows.go` reads `GetExtendedTcpTable(TCP_TABLE_OWNER_PID_CONNECTIONS)` for IPv4 and IPv6; a protected PID with an `ESTABLISHED` remote that is not loopback is `bypass`, only in system-proxy mode (ours, or protection-only with a loopback system proxy).
- DNS config analysis (D5, `dnscfg.go`): from the generated config, whether the protected services' domains resolve via a DNS server reached through the proxy outbound; re-run on every config change; a "no" is a freeze reason for groups with those services.
- Protection-only mode: no engine; probes use `SystemProxy()` for apps with `Proxy "system"` and, for `env` apps, `EnvProxy` from `env.HTTPS_PROXY` in `~/.claude/settings.json` (Claude Code), else `HTTPS_PROXY` from the user environment, else `Direct()` (K28). All files and the registry are only read.
- Trusted networks: when `GatewayMAC` is in `Trusted`, every group is `off` with the reason "доверенная сеть"; the View carries a warning in proxy mode.
- API (all under the existing token, Host and Origin checks): `GET /v1/protection` → View; `PUT /v1/protection` body `settings.Protection` (validated: unknown catalog id, two of `Catalog/Path/Exe/Args` set, bad CIDR or country → 422 with codes `bad_app`, `bad_rule`); `POST /v1/protection/pause {"minutes":15|60}` (other values → 400), `POST /v1/protection/{resume,undo}`; the View carries `PausedUntil`; `POST /v1/protection/close {"group"?}`; `GET /v1/apps` → catalog with `installed`, `running`; `GET /v1/networks` → `{gatewayMAC, trusted}`; SSE event `protection` (View, at most 4 per second, coalesced). New codes have ru/en texts and hints.

- [ ] **Step 1: Failing tests** (fake table, fake control, fake clock, fake engine, fake probes):
  - `TestTunnelDownFreezesWithinOneScan` and `TestNewProcessFrozenWithin250ms` (K6).
  - `TestScanCadence`: 2 s while all OK, 250 ms while any group is not OK (count `Snapshot` calls on the fake clock).
  - `TestGroupsIndependent`: the Claude group's trace fails, the Cursor group stays OK (K9).
  - `TestRestartAdoptsAndWaits`: a manager started with an adopted journal keeps both processes frozen until a probe of the new generation is ok, then resumes each exactly once (K3, K11).
  - `TestSleepFreezesWakeWaits`.
  - `TestElevatedShownNotProtected` and `TestBypassShownNotProtected` (bypass seam returns true for one PID).
  - `TestProtectionOnlyUsesClaudeSettingsProxy`: a temp home with `.claude/settings.json` `env.HTTPS_PROXY` → the env probe path is used for Claude Code; nothing is written.
  - `TestSafeModeFreezesNothing`: with the Recorder, the View shows `suspect` and the recorder log holds `proc.suspend`; no real call.
  - `TestIdleCPU` (benchmark-style, fake clock replaced by real ticks for 10 s, all OK, 50 fake processes): CPU time of the manager goroutines < 0.5 % of wall time.
  - API tests: `TestPutProtectionValidates`, `TestProtectionEventsCoalesced`, `TestUndoRestoresPrevious`.
- [ ] **Step 2:** Fail. **Step 3:** Implement and wire into `daemon.Run` (live: `freeze.Control`; safe: the Recorder; systemtests: `testguard`-checked control through the existing test hooks). **Step 4:** `go test ./... -race`. **Step 5: Commit** `feat(protect,api): protection manager, API and daemon wiring`.

### Task 10: History, statistics and quiet notifications

**Files:** Create `internal/history/{history.go,stats.go,notify.go}`; modify `internal/api/routes.go`, `internal/diag`; tests.

**Interfaces:**
- Produces: `history.Open(path string) (*Log, error)` (`history.jsonl`, rotated at 5 MiB, 3 files); `(*Log) Add(e Event)`; `Event{At; Kind ("tunnel_down"|"tunnel_up"|"frozen"|"resumed"|"closed"|"leak"|"failover"|"profile"); Group, Apps []string; Reason string; Dur time.Duration; Exit string}`; `(*Log) Since(t time.Time) []Event`; `Stats(events []Event, now time.Time) Stats{Drops, DropsPrevWeek int; AvgPause time.Duration; Closed int; ByHour [24]int}` over 7 days.
- Produces: `history.Notifier` with `Decide(e Event, now time.Time) *Notice` and `Notice{Kind ("blink"|"paused"|"closed"|"leak"|"failover"); Quiet bool; Text map[string]string (ru, en)}`: a `tunnel_down` + `tunnel_up` pair under 30 s gives one quiet `blink` ("VPN моргнул на 8 с"); `frozen` gives `paused` only for groups with running apps (K7); the same `leak` reason at most once per 24 h; `closed` names the apps.
- API: `GET /v1/history?since=RFC3339` → events; `GET /v1/stats` → Stats; SSE event `notify` (Notice).
- Diag: the bundle includes the last 200 history events with every IP masked.

- [ ] **Step 1: Failing tests:** `TestBlinkOnce`, `TestLeakOncePerDay`, `TestNoEmptyApps` (K7: "Closed: -" never appears), `TestStatsWeek` (fixture of drops across two weeks: counts, average pause, the busiest hour), `TestRotate`, `TestDiagMasksHistoryIPs`.
- [ ] **Step 2:** Fail. **Step 3:** Implement; the manager and the engine add events. **Step 4:** Pass. **Step 5: Commit** `feat(history): events, VPN health stats and quiet notifications`.

### Task 11: CLI: run, allow, check

**Files:** Modify `cmd/zatvor/{main.go,commands.go}`, `internal/protect/run.go`, `internal/api/routes.go`; tests.

**Interfaces:**
- Produces: `zatvor run [--group <name>] [--wait <seconds>] -- <command> [args…]`. The CLI asks `POST /v1/run/check {"group"}`: not allowed → exit 69 with a one-line reason; daemon not running → 69 (D8). Otherwise it starts the command with inherited stdio, then `POST /v1/run {"group","pid","created"}`; the daemon adds an ad-hoc group (`run:<id>`, the named group's rule, or "только через туннель Zatvor" when connected and no group is named) holding that process tree, and protects it like any group. When the child exits: if the daemon closed it in freeze → exit 75; else the child's exit code. Ctrl+C is passed to the child. The ad-hoc group is removed when the child exits or the CLI disappears (the daemon watches the CLI's `ProcID`).
- Produces: `zatvor allow list [--group g]`, `zatvor allow add <country|ip|cidr> [--group g]`, `zatvor allow remove <value> [--group g]` (country = two letters; IPv6 only as an explicit value); `zatvor protection status`, `zatvor protection pause 15m|1h` (asks "y/N" unless `--yes`), `zatvor protection resume`.
- `zatvor check` exit codes: 0 all groups with running apps OK and the tunnel check OK; 1 not connected, check bad, or any group's verdict not allowed; 2 unknown; 3 daemon not running.

- [ ] **Step 1: Failing tests** (fake API server for unit tests):
  - `TestRunNotAllowed69`, `TestRunNoDaemon69`, `TestRunPassesExitCode` (child exits 7 → 7), `TestRunClosedInFreeze75`, `TestRunGroupRemovedWhenCLIGone`.
  - `TestAllowRefusesAutoIPv6` (`allow add NL` adds a country only; nothing for IPv6 appears).
  - `TestCheckNotAllowedIs1`.
  - systemtest (Windows): `TestRunFreezesAndCloses75` runs `zatvor run -- <testguard child>` against an in-process daemon with the test echo services, drops the tunnel, and expects exit 75 after `CloseAfterSec` set to 3 in the test settings.
- [ ] **Step 2:** Fail. **Step 3:** Implement. **Step 4:** Pass. **Step 5: Commit** `feat(cli): zatvor run, allow and protection; check covers allowed addresses`.

### Task 12: UI: popup, paused popup, tray and notifications

**Files:** Modify `ui/src/popup/*` (new `Protection.tsx`, `Paused.tsx`), `ui/src/store.ts`, `ui/src/types.ts`, `ui/src/i18n/{ru,en}.json`, `ui/src-tauri/src/{main.rs,tray.rs,icon.rs}`, `ui/src-tauri/Cargo.toml`, `installer/zatvor.wxs`; tests.

**Interfaces:**
- Consumes: `GET /v1/protection`, SSE `protection` and `notify`, `POST /v1/protection/{pause,resume,close}`.
- Popup per `Main.dc.html`: under the hero, "Под защитой: <rule text>" and one row per app (name, "работает / работает, N процесса / не запущен / на паузе / закрыт / не защищён: запущен от администратора / не защищён: идёт мимо прокси"); the "IPv6 нет, DNS через туннель" line from Checks; footer "Пауза" (D2: a menu "На 15 минут" / "На 1 час", then the warning and confirm), "Проверить", "Панель"; while paused, a warn-coloured card "Защита на паузе до HH:MM" with "Включить защиту" replaces the app rows' states. Protection-only per `TrayLight.dc.html` (the "Только защита" card and its text).
- Paused popup per `TrayPaused.dc.html`: the countdown to `CloseAt` (seconds), "Туннель упал в HH:MM", the reconnect line, the frozen apps with process counts, "Остальные программы и браузер работают как обычно, напрямую", buttons "Переподключить сейчас", "Не закрывать" (sets `KeepFrozen` for this episode only), "Закрыть сейчас". The popup opens itself when a group freezes (the existing `show` mechanism).
- Tray: the ring is bad and the tooltip says "Программы на паузе" while any group is frozen; the country code stays (1c icon).
- Notifications: `tauri-plugin-notification`; the MSI shortcut gets `System.AppUserModel.ID` = `dev.zatvor.ui`; the portable build (build flag) shows the notice text in the popup's toast instead. Quiet notices are silent.

- [ ] **Step 1: Failing tests:** Vitest `protection.test.ts` (row texts for every `AppView.status`, plural "1 процесс / 3 процесса / 5 процессов", countdown formatting); Playwright with new fake scenarios `protected`, `paused`, `protection-only`, `elevated`, `bypass`: texts and buttons as above, "Закрыть сейчас" sends one `POST /v1/protection/close`; `pause-confirm` (no request before the confirm; one `POST pause {"minutes":15}` after); screenshots for `protected` and `paused` in both themes (baselines through `ui-baselines/stage-2`); cargo test `tray_bad_while_frozen`.
- [ ] **Step 2:** Fail. **Step 3:** Implement. **Step 4:** Pass (`npm test`, Playwright, `cargo test`, clippy). **Step 5: Commit** `feat(ui): protection in the popup, paused popup, tray state, notifications`.

### Task 13: UI: first-run step 3, Программы, Разрешённые адреса, Сети

**Files:** Modify `ui/src/firstrun/FirstRun.tsx`; create `ui/src/panel/{Apps.tsx,Allowed.tsx,Networks.tsx}`; modify `Shell.tsx`, i18n; tests.

**Interfaces:**
- Consumes: `GET /v1/apps`, `GET/PUT /v1/protection`, `POST /v1/protection/undo`, `GET /v1/networks`.
- First run step 3 per `FirstRunApps.dc.html`: the AI apps of the catalog with "запущен / запущен в терминале / установлен", preselected when running or installed; "Ещё программы, браузеры и своя программа" opens the Apps screen; the rule card "Правило: только через туннель Zatvor" with its text (B1); "Защищать N программ" saves one `PUT` with one group and `TunnelOnly true`; "Назад". Shown only in tunnel mode; in protection-only mode the step asks for a country or IP instead (B1).
- Программы: groups with their apps, add from catalog by category (ИИ, работа, фриланс, крипта, мессенджеры, браузеры) or "Своя программа" (path picker through the existing file dialog, exe name, or `args:`), move between groups, per-group rule summary, the master switch "Защита включена" with a confirmation to turn off.
- Разрешённые адреса: per group: "только через туннель Zatvor", countries (picker with names), IPs/subnets; IPv6 entries in their own list with its own confirm; every add shows the consequence ("Claude будет работать из Нидерландов, IP 185.12.40.17") before saving; suggestion cards from `View.Suggestions` (never preselected); "Отменить последнее изменение" (one `POST undo`).
- Сети: the current network (gateway MAC, shown masked in screen-share mode), the trusted list, "Доверять этой сети" with a confirmation that states protection stops there, plus the proxy-mode warning (K22). No tray action exists for it.

- [ ] **Step 1: Failing tests:** Playwright `firstrun-apps` (preselection, one PUT with the exact body), `apps-custom` (args entry validated: empty refused), `allowed-ipv6-separate` (adding NL does not add an IPv6 entry; the IPv6 add needs its own confirm), `allowed-undo`, `networks-confirm`; screenshots of the three screens in both themes.
- [ ] **Step 2:** Fail. **Step 3:** Implement. **Step 4:** Pass. **Step 5: Commit** `feat(ui): first-run app choice, programs, allowed addresses, networks`.

### Task 14: UI: Проверка, Статистика и история, overview, settings

**Files:** Create `ui/src/panel/{Checks.tsx,Stats.tsx}`; modify `Overview.tsx`, `Settings.tsx`, i18n; tests.

**Interfaces:**
- Consumes: `View.Checks`, `GET /v1/history`, `GET /v1/stats`, `PUT /v1/settings`, `PUT /v1/protection`.
- Overview per `Panel.dc.html`: the hero line "Защита включена, туннель работает …" and "Так вас видят Claude, ChatGPT и проверочные сервисы."; the "Проверки" card (route to the AI services, external IPv4 "N из N сервисов совпали", IPv6, time zone, DNS) and the "Здоровье VPN за неделю" card (drops with the previous week, average pause, times apps were closed, the 24-hour bar chart drawn with `<meter>` elements, the busiest-hours sentence, the failover offer when drops cluster).
- Проверка: each check with its last result, time and "Проверить сейчас"; unknown is grey with "не удалось проверить", never green (K13).
- Статистика и история: the event list (newest first, filters by kind), each with its time and duration; empty state text.
- Settings: protection mode (туннель Zatvor / только защита), "Закрывать программы через 60 с" / "Не закрывать программы", the failover list (D7, off by default), "Режим демонстрации экрана: прятать IP" (`ui.hideIP`: every IP and MAC in the UI shown as `•••`).

- [ ] **Step 1: Failing tests:** Vitest `stats.test.ts` (busiest-hour sentence, "падения, неделей раньше 9"); Playwright `checks-unknown-grey`, `history-empty`, `hide-ip` (no IP text anywhere in popup and panel when on), `settings-keepfrozen`; screenshots of Overview with checks, Stats, Checks in both themes.
- [ ] **Step 2:** Fail. **Step 3:** Implement. **Step 4:** Pass. **Step 5: Commit** `feat(ui): checks, statistics and history, protection settings`.

### Task 15: Windows system tests and the selftest

**Files:** Modify `.github/workflows/ci.yml`, `scripts/ci/ui-selftest.ps1`, `ui/src-tauri/src/selftest.rs`; create `internal/protect/protect_systemtest_test.go`.

**Interfaces:** CI only; no product code beyond selftest hooks.

- [ ] **Step 1:** `protect_systemtest_test.go` (tag `systemtest`, `systest.Require`): an in-process daemon (live, test echo services, `testguard`-checked control) with a group matching a `testguard` child by its exact path: tunnel down → the child and its grandchild stop within 1 s; a new child started while frozen stops within one scan; tunnel back → resumed once; tunnel down for `CloseAfterSec` 3 → both closed, journal empty; a child connecting straight to `1.1.1.1:443` is reported `bypass`.
- [ ] **Step 2:** Selftest: after connect, configure a group with `Exe "msedgewebview2.exe"` plus a copy of the `testguard` child named `msedgewebview2.exe`; disconnect; assert the copy is suspended and none of our WebView2 processes is (their thread suspend counts via the process table), and the popup still opens within the 150 ms budget (pixelwatch) (K1). If a foreign `msedgewebview2.exe` is running on the runner, the step fails with a message instead of freezing it.
- [ ] **Step 3:** Budgets: with protection on, all OK, 10 minutes idle, no UI subscribed: zatvord CPU < 0.5 % and private working set ≤ 60 MB, recorded in the job summary.
- [ ] **Step 4:** Push; CI green twice in a row on the branch (record run ids).
- [ ] **Step 5: Commit** `test(ci): protection system tests, own-WebView2 selftest, idle budgets`.

### Task 16: Docs and the acceptance checklist

**Files:** Create `docs/decisions/0015-protection-engine.md`, `docs/decisions/0016-process-identity.md`, `docs/checklists/stage-2.md` (Russian); modify `README.md`, `README.en.md`, `docs/STATUS.md`, `CHANGELOG.md`, `docs/known-pitfalls.md` (test IDs for K1–K29).

- [ ] **Step 1:** ADR 0015: automaton, cadences, close policy, D2–D8 and the leak windows (our modes: tunnel loss ≤ event latency; protection-only ≤ 5 s + probe time). ADR 0016: `ProcID`, verified handles, own-process set (D1), elevated processes, the freeze journal and adopt.
- [ ] **Step 2:** README "Что отправляет Zatvor" / "What Zatvor sends": the IPv4/IPv6 services and rates, the route trace hosts and rate, `whoami.akamai.net` (A, ≤ 10 min), the volume probe (D6). STATUS: 1c accepted 2026-12-03, stage 2 done, the liveGate release blocker still open, and not in stage 2: «Сообщить о проблеме» (later stage), TTY job control K4 (stage 4, macOS/Linux), polite close and per-app network block (stage 3). CHANGELOG stage 2.
- [ ] **Step 3:** Checklist (Russian), Artur's PC, portable safe build only: protection-only mode against his own VPN (TrayLight), first-run app choice in tunnel mode, the paused popup in safe mode (it shows "в безопасном режиме программы не замораживаются" and the recorded actions), history and stats screens. What was verified on the runners and how (run ids). Nothing freezes or closes on his PC.
- [ ] **Step 4:** `docs/known-pitfalls.md`: every K1–K29 row names its test or "stage 3/4".
- [ ] **Step 5: Commit** `docs: stage 2 ADRs, what Zatvor sends, checklist, status`.
