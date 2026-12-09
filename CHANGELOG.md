# Changelog

All notable changes to Zatvor are recorded here.

## Unreleased

### Stage 3a (helper service and per-app network blocks, Windows)

- `zatvor-helper`: a LocalSystem service (`ZatvorHelper`) with a narrow, versioned named-pipe API (hello, status, blocks.set, conns.reset, proc.suspend/resume/terminate). It serves only `zatvord.exe` from its own directory (8.3 names expanded), keeps each user's state separate (SID plus logon), and acts on processes only of the caller's own user and session.
- WFP per-app network blocks under Zatvor's own provider: non-persistent filters (they survive the helper and zatvord, not a reboot), one user condition per owner, loopback by remote address, app IDs in every path spelling (the kernel keeps the 8.3 form). Levels: `proxy-only` (loopback only) and `cut` (everything, our inbound ports too); established connections are reset on a cut.
- Settings v4 `Protection.OnProblem`: `block` (default with the service: cut, apps stay open), `block+freeze`, `freeze`. Without a working helper everything acts as `freeze`. The default waits for the owner's answer (D1).
- Polite close under a cut: `WM_CLOSE`, 30 s, never terminated after asking; «Не закрылась: ждёт ответа в окне программы». Elevated apps are frozen through the helper.
- UI: «Сеть отключена» status, «Служба Затвора» row in «Проверка», the «Когда что-то не так» setting (disabled with the reason in the portable build). The MSI installs and removes the service.
- `liveGate` fixed: the MSI build needs no `ZATVOR_ALLOW_LIVE`.
- Limits: CLI apps and UWP frames get no `WM_CLOSE`; args-only apps freeze; blocks do not survive a reboot; a quit can take up to 30 s. Record: [ADR 0017](docs/decisions/0017-helper-and-network-blocks.md), checklist: [docs/checklists/stage-3a.md](docs/checklists/stage-3a.md).

### Fixes after stage 2 acceptance

- Панели Программы, Разрешённые адреса и Сети были пустыми на свежей установке: the daemon sent empty lists of the protection settings and state as JSON `null` (Go nil slices), and the panel read them as arrays and failed to render. The daemon now always sends `[]`; the UI also turns `null` lists into arrays where the data arrives, and a section that fails to render shows an error instead of an empty pane, and no longer blanks the next section.
- «Только защита» без запущенных защищаемых программ: the popup said «Подключаюсь… / Проверяю адрес…» forever and «Проверить» was greyed out. The address is probed only for running protected apps, and the button waited for our tunnel, which this mode does not use. «Проверить» (popup, Обзор, Проверка) now checks the address once on the system path in this mode (`protect.CheckAddress`), and the popup says «Защита включена» with a hint to press it instead of an endless spinner; a check that got no answer says so.
- After «Проверить» in «Только защита» the toast said «Туннель работает: …», but the tunnel there is another client's; it now says «Адрес выхода: …».
- Claude from the Microsoft Store (`C:\Program Files\WindowsApps\Claude_…`) was not recognised as running or installed: the catalog knew only `%LOCALAPPDATA%\AnthropicClaude`. Catalog paths may now carry `*` within one path element; Claude names the Store package folder and its per-user data folder (`%LOCALAPPDATA%\Packages\Claude_*`).
- The panel opened at 1040×720 with a least size of 960×640, past the edge of a 1080p screen at 150 % scaling. It now opens sized to the screen's work area (at most 92 %), centred, and shrinks down to 720×480; below 900 px the section list is narrower, and it scrolls in a low window.
- Проверка showed only the first IP service's address («2 из 3 сервисов совпали»), while every answer counts in the verdict: apps were paused for «Адрес выхода не разрешён правилом» with every visible row green. The IPv4 check now carries each service's address and country (`answers`), the row lists them and turns into a warning naming the service that saw another country.
- «Только защита»: the DNS row said «не удалось проверить» while the popup warned «DNS-сервер находится не в стране выхода» without saying where. The row now names the Windows DNS server, its country and the exit country. The route path «system» was labelled «напрямую»; it is «через настройки прокси Windows» now, and «env» and «direct» have labels.
- «Только защита» with split routing: Happ sent `api.ipify.org` around the VPN, so one of three IP services saw the home address and Claude and ChatGPT were paused every minute, though claude.ai, api.anthropic.com and chatgpt.com all saw the Netherlands. In this mode such a split is now the warning `ip_split` when the group's own route traces are all allowed; a VPN drop (every service sees another country) and a protected service seeing the wrong address still pause at once. Apps without services of their own and our tunnel mode keep the strict rule (ADR 0015).
- The safe build wrote its pauses and closes to the history as real ones, and «Статистика и история» counted «15 раз закрывал программы» though it closed nothing. In safe mode the daemon now marks these events `safe` (`history.AppAction`), the history says «пробная сборка: только запись, ничего не сделано», and the closes counter leaves them out. Events written by earlier builds carry no mark.
- Starting `zatvor-ui.exe` again while its window was still open (after `zatvor quit`, or after the daemon was killed) only showed the panel, and the daemon stayed down until «Запустить». A second launch now also starts the daemon, as a first launch does; the start at login (`--autostart`) still only shows the panel.
- ChatGPT from the Microsoft Store (package `OpenAI.Codex_…`, `app\ChatGPT.exe`) showed as «не установлен», and the `codex.exe` it ships showed as a running terminal Codex: first run would have put it in «ИИ в терминале». The catalog names the Store package folders for ChatGPT, and a catalog app may list `notUnder` folders where its exe name does not count; Codex skips the ChatGPT package, so that copy stays in ChatGPT's tree.
- The supervisor's lines in `zatvord.log` («the daemon crashed, restart in 1s») had no date and time; they are dated like the daemon's own lines.
- Tests: Go tests that the protection settings and state carry no `null`; a Playwright test that opens every panel section against responses shaped like a fresh Go daemon; the Windows selftest now opens every panel section against the live daemon.

### Stage 2 (app protection, Windows)

- `protect`: apps the user chooses (Claude, Claude Code, Codex, Cursor, Gemini CLI, browsers, messengers, work apps, or any path, exe name or command-line fragment) are frozen, whole process tree at once, when the tunnel drops, the exit address leaves the allowed set or a protected service sees the wrong address. They resume only after a fresh positive check of the current network. Without an address back in 60 s they are closed while still frozen; "Не закрывать программы" keeps them frozen. One pure automaton per group, groups independent ([ADR 0015](docs/decisions/0015-protection-engine.md)).
- Process identity: PID plus creation time re-checked on the handle that acts; Zatvor's own processes (install directory, our WebView2 data folder) are never touched; elevated apps are shown "не защищён: запущен от администратора"; a freeze journal with adopt after a crash, give-up and uninstall settling ([ADR 0016](docs/decisions/0016-process-identity.md)).
- Modes: our tunnel, and "только защита" beside someone else's VPN (probes through the system proxy, `~/.claude/settings.json` or `HTTPS_PROXY`, whichever the app uses). Apps that ignore the proxy are shown "идёт мимо прокси".
- Checks: IPv4 and IPv6 judged separately, late answers count, one allowed country agrees, tri-state results, stale network generations dropped, route trace through `/cdn-cgi/trace` of each protected service, a DNS config analysis (freeze) and a `whoami.akamai.net` A query (warning only), time-zone check, offline retry after 2 s. Cadences: scan 250 ms or 2 s, IP check 60 s (tunnel mode) or 5 s (protection only), route check 2 min, trouble 2 s for a minute then 10 s.
- `engine`: 60 s tunnel check, 128 KiB volume probe after every connect and recovery (`tunnel_check_volume`), network and wake events, optional failover to a listed profile whose last confirmed exit country is allowed. An engine event starts a protection scan at once.
- Allow-list: never auto-filled, the home address never suggested, IPv6 confirmed separately, last change undoable; trusted networks only from the panel with a confirmation.
- Pause: protection off for 15 minutes or an hour after a warning, in memory only.
- `Protection.OnQuit` setting: what a user quit does with frozen apps: `close` (default, like a give-up), `keep` or `resume` (after a warning). Applied by `POST /v1/quit` only; a signal or service stop leaves apps frozen like `keep`.
- `history`: events, weekly VPN health, quiet notifications ("VPN моргнул на N с", the same leak at most once per 24 h).
- CLI: `zatvor run [--group] [--wait] -- <command>` (exit 69 not allowed or no daemon, 75 closed in freeze), `zatvor allow`, `zatvor protection`, and `zatvor check` that covers allowed addresses.
- UI: the paused popup with countdown and three choices, tray and notifications, first-run step "Что защищать", panels Программы, Разрешённые адреса, Сети, Проверка, Статистика и история, protection and `OnQuit` settings, screen-share mode that hides addresses.
- Safe mode freezes nothing: the recorder writes `proc.suspend`, `proc.resume` and `proc.terminate` records, separate freeze journals per mode.
- Windows runner tests with real processes the test spawned, idle budget checks (0.326 % CPU, 39.4 MB private working set) and the K1 selftest; two green runs, 47664437339 and 47666747956.
- Final review fixes: evidence (probe paths, route traces) only from the apps of a group that run, and an env app without its own proxy is probed through the dev-tools inbound only in our tunnel mode with dev-tools routing on, otherwise directly (its real path; turning dev-tools routing on or off probes again at once); first run puts the selected terminal tools in a group of their own, "ИИ в терминале"; a bad verdict while our tunnel is down says `tunnel_down`; no probes at all while our tunnel is down, none for a closed group with nothing running; a frozen child whose root was ended stays frozen until an ok verdict or the close; a child created in its parent's clock tick is in the tree; LAN and link-local connections are not a bypass, no bypass check while paused, the flag is per process; turning protection off ends a pause; the paused notice says why; the freeze journal is written per process just before its suspend; a failed image or command-line read is not cached; a netwatch start that does not return is logged and shown (`netwatch_unavailable`, diag); safe-mode line in the paused and protected popups; switching to "Только защита" with tunnel-only groups and deleting a group ask first.
- `docs`: ADRs 0015 and 0016; README "Что отправляет Zatvor" and "What Zatvor sends" gain the periodic tunnel check, the volume probe and the protection probes; stage 2 acceptance checklist (Russian); known pitfalls K1 to K29 name their tests.
- Open: the `liveGate` fix (live MSI build needs no `ZATVOR_ALLOW_LIVE`) before the first public release; not in stage 2: "Сообщить о проблеме", TTY job control (stage 4), polite close and a per-app network block (stage 3).

### Stage 1c (UI and delivery)

- `ui`: Tauri 2 tray popup and panel (overview, profiles and subscriptions, routing, settings, about), first run with the device warning, ru/en and dark/light. The Rust core is the only API client; the page never sees the token ([ADR 0014](docs/decisions/0014-ui-process-model.md)). Autostart is one HKLM `Run` value plus the `startAtLogin` setting.
- `docs`: ADR 0014 (UI process model); ADR 0005 settled (Mac check done 2026-11-22); ADR 0009 transport settled (HTTP only); README install and first run; stage 1c acceptance checklist (Russian).
- `installer`: per-machine MSI (WiX 5.0.2, live build), portable safe-only zip and macOS CLI tarball (universal `zatvord`, `zatvor`, Xray). The uninstaller runs `zatvor uninstall-cleanup` (quit the daemon, or `zatvord --revert-only --safe`) before removing files. Inno prototype removed. `tools/testserver` (tag `systemtest`) is the CI-only local test server.

### Stage 1b (zatvord on Windows)

- `appdir`, `settings`: per-user data, run, log and journal directories with a single full-control ACE on Windows; versioned settings that refuse a newer file and never save an empty one; `LocalAPIPort` kept apart from the Xray ports.
- `ports`: persisted loopback ports re-validated at start; a busy or reserved port is re-picked, with a gap between ports and well-known proxy ports avoided.
- `journal`: fsynced write-ahead change journal; `RevertAll` restores a value only while it is still ours and never closes older entries behind a failed one; torn tails repaired.
- `sysproxy`: journaled Windows system proxy for the LAN and RAS connections, read back exactly (including the auto-detect flag); a foreign PAC or manual proxy is a typed conflict the user resolves.
- `store` keys: DPAPI file key (safe mode) and Credential Manager key (live mode), with the DPAPI-to-Credential-Manager migration.
- `geo/assets`, `tools/geofetch`: pinned bundled geo (git-tracked roscomvpn files, v2fly), profile geo URLs over https, merged-set cache with rollback; `geofetch` downloads and verifies the pins.
- `engine`: connect through the system proxy with the three-service tunnel check, fail policy, geo bootstrap, drift warnings and conflict resolution; superseded and cancelled connects never touch the live session.
- `xrayrun`: Windows job object kill-on-close; per-outbound latency fallback only for config failures; latency waits for our own SOCKS5 inbound.
- `subsvc`: subscription service (add, refresh, scheduled updates only through the tunnel); a changed-but-invalid profile keeps the old working copy; new subscriptions send device headers.
- `devtools`: journaled proxy routing for PowerShell, bash, Claude Code, VS Code, and Codex and Gemini wrappers with a nesting guard (ADR 0013).
- `api`, `instance`: local API v1 with token, `Host` and `Origin` checks and SSE events; single instance per user session with discovery file.
- `daemon`: `zatvord` assembled with crash recovery, per-mode stores and journals, log rotation, shutdown gate and state-file retry.
- `supervisor`: restarts a crashed daemon with backoff and reverts the journal itself when it gives up (ADR 0012).
- `cmd/zatvord`: the daemon binary; safe mode is the default, live mode needs `ZATVOR_ALLOW_LIVE=1`.
- `cmd/zatvor`: `status`, `check` (exit codes 0 ok, 1 bad or not connected, 2 unknown, 3 daemon not running) and `diag -o FILE.zip`.
- `diag`, `validate`: redacted diagnostics bundle (stored secrets, URL user info, dev-tool values and exit addresses replaced); `validate` gains secret-variant helpers for it.
- Live Windows acceptance on `windows-latest` (`systemtest`): connect, crash revert and dev tools; runs 45048050788 and 45049736536.
- ADRs 0012 and 0013; README "What Zatvor sends" updated; stage 1b checklist.
- Final fix wave: a failed start-up refresh backs off from 1 minute; protocol-aware Xray ready checks; the recovery re-check backs off up to 5 minutes; the dev tools can use the dev-tools inbound as soon as the toggle is on (the inbound is always built; the AI-domain rule for browser traffic still follows the setting and changes at the next connect); discovery files are rewritten without an API restart; the supervisor's revert empties the dev-tool state file; `safe-mode.jsonl` records writes only and rotates at 5 MiB; `shutting_down` is HTTP 503; foreign PAC URL queries masked in diagnostics; the Windows FLAGS_UI fallback narrowed to `ERROR_INVALID_PARAMETER`.

### Stage 1a (core engine)

- `ojson`: JSON objects with key order kept, used for configs and the store.
- `link`: share-link parser and exporter (vless, vmess, trojan, ss, socks, hysteria2); outbound mapping checked against Xray's builder; no `allowInsecure`, pinned certificates mapped instead.
- `subbody`, `subhdr`: tolerant subscription body decoder (base64, Clash, JSON, inline headers) and header parsing.
- `hwid`: frozen HWID with host and machine id normalisation; optional device headers.
- `happ`: Happ routing profile and FakeDNS translation.
- `subfetch`: single-flight subscription fetcher; redirect policy; HWID dropped on a host change; subscription URL never in errors.
- `profile`, `store`: update merge, diff, and encrypted store with one backup that a bad file never replaces.
- `gen`: Xray config builder with rule layers and presets; provider routing never rewritten.
- `geo/merge`: merged geo files per tag set.
- `validate`: schema check and `xray -test`; config secrets scrubbed from messages.
- `xrayrun`: supervised Xray runner with backoff and a core latency test; exact liveness on Windows.
- `e2e`: end-to-end tests over Reality+Vision, XHTTP and Hysteria2 with a real Xray.
- `secretscan`: staged scan matches the full scan; fake test UUIDs allow-listed; `scripts/dev/enable-hooks.sh`.
- ADRs 0010 and 0011; README "What Zatvor sends".
- Final review fixes: no `Referer` on subscription redirects; provider `metrics` section removed with a warning; typed errors (`link.ErrMalformed`, `store.ErrWrongKey`/`ErrCorrupt`/`ErrFormat`/`ErrVersion`/`ErrKey`, `validate.SchemaError`/`XrayTestError`/`ErrXrayNotRun`, `xrayrun.Err*`); negated geo tags (`!geoip:cn`, `geoip:!cn`) and all geo rule fields collected; TCP HTTP header refused as unsupported; one bad JSON array element skipped instead of the whole body; `xrayrun.Stop` no longer orphans a newer Start; the key file is never half-written; store document v2 keeps the provider Happ profile once; README names the latency test URL.

### Stage 0c (prototypes)

- Subscription fixtures, geo tag scanner and synthetic geo files for offline tests.
- Verified Xray v26.11.9 fetch and real-binary integration tests (Linux, Windows).
- Legacy noise migration with explicit refusals.
- Safe mode, system-change recorder and test process guard; Windows system tests on CI.
- TUN prototypes measured on Windows CI; decision: Xray `tun` inbound.
- UI prototypes (Tauri 2, Wails v3); decision: Tauri 2, macOS check pending.
- Installer prototypes (WiX, Inno) and signed install scripts; decision: WiX v5 / MSI.
- Architecture decision records 0001-0009 and the stage 0c checklist.
- Repository foundation: licence, secret scan, CI.
