# Status

Stage 3a (privileged helper service and per-app network blocks, Windows) is built on branch `claude/project-thread-57unbw` and waits for review and Artur's check. Stage 2 (app protection on Windows) was accepted.
Stage 3a plan: [docs/superpowers/plans/2026-12-08-stage-3a-helper-and-blocks.md](superpowers/plans/2026-12-08-stage-3a-helper-and-blocks.md); decision record [0017](decisions/0017-helper-and-network-blocks.md).
What to check: [docs/checklists/stage-3a.md](checklists/stage-3a.md) (Russian: the portable safe build only; the helper row shows "not installed" and the new setting is disabled; nothing is installed on his PC).

Stage 2 (app protection on Windows) was done on branch `stage-2`. Stage 1c (UI and delivery) was accepted on 2026-12-03 and is merged; stages 1b, 1a and 0c are complete.
Plan of 2: [docs/superpowers/plans/2026-12-03-stage-2-app-protection.md](superpowers/plans/2026-12-03-stage-2-app-protection.md).
Earlier check: [docs/checklists/stage-2.md](checklists/stage-2.md) (Russian: the portable safe build on his Windows PC, protection-only mode against his own VPN; nothing is frozen or closed there).
Plan of 1c: [docs/superpowers/plans/2026-12-02-stage-1c-ui-and-delivery.md](superpowers/plans/2026-12-02-stage-1c-ui-and-delivery.md).
What to check: [docs/checklists/stage-1c.md](checklists/stage-1c.md) (Russian: the portable safe build on his Windows PC, then home internet on his Mac).

Plan of 1b: [docs/superpowers/plans/2026-11-22-stage-1b-zatvord-windows.md](superpowers/plans/2026-11-22-stage-1b-zatvord-windows.md).
What to check: [docs/checklists/stage-1b.md](checklists/stage-1b.md) (nothing to run by hand).
Plan of 1a: [docs/superpowers/plans/2026-11-22-stage-1a-core-engine.md](superpowers/plans/2026-11-22-stage-1a-core-engine.md).
What to check: [docs/checklists/stage-1a.md](checklists/stage-1a.md) (nothing to run by hand).
Plan of 0c: [docs/superpowers/plans/2026-11-19-stage-0c-prototypes.md](superpowers/plans/2026-11-19-stage-0c-prototypes.md); checklist [docs/checklists/stage-0c.md](checklists/stage-0c.md).

## Done in 1a

- `ojson`: JSON with key order kept.
- `link`: share-link parser and exporter, outbound mapping checked against Xray's own builder.
- `subbody`, `subhdr`, `hwid`: tolerant subscription body decoder, header parsing, frozen HWID.
- `happ`: Happ routing profile and FakeDNS translation.
- `subfetch`: single-flight subscription fetcher with redirect policy and error scrubbing.
- `profile`, `store`: update merge and diff, encrypted store with backup.
- `gen`: config builder with rule layers and presets; provider routing kept intact.
- `geo/merge`: merged geo files per tag set.
- `validate`: schema check and `xray -test`, secrets scrubbed from messages.
- `xrayrun`: supervised Xray runner and core latency test.
- `e2e`: three real-Xray end-to-end tests plus a legacy-config test and an awkward-secret test.
- Final review fix wave (2026-11-22): no `Referer` on redirects; provider `metrics` removed; typed errors in `link`, `store`, `validate` and `xrayrun`; negated geo tags; TCP HTTP header refused; bad JSON array elements skipped; generation-checked `Stop`; complete key file on first use; store document v2 (provider Happ profile stored once). Report: `.superpowers/sdd/2026-11-22-stage-1a-core-engine/final-fix-report.md`.

CI evidence: run [45016047924](https://github.com/ArtikGenius/zatvor/actions/runs/45016047924) (commit 8d079b3, first all-green with the e2e tests) and run [45016399057](https://github.com/ArtikGenius/zatvor/actions/runs/45016399057) (commit 8528d14, latest at the time of writing).

Known CI incident: the `secrets` CI job failed from 1f7ccd3 until eec06c6. The pre-commit hook was not enabled in the working clone, so fake test UUIDs reached CI unchecked. Fixed by allow-listing the fake UUIDs and adding `scripts/dev/enable-hooks.sh`. Run it once in every new clone.

## Done in 1b

- `appdir`, `settings`: per-user data directories with one full-control ACE, versioned settings.
- `ports`: persisted loopback ports, a busy one re-picked.
- `journal`, `sysproxy`: fsynced change journal with safe revert; journaled Windows system proxy with conflict detection ([ADR 0012](decisions/0012-journal-and-revert.md)).
- `store` keys, `geo/assets`, `tools/geofetch`: DPAPI and Credential Manager key providers; pinned bundled geo and a merged-set cache.
- `engine`, `xrayrun`: connect through the system proxy with the tunnel check and fail policy; job object kill-on-close.
- `subsvc`, `devtools`: subscription service with tunnel-only scheduled updates; journaled dev-tool routing ([ADR 0013](decisions/0013-devtool-routing-targets.md)).
- `api`, `instance`, `daemon`, `supervisor`: local API v1, single instance, `zatvord`, crash supervisor.
- `cmd/zatvord`, `cmd/zatvor`, `diag`: the daemon, the CLI (`status`, `check`, `diag`) and the redacted diagnostics bundle.
- Live acceptance on `windows-latest`: [45048050788](https://github.com/ArtikGenius/zatvor/actions/runs/45048050788) (9d97c48) and [45049736536](https://github.com/ArtikGenius/zatvor/actions/runs/45049736536) (6c0c2c9), attempts 1 and 2 each, all green.
- Ledger with rulings R1-R55 and per-task reports: `.superpowers/sdd/2026-11-22-stage-1b-zatvord-windows/`.

## Known limitations in 1b

- Without autostart, a killed process tree or a power loss leaves the system proxy on a dead port until the next launch (spec §8). Revisit with autostart in 1c.
- Turning dev tools on or off while connected changes the AI-domain rule for browser traffic (spec §6.3 layer 4) only at the next connect. The dev tools themselves use the dev-tools inbound at once.
- With dev tools on and the daemon not connected, Claude Code and VS Code have no network: their JSON keys name the dev-tools port statically (fail-closed). Shells and the wrappers read the state file and go direct (fail-open). The 1c UI must show this next to the toggle ([ADR 0013](decisions/0013-devtool-routing-targets.md)).
- Xray and the bundled geo files are expected next to the executable (`XrayPath`, `BundledGeo`). This matters for the installer layout in 1c.
- Diagnostics do not redact standalone secrets shorter than 6 bytes, such as a very short Reality shortId shown alone (R52).
- The local API has no `GET /v1/settings` yet (1c).
- The `Local\` single-instance mutex is per session: RDP plus a console session can run two daemons.
- Safe and live modes keep separate stores and journals (R43, R16): switching modes shows a different, empty subscription list.

## Done in the 1b final fix wave

From the final whole-branch review (rulings R56, R56b, R57). Report: `.superpowers/sdd/2026-11-22-stage-1b-zatvord-windows/final-wave-report.md`.

- `subsvc`: a failed start-up refresh enters the 1, 2, 4, 8... minute backoff (tunnel only) instead of blocking scheduled updates for a full interval; a canceled update returns `canceled` and grows no backoff.
- `engine`, `xrayrun`: ready checks speak each inbound's protocol (`xrayrun.SOCKSReady`: no-auth SOCKS5 on the mixed inbound, password SOCKS5 with the probe credentials on the probe inbound), so a foreign listener never yields Connected. The re-check after a failed recovery backs off 10 s, 20 s, 40 s... up to 5 minutes.
- `daemon`: the dev-tools inbound and its proxy rule are always built (R56), so the dev tools can use it as soon as the toggle is on; the AI-domain rule for browser traffic still follows the setting (R56b); vanished discovery files are rewritten without restarting the API, so operations in flight survive (R57); the supervisor's revert also empties `Run/devtools.proxy`.
- `sysapi`, `rotlog`: `safe-mode.jsonl` records writes only and rotates at 5 MiB like `zatvord.log`.
- `api`: `shutting_down` is HTTP 503.
- `diag`: the query of a foreign PAC URL is masked.
- `sysproxy`: the FLAGS_UI fallback runs only on `ERROR_INVALID_PARAMETER`.

## Done in 0c

- Repository foundation: licence, secret scan, CI.
- Subscription fixtures and golden tests; geo tag scanner and synthetic geo files.
- Verified Xray fetch (`internal/xraybin`), real-binary integration tests on Linux and Windows.
- Legacy noise migration with refusals for ambiguous cases.
- Safe mode, system recorder and test process guard; freeze-safe system tests on Windows CI.
- Prototypes measured on GitHub Actions: TUN (A vs B), UI (Tauri vs Wails), installer (WiX vs Inno).

## Decisions

See [docs/decisions/README.md](decisions/README.md).

- [0001](decisions/0001-go-daemon-and-components.md) Go daemon and components
- [0002](decisions/0002-xray-separate-process.md) Xray as separate process
- [0003](decisions/0003-tun-front.md) TUN: Xray `tun` inbound
- [0004](decisions/0004-safe-mode-and-test-guard.md) Safe mode and test guard
- [0005](decisions/0005-ui-framework.md) UI: Tauri 2 (Mac check done 2026-11-22)
- [0006](decisions/0006-installer-and-install-script.md) Installer: WiX v5 / MSI
- [0007](decisions/0007-xray-pin-and-geo-merge.md) Xray pin and geo merge
- [0008](decisions/0008-hwid-algorithm.md) HWID, frozen forever
- [0009](decisions/0009-local-api.md) Local API
- [0010](decisions/0010-provider-routing-and-proxy-tag.md) Provider routing never rewritten; ProxyTag rule
- [0011](decisions/0011-store-format-and-backup.md) Encrypted store format and backup
- [0012](decisions/0012-journal-and-revert.md) Journal and revert semantics
- [0013](decisions/0013-devtool-routing-targets.md) Dev-tool routing targets
- [0014](decisions/0014-ui-process-model.md) UI process model
- [0015](decisions/0015-protection-engine.md) Protection engine: automaton, cadences, close policy, leak windows
- [0016](decisions/0016-process-identity.md) Process identity, own processes, freeze journal
- [0017](decisions/0017-helper-and-network-blocks.md) Helper service, WFP network blocks, polite close

## Open follow-ups

Platform checks (stage 1 decision: automated Windows checks run on GitHub Actions Windows runners; hands-on checks run on Artur's Windows PC through a remote session when he is available, in safe mode except for the acceptance run he approves):
- Mac tray check for the 0c prototype: done 2026-11-22 (ADR 0005).
- Windows Sandbox harness deferred (Artur cannot reboot now; CI Windows runners used instead).
- Windows-taskbar tray placement check deferred to stage 1 (no Windows device connected).
- IPv6 leak and sleep/wake for TUN moved to the stage 3 VM.

Design constraints from ADRs:
- Xray process-path rules must canonicalise path case (ADR 0003).
- Fail-closed across an Xray crash needs helper-owned persistent WFP filters (ADR 0003).
- Check the Wintun prebuilt-binary licence before the first release (ADR 0003).
- The MSI and the macOS CLI are live by default, the portable zip is safe-only (ADR 0004; "Build modes" below).

Deferred minor review findings:
- secretscan: `allow.txt` allows the whole placeholder host `panel.real-host.ru` (use example.net); `skipDirs` applies at any depth; private-key doc comment says 44 chars, regex 43+.
- geo/synth: test does not load via Xray's loader (covered by the integration test); `synth.Write` does not dedup input tags.
- xraybin: no zip-slip regression test; `MkdirAll` before validation; `LimitReader` truncates silently.
- noise migration: untagged outbound reported as an empty tag; dead int case in `encodeValue`; hex internal-whitespace comment.
- xrayint: `freeTCPPort` TOCTOU; `ds[1]` shape not compared across runs; no early-exit detection; broad "deprecated" substring.
- testguard/sysapi: registry is per process, not per test. (Check-to-action TOCTOU: resolved in Task 7, freeze acts on the handle it checked.)
- systest: cleanup `Resume` skips Check and ignores its error; gate convention not enforced for future packages (add a CI grep); invalid-pid error lacks context.
- proto/tun: NOTICE lacks transitive deps of `proto/tun/b`.
- installer scripts: `install.ps1` hash-to-run TOCTOU (hold the handle); cofactored PowerShell vs cofactorless OpenSSL verification policy note; two untested rejection branches; `install.sh` trap for INT/TERM; exit code for a missing file.

Deferred minor review findings from 1a:
- link: `security=none` to a public host builds but Xray refuses at start; legacy base64 host unwrapping is duplicated; hy2 multi-port uses the first port without a note; pin list keeps empty segments and does no hex check.
- ojson: doc comments and method order.
- subbody: Clash bodies carry junk skipped entries; `#http://x` is read as an inline header; a few cases lack tests (headers-only body, base64 inline headers).
- subhdr, hwid: fractional update interval accepted; `x-hwid-limit` merged into the limit-reached flag; missing tests for bad base64 title and over-256 cap.
- happ: FakeDNS on with no proxy sites puts a catch-all fake server first (untested); small type-switch duplication; DNS default IPs are literals.
- subfetch: no tests for a custom dialer, ignored env proxy, encrypted body or corrupt gzip; the 20 s default is not a named constant; the "failed" error drops the cause category (refused, DNS, TLS); some tests order by sleeps.
- profile, store: stray temp cleanup is unsafe across two Store instances; duplicate JSON configs collapse silently; one empty branch in Save; provider routing is returned as a shared pointer.
- gen: catch-all detection ignores `port: "0-65535"` and `network: "tcp"` forms; non-object provider routing is replaced instead of rejected; a provider inbound tagged `api`, `probe` or `devtools` matches our reserved inbound without a warning; presets emit no `dns` section (add in 1b if needed).
- geo/merge: duplicate load closures; no directory fsync after renames; only the first missing tag is reported; an `@attr`-only tag is skipped silently; no rename-failure test. The two-rename window can leave a mixed pair after a crash: 1b merges into a fresh directory and swaps it.
- validate: output buffer is unbounded before the 4 KB cap; the real `xray -test` is covered only under the `xrayint` tag (its error paths have a fake-binary unit test); protocol maps need a drift check on every Xray pin bump (add to the pin-bump checklist); scrubbing also masks non-secret routing values such as `geosite:cn`; secrets shorter than 6 characters (REALITY shortId) are not masked; a message for invalid JSON is not scrubbed.
- xrayrun: backoff steps 16 s and 30 s are unreachable; `TestBackoffWindowSlides` asserts nothing (the spawn-failure hang was fixed in 8528d14); duplicated test helpers; a Stop error is ignored in Latency; latency fails for all outbounds when one is invalid (1b falls back to one run per outbound).
- Follow-ups promised by the README: 1b creates new subscriptions with `SendDevice=true` (ADR 0008; the code zero value is false, `internal/profile/profile.go:61`); 1c added the "send device info" switch in subscription settings (done); 1b adds the connectivity check through the tunnel.
- e2e: server rules are not strictly narrow (add a trailing block-all); one assertion depends on exact spacing; the log-ready check matches any " started"; port races; the access log is proof only on Windows and macOS.
- secretscan fix: a mixed-case allow entry; `enable-hooks.sh` does not use `--local`; `TestRunStagedExitCode` does not cover the allow path.

Deferred minor review findings from 1b:
- appdir, settings: `Resolve` tightens permissions on any `--data-dir` (daemon validates it); the every-field guard skips struct subfields; a dir fsync error is ignored on Windows.
- ports: `TestExhausted` should assert calls > 0; `TestLoopbackProber` should hold a real listener (TCP-only and UDP-only cases) and not skip on error; nil `rnd` doc note.
- journal: `done()` re-reads the whole file (O(n^2)); no test for `RevertAll` when `pending()` fails; the Reverter doc should say Current must encode like Applied (literal compare with UseNumber); `pending()` skips unparsable mid-file lines silently.
- sysproxy: the named RAS connection path is never exercised on the runner; a possible auto-detect flake in the foreign-PAC systemtest; the `setConn` FLAGS retry can leave a half state on double failure.
- store keys: in-process CredMan first-write race (needs a mutex); the `CredRead` blob is not zeroed before `CredFree`; the `CredFree` result is discarded; the DACL test should assert the mask.
- geo/assets: mutex held across a download; `url+".sha256"` is wrong for URLs with query strings; `Prepare` re-hashes inputs on reuse; a cached profile file replaces the bundled roscomvpn one (a tag only in the bundle then goes missing); the `Fetch` swap loop is non-transactional across the two files (safe through `cachedPath`); no test for "already cached, `NeedsBootstrap` false".
- engine: a geo switch cannot be interrupted after the old runner stopped (latency only).
- subsvc: `Start` joining a User flight does not record the attempt; a detached flight may save during shutdown; `TestButtonNeverJoinsScheduledFlight` needs a deadline; the per-user settings snapshot of a profile could be lost by future direct store edits.
- devtools: an empty object with a comment is cosmetic; a new-file create could use a no-replace rename; the `.ps1` wrapper does not run under a Restricted policy (UI note in 1c).
- api: test globals are restored before `srv.Stop` (narrow race window); the local API has no `GET /v1/settings` (1c); the `Local\` mutex is per session.
- xrayrun: the `TestSocksReady` late-listener subtest rebinds a freed port.
- daemon, e2e: `saveRunner` and the gate are duplicated across the live-test packages.
- Refactor planned for 1c: the atomic temp-file, fsync and rename write is copied in `daemon`, `api`, `settings`, `store` and `devtools` (and similar code lives in `journal` and `geo/assets`); move it to one shared helper.

Deferred minor review findings from 1c (final review triage, can wait):
- subscriptions: a routing edit during an in-flight fetch is written back from the pre-fetch snapshot (add a test in stage 2); provider/happ routing on JSON-config profiles is applied by Edit and ignored by gen; no test for a vanished provider header; unparsable lines in a mixed paste are dropped silently.
- engine/xraystats: `grpc.NewClient` without `WithNoProxy` (loopback is never proxied); the sampler reads state and tags separately and a balancer that matches nothing gives speed 0 (one bad sample); no quit or cancel test during a blocked latency run; dev-tools revert not pinned in `TestQuitRevertsAndExits`; a chunked empty body to `/v1/latency` gives `bad_request`; CLI `quit` returns before the revert ends.
- api/catalog: some catalog wording ("в Windows", "диспетчер задач") and weak hints; the `TestCodesComplete` regex.
- safemode: missing mode-matrix and exit-2 tests.
- UI core: an empty fallback base reads `./run` (should fail closed); `verify` has no lock and a probe timeout blacklists a slow daemon for life; macOS pre-warm race, env mutation in `client_no_proxy`, `mem::forget`, a missing Authorization assertion, duplicated placement code, a displaced doc comment (`daemon.rs`); the fake bridge ships in the production bundle (unreachable without `?fake=` on the tauri origin); `readXrayVersion` untested.
- installer: the proxy snapshot without `DefaultConnectionSettings`; dev tools not exercised at uninstall; `HKLM\Software\Zatvor` and `.lnk` assertions; a thin portable check; `install.ps1` default name and exit code; only zatvord is versioned; the `Impersonate` comment; no log upload; a later dev build is refused as a downgrade; a flat 12 s UI wait.

## Done in 1c

- `ui`: Tauri 2 popup, panel and first run; ru/en, dark/light; Rust core as the only API client ([0014](decisions/0014-ui-process-model.md)).
- `installer`: per-machine MSI (WiX 5.0.2, live build, `UpgradeCode` `F1EE344A-8F54-414D-96AD-5D33B283DC37`), portable safe-only zip, macOS CLI tarball. The uninstall action `zatvor uninstall-cleanup` is `Return="check"`; recovery is `zatvord --revert-only --safe` ([0006](decisions/0006-installer-and-install-script.md)).
- CLI: `profiles`, `add` (reads stdin), `connect`, `disconnect`, `quit`, `uninstall-cleanup`.
- CI: `package-windows` (artifact `zatvor-windows`), `build-macos-cli` (artifact `zatvor-macos-cli`), the `ui` job (Rust tests, clippy, CSP greps, typecheck, vitest, Playwright), and the `ui-baselines` workflow. The CI-only job `ui-selftest-windows` (`scripts/ci/ui-selftest.ps1`, MSI built with the cargo feature `selftest`, never in a release) drives the real UI on windows-latest: the daemon comes up through the UI; hidden UI tree private working set 30.5-30.7 MB (budget 120); 20 popup opens measured from outside by `proto/ui/pixelwatch`, median 39.8-43.5 ms (budget 150); both pages `styles=ok`, no network request, no CSP violation; connect to the test server reaches Connected with the tray Connected and traffic through the proxy; a second `zatvor-ui` start and the tray Open panel path open the panel; quit restores the proxy and leaves no process of the UI tree; no visible console window (the daemon's windowless CREATE_NO_WINDOW console host is the one conhost, allowed). Green twice: run 47096872536, attempts 1 and 2. `ZATVOR_ALLOW_LIVE` is set machine-level on the runner only.
- Screenshot baselines: push the branch as `ui-baselines/<name>`; the workflow commits regenerated images to it; look at them, bring the commit into the working branch, delete `ui-baselines/<name>`.

## Rulings in 1c

- Not in 1c, by stage. Stage 2: protection UI (apps, pause, allow-list, the "VPN down, apps paused" popup), notifications, statistics and history, the extra checks (IPv6, DNS, time zone), auto-select and failover (R3.7 needs the protection rules). Stage 3: QR from screen, the `zatvor://` deep link, the local-port-only and TUN modes, the updater, the full multi-user uninstall cleanup (B8 Active Setup), the signed release with Artur's Ed25519 key.
- City is not shown: the country comes from the bundled `geoip.dat`, offline.
- The token never reaches the page; HTTP stays the only transport (ADR 0009, 0014).
- Autostart: one HKLM `Run` value written by the MSI and removed by its uninstall, plus the per-user `startAtLogin` setting. No per-user registry writes.
- Routing changes apply at the next connect; the UI offers "Переподключить".
- Speed and traffic are in 1c, sampled only while a UI is subscribed.

## Done in stage 2

Windows app protection, in the order of the plan (Tasks 1 to 16):

- `atomicfile`: one atomic temp-file, fsync and rename writer, now used by `daemon`, `api`, `settings`, `store`, `devtools`, `journal`, `geo/assets` and the new stores.
- `settings` v3: `Protection` (mode, groups, rules, trusted networks, failover, `CloseAfterSec`, `KeepFrozen`, `OnQuit`) and `UIPrefs.HideIP`; `protect/rules` (country, CIDR and tunnel-only rules, tri-state verdicts, suggestions that never include the home address).
- `protect/fsm`: the pure per-group automaton (idle, checking, ok, suspect, paused, closed, off) with a property test that every state has an exit ([0015](decisions/0015-protection-engine.md)).
- `proc/ptable`, `protect/catalog`, `protect/match`: process table, the app catalog (Claude, Claude Code, Codex, Cursor, Gemini CLI, browsers, messengers, work apps), matching with the own-process exclusion ([0016](decisions/0016-process-identity.md)).
- `protect/freezer`, `proc/freeze`: tree freeze, resume and close on verified handles through `sysapi.ProcessControl`, the freeze journal per mode, adopt, give-up and uninstall settling.
- `probe`: IP per family (late answers count), route trace, `whoami.akamai.net` A query, time zone from CLDR `windowsZones`, probe paths (WinHTTP system proxy, environment proxy, via, direct).
- `netwatch`: network change, sleep and wake events, the gateway MAC.
- `engine`: 60 s health check, 128 KiB volume probe, network events and the failover hook.
- `protect.Manager` and the API: cadences, bypass detection from the TCP table, DNS config analysis, pause, keep, close now, undo, trusted networks, `exits.json`, `zatvor run` groups; SSE `protection` and `notify`.
- `history`: `history.jsonl` events, weekly statistics and quiet notifications (`blink`, `paused`, `closed`, `leak`, `failover`).
- CLI: `zatvor run`, `allow`, `protection`, and `check` that covers allowed addresses.
- UI: the paused popup, tray and notifications; first-run step 3 (what to protect); panels Программы, Разрешённые адреса, Сети, Проверка, Статистика и история; the settings (mode, keep frozen, failover, `OnQuit`, screen-share mode).
- CI: protection system tests on Windows runners, the K1 selftest with our own WebView2 beside a protected copy, idle budgets. Two consecutive green runs (12 of 12 jobs): 47664437339 and 47666747956. Evidence: [docs/checklists/stage-2.md](checklists/stage-2.md).
- Pitfalls K1 to K29 each name their test or the stage that owns them ([known-pitfalls](known-pitfalls.md)).

## Rulings in stage 2

- Pause (D2): protection off for 15 or 60 minutes after a warning and a confirmation; in memory only, a daemon restart ends it (P5).
- Uninstall closes verified frozen apps regardless of `KeepFrozen` (T5-2): resuming would release protected apps without the tunnel.
- `Protection.OnQuit` (owner, 2026-12-06): `close` (default), `keep` or `resume` for a user quit with frozen apps. Only `POST /v1/quit` applies it; a signal or service stop leaves apps frozen and journaled, which behaves like `keep`.
- `probe.Result.Status` is reachability only; allow decisions are in `rules.Evaluate` (T6-1). Every rule kind needs two agreeing allowed answers; a single-source route trace decides alone (T2-1).
- IPv6: "none" is ignored; on a proxied path no IPv6 answers while IPv4 is ok counts as "none"; IPv6 "unknown" counts for the verdict on a Direct path or when IPv4 is not ok (T9-2, T9-5). A network with broken native IPv6 can therefore freeze directly checked apps.
- Trouble cadence 2 s for the first minute, then 10 s; unknown or failed probes repeat on it, never back to back (T9-3). Failed freezes retry with backoff (the next scan, then 1 s, 2 s, capped at 5 s) (T9-7).
- `zatvor run` and `check` (T11-2 to T11-12): a current ok verdict is needed, `--wait` polls for it, exit 69 otherwise; the run group follows the whole process tree and lives until no tracked process is left; exit 75 when the daemon closed any of it in freeze; `check` with protection paused or off exits 2.
- Journals are separate per mode: `freezes.json` (live) and `safe-freezes.json` (safe) (T5-1). The last confirmed exit country per profile is in `exits.json` (P3). Run groups are in `runs.json` (T11-3).
- An engine event triggers an immediate protection scan (spec §7: tunnel loss needs no polling).
- Budgets met on the runner: idle CPU 0.326 % and 0.328 % (below 0.5 %), peak private working set 39.4 and 39.2 MB (60 MB).

## Done in stage 3a

Privileged helper and per-app network blocks, in the order of the plan (Tasks 1 to 11). Decision record: [0017](decisions/0017-helper-and-network-blocks.md).

- `liveGate` fix (D8): `safemode.LiveBuild()` replaces `ZATVOR_ALLOW_LIVE` on Windows.
- `zatvor-helper`: LocalSystem service `ZatvorHelper` ("Zatvor Helper"), pipe `\\.\pipe\zatvor-helper`, versioned protocol (`proto: 1`), seven ops (`hello`, `status`, `blocks.set`, `conns.reset`, `proc.suspend`, `proc.resume`, `proc.terminate`), caller check by image path in its own directory (8.3 names expanded), owner = SID plus logon LUID, state in `%ProgramData%\Zatvor\helper\state.json`, boot identity in a volatile HKLM key, connection caps and a first-frame deadline, process ops limited to the caller's own user and session and integrity up to High. `zatvor-helper --cleanup` removes filters, state and the boot key.
- `helper/wfp`, `helper/rules`, `helper/connreset`: own provider and sublayer, non-persistent filters in a non-dynamic session (survive the helper and zatvord, not a reboot), `ALE_USER_ID` condition per owner SID, loopback by remote address, app IDs in every spelling (the kernel keeps the as-launched 8.3 path; found on the CI runner), established connections reset on a cut.
- `helper/client`, `sysapi.NetBlocker`: the zatvord client with reconnect and replay, a LocalSystem check on the server, `GET /v1/helper` and the `helper` event, `zatvor status` helper line.
- Settings v4: `Protection.OnProblem` (`block` default, `block+freeze`, `freeze`).
- `protect`: block levels `none`, `proxy-only`, `cut`; per-process coverage by the confirmed set; R6-1 children only inside the root app's install directory; R6-4 broad directories admit only the root exe; block mode resumes covered processes without a fresh ok (R6-5, K11 meaning); args-only processes freeze; adopt reads the helper's held blocks first.
- Polite close (`proc/politeclose`): `WM_CLOSE` to visible top-level windows, 30 s, never terminate after asking, `close_pending` status; elevated processes frozen through the helper (`via: helper` in the journal).
- UI: network cut status, helper row in «Проверка», the «Когда что-то не так» setting (disabled with the reason when there is no service).
- MSI installs and removes the service; the portable zip has none.
- CI: helper, WFP and polite-close system tests on Windows runners. Evidence: run 48213720768 (WFP blocks), 48225206691 (polite close, elevated), `<MSI run id>` (latest MSI run). Checklist: [docs/checklists/stage-3a.md](checklists/stage-3a.md).

## Rulings in stage 3a

- D1 (open): what happens on a problem with the service installed. Artur has not answered the decision card; the default `block` is implemented (cut, apps stay open, no freeze, no automatic close). Without a working helper every value acts as `freeze`.
- R3-1 every filter carries the owner's SID; R3-2 the client checks that the pipe server is LocalSystem; R3-3 `--cleanup` is real; R3-4 boot identity in a volatile HKLM key; R3-5 integrity check on process targets.
- R4-1 app IDs in both the long and the short path form.
- R6-1 to R6-5: see [0017](decisions/0017-helper-and-network-blocks.md); R6-2 args-only processes may stay frozen in block mode; R6-3 `zatvor run` groups stay freeze-only.
- R9-1 service name and description in ASCII (MSI code page 1252).

## Known limitations in 3a

- Command-line apps and UWP frames get no `WM_CLOSE`: they show `close_pending`.
- Apps matched only by arguments (and children outside their root's install directory) cannot be path-blocked; they freeze, and may stay frozen during a long outage.
- Blocks do not survive a reboot or logoff.
- A quit with `OnQuit` = `close` can take up to 30 s with a polite close.
- Real blocking was verified only on GitHub Windows runners; nothing of 3a is installed on Artur's PC.
- Deferred minor findings: see "Consequences" in [0017](decisions/0017-helper-and-network-blocks.md).

## What is next

- **3b:** TUN mode (Xray `tun` inbound started by the helper), per-app routing rules in TUN, per-app TUN-only blocks so protected apps stay fail-closed across an Xray crash (ADR 0003), the opt-in system-wide kill switch (R3.11), other-VPN and TUN detection with a warning, DNS cache flush, local-port-only mode, Wintun licence check, TUN checks in Windows Sandbox.
- **3c:** updater (signed `SHA256SUMS`, Ed25519, helper verifies and installs), release workflow, full uninstaller (Active Setup per-user cleanup, B8), `zatvor://` deep link, QR from screen, signed release.

## Not in stage 2

- «Сообщить о проблеме» (report a problem from the window): a later stage.
- TTY job control after resume (K4): stage 4, macOS and Linux (no terminal job control on Windows).
- Polite close and a per-app network block: stage 3a (below).
- A real live check of the MSI build and of freezing on a real system with a real tunnel: blocked by the `liveGate` below; stage 2 freezing was verified on the CI runners only, on processes the tests spawned.

## Build modes and what is verified

- MSI and macOS CLI: `live` builds; the portable zip: `safe-only` ([0004](decisions/0004-safe-mode-and-test-guard.md)). Off Windows `live` resolves to safe, so the Mac check changes nothing system-wide.
- `liveGate` is fixed (stage 3a, D8, approved 2026-12-03): the MSI build sets `safemode.LiveBuild()` at link time and needs no `ZATVOR_ALLOW_LIVE`; the variable still works for CI and dev builds. It is no longer a release blocker. The live MSI is still not checked by hand on a real system.
- Data: `%LOCALAPPDATA%\Zatvor` is kept on uninstall; the web view's data is in `%LOCALAPPDATA%\dev.zatvor.ui`.
- Artur's main PC runs only the portable safe build; nothing of this stage is installed there. In stage 2 the safe build freezes and closes nothing: the recorder logs what it would have done, and his other VPN, system proxy, routes, DNS and adapters are not touched.

## Deferred from 1c

- Everything listed under "Rulings in 1c" as stage 2 or stage 3.
- The atomic-file refactor (the temp-file, fsync and rename write copied in `daemon`, `api`, `settings`, `store`, `devtools`, `journal`, `geo/assets`): after stage 1 acceptance. It touches the store, settings and dev-tool writers and buys nothing for the UI.
- Housekeeping: a temporary branch `ui-baselines/stage-1c` exists on GitHub and can be deleted (the agent's network cannot delete branches).

Stage 1 overall:

Windows VPN client: import all formats, geo, system proxy, routing, basic tray and panel, subscription
updates, crash recovery and rollback, diagnostics, CLI `status` and `check`.
Acceptance: Artur's test subscription imports; Hysteria2-DNS, XHTTP and Vision connect; Artur's
home-internet check.
Open for planning: Artur has no interactive Windows device, so stage 1 must say where Windows checks run
(CI runner, cloud Windows VM, or moved to the Mac). This affects the acceptance above, the tray placement
check (ADR 0005) and the Hyper-V check (ADR 0003).
