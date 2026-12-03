# Stage 1c: UI and delivery Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A person installs one MSI, pastes a subscription link, presses one button and is connected; a tray popup and a basic panel (ru/en, light/dark) show and control everything 1b built. Stage 1 then closes with Artur's acceptance from home internet.

**Architecture:** `zatvor-ui` is a Tauri 2 app in `ui/`. Its Rust core is the only UI code that talks to zatvord: it reads the discovery file and token, calls the local API over HTTP and forwards SSE events to the page. The page (Vite + TypeScript + Preact) never sees the token and calls Rust commands only, so the API needs no browser origin and HTTP stays the only transport (ADR 0009 settled). The daemon gains the few routes the screens need. The MSI (WiX 5) installs everything machine-wide; autostart is one HKLM `Run` value plus a per-user setting.

**Tech Stack:** Go 1.27.4; Rust 1.97.0 with tauri 2.12.7, tauri-build 2.7.6, `tauri-plugin-single-instance` (2.x matching tauri), `ureq` 3.x (blocking HTTP, no proxy); Node 22, Vite, TypeScript, Preact, Vitest, Playwright (already on the runners); WiX Toolset 5.0.2; Onest (OFL) from `proto/ui/shared/fonts`.

**Spec:** `docs/superpowers/specs/2026-11-19-zatvor-design.md` (§4.1, §4.4–4.6, §5.1, §5.3–5.5, §8, §9, §10, §12, §16 Q2.9, B8). Brief `brief/BRIEF.md` §5.1, §5.5, §6 (Windows, Errors), §7, §8. ADRs 0004, 0005, 0006, 0009, 0013. Approved mockups: `ui/design/*.dc.html` (copied in Task 7). Working mode: `/mnt/project-files/zatvor/notes/working-mode.md`.

## Global Constraints

- Everything from the 1b plan's Global Constraints still holds (safe mode default, journal before change, no silent foreign-proxy overwrite, loopback only, no secrets in logs/errors/API bodies/diag, one action = one request, no telemetry, nothing selected by name).
- Toolchains pinned: `GOTOOLCHAIN=go1.27.4`; Rust `1.97.0` (`RUST_TOOLCHAIN` in CI); Node `22`; WiX `5.0.2`; tauri `2.12.7`, tauri-build `2.7.6`, `@tauri-apps/cli` `2.12.6`. `Cargo.lock` and `package-lock.json` are committed. New Rust and npm licences go into `NOTICE`.
- The page never holds the API token, the subscription URL after it was submitted, or any profile secret. The Rust core strips nothing itself: it forwards API bodies, which already carry no secrets (ADR 0009 "Listings carry no secrets").
- The Rust HTTP client never uses a proxy (no env, no system proxy) and talks only to `127.0.0.1:<port from api.json>` with `Host: 127.0.0.1:<port>`.
- CSP: `default-src 'self'`; no inline `style="..."` attributes and no `element.style` writes anywhere in the page (a CI check greps `style=` and `.style.` in `ui/src`); dynamic widths use `<progress>`/`<meter>`. `dangerousDisableAssetCspModification` is not set. The page makes no network request (CI checks, as in `proto/ui`).
- Colours (tokens, dark / light), from the approved mockups: background `#121B28` / `#F4F6FA`; surface `#182434` / `#FFFFFF`; text `#E7EEF7` / `#111A27`; muted `#95A5BB` / `#536176`; border `#263449` / `#E2E7EE`; accent `#9DB4FF` / `#3D5BD9`; ok `#5EDC9F` / `#1F8A5B`; warn `#F4B740` / `#9A5A00`; bad `#FF8A7A` / `#B3261E`. Font Onest, 13 px popup / 14 px panel. Popup 360×560, panel min 960×640.
- Every API error code has a ru and an en text with a hint "what to do" (brief §6 Errors). The texts live in `ui/src/i18n/{ru,en}.json`, keyed `error.<code>`.
- UI language: system language if it is Russian, else English, unless the user picked one. Theme follows the system unless the user picked one.
- Budgets (spec §12): popup open from hidden ≤ 150 ms; hidden UI ≤ 120 MB private working set; zatvord idle CPU < 0.5 % with no UI subscriber.
- Builds: the MSI and the macOS CLI build are **live by default** (release builds); the portable zip is the **safe-only** build that refuses live mode entirely. Nothing of this stage installs on Artur's main PC; there he runs only the portable safe build (brief §11).
- MSI: per-machine, `UpgradeCode` `F1EE344A-8F54-414D-96AD-5D33B283DC37` forever; install dir `[ProgramFiles64Folder]Zatvor`; Xray and geo files next to `zatvord.exe` (STATUS "Xray and the bundled geo files are expected next to the executable").
- Working mode: per-task review only for Tasks 1–6 and 10 (API, secrets, sysproxy/revert, build mode, token handling, uninstall revert). Tasks 7–9 and 11–12 get no separate review; the final whole-branch review covers everything.

## Review Focus

1. The UI starts while zatvord is not running, is half-started, or left a stale `api.json` from a killed process (pid gone, port reused by another app). The UI starts the supervisor once, waits for a fresh discovery file whose pid is alive, and never sends the token to a port it did not verify by a successful authenticated `GET /v1/status`. Owner: Task 6.
2. The user quits from the tray while connected, or uninstalls while connected. The system proxy is reverted exactly (journal), the supervisor does not restart the daemon, and the next start does not show a stale "connected". Owners: Tasks 4, 10.
3. A foreign PAC or proxy is set when the user presses Connect. The UI shows the conflict card with both choices; nothing is overwritten until the user picks "use Zatvor". Owners: Tasks 7, 8.
4. A pasted text holds a subscription URL, a single `vless://` link with secrets, a Happ routing link, or garbage. Each goes to the right place, the error text is human, and the secret never appears in a log, an error body, an event or the page after submit. Owners: Tasks 2, 9.
5. The ru/en catalog lacks a text for a new error code. A Go test fails, so the user never sees a raw `code` string. Owner: Task 4.

Each line has its test in the owning task.

---

## File Structure

- `internal/settings` (v2: `startAtLogin`, `ui`), `internal/subsvc` (PATCH fields, routing choice, imports, Happ hint), `internal/profile` (sub-level routing choice, manual group).
- `internal/geo/ipcountry` (new): IPv4/IPv6 → country code from the bundled `geoip.dat`.
- `internal/xraystats` (new): Xray StatsService client over the existing api inbound.
- `internal/api`, `internal/daemon`: new routes, status fields, SSE `show` and `traffic`.
- `internal/safemode`: build default (`live` for release builds, `safe-only` for the portable build).
- `cmd/zatvor`: `profiles`, `add`, `connect`, `disconnect`, `quit`.
- `ui/` (new): `src-tauri/` (Rust core), `src/` (page), `design/` (approved mockups), `tests/` (Playwright), `package.json`, `vite.config.ts`.
- `installer/` (new): `zatvor.wxs`, `build.ps1`, `test-msi.ps1`.
- `.github/workflows/ci.yml`: `ui` job (Rust tests, Vitest, Playwright, CSP/no-network checks) and `package-windows` job (MSI, portable zip, MSI lifecycle test); `build-macos-cli` artifact.
- Docs: ADR 0005 (settled after the Mac check), 0009 (transport settled), new ADR 0014 (UI process model and autostart); README/README.en "Установка"/"Install"; `docs/checklists/stage-1c.md`; STATUS, CHANGELOG.

---

### Task 1: Settings v2, subscription edits and the Happ hint

**Files:** Modify `internal/settings/settings.go`, `internal/profile/{profile,merge}.go`, `internal/subsvc/subsvc.go`, `internal/api/{routes,server}.go`, `internal/daemon/backend.go`; tests next to each.

**Interfaces:**
- Produces: `settings.Settings` v2 fields `StartAtLogin bool \`json:"startAtLogin"\``, `UI UIPrefs \`json:"ui"\`` with `UIPrefs{Lang string \`json:"lang"\` ("" | "ru" | "en"); Theme string \`json:"theme"\` ("system" | "light" | "dark")}`; `settings.CurrentVersion = 2`.
- Produces: `profile.Subscription.Routing *profile.Source` (the user's choice for the whole subscription; nil = 1a defaults) and `profile.Subscription.HappHint bool`.
- Produces: `subsvc.(*Service).Edit(id string, e subsvc.EditRequest) (profile.Subscription, error)` with `EditRequest{UA *string; SendDevice *bool; Routing *profile.Source}`.
- Produces routes: `GET /v1/settings` → `Settings` JSON; `PATCH /v1/subscriptions/{id}` body `{"ua"?, "sendDevice"?, "routing"?: {"kind":"provider"|"preset"|"happ", "preset"?: "all-proxy"|"all-except-ru"|"selected-only"}}` → `{"subscription": SubscriptionInfo}`. Kind `happ` selects the Happ routing profile already imported for this subscription (Task 2); without one → 422 `no_happ_routing`. `SubscriptionInfo` gains `"happHint": bool` and `"routing": {"kind","preset"}`.

- [ ] **Step 1: Failing tests.**
  - `TestLoadV1Migrates`: a v1 file loads as v2 with `StartAtLogin == true`, `UI.Theme == "system"`, `UI.Lang == ""`, other fields unchanged; `Defaults()` has the same three values.
  - `TestEditRoutingAppliesToAllProfiles`: after `Edit(id, Routing: preset all-except-ru)` every profile of that subscription has that source, and a profile added by the next update gets it too (merge uses `sub.Routing` before `defaultSource`).
  - `TestEditProviderNeedsHeader`: `Routing{Kind: provider}` on a subscription without `ProviderRouting` → `*subsvc.Error` code `no_provider_routing` (422).
  - `TestEditUnknownField`: `PATCH` with `{"url":"…"}` → 400 `bad_request` (unknown fields refused; the URL is never editable).
  - `TestHappHint`: links body + `subhdr.Info.HappLike` → `HappHint true`; JSON body, or UA already `HappCompatibleUA`/`HappUA` → false. Editing UA clears it until the next fetch.
  - `TestGetSettingsNoSecrets`: `GET /v1/settings` body equals the saved settings and contains no token.
- [ ] **Step 2:** Run `go test ./internal/settings/... ./internal/profile/... ./internal/subsvc/... ./internal/api/...`; the new tests fail.
- [ ] **Step 3:** Implement. `Edit` saves through the store once, emits a `subscription` SSE event with `result:"edited"`, and does not fetch. A routing change applies at the next connect; the API response does not reconnect.
- [ ] **Step 4:** Same command passes; `go vet ./...` clean.
- [ ] **Step 5: Commit** `feat(subsvc,api): settings v2, subscription edits, Happ hint`.

### Task 2: Import of single links, Xray JSON and Happ routing

**Files:** Modify `internal/subsvc/subsvc.go` (+ `import.go`), `internal/profile/profile.go`, `internal/api/routes.go`; tests.

**Interfaces:**
- Consumes: `link.Parse`, `subbody.Decode`, `happ.ParseLink` from 1a; `Edit` from Task 1.
- Produces: `subsvc.(*Service).Import(ctx, text string) (ImportResult, error)` with `ImportResult{Kind string ("subscription"|"profiles"|"happ-routing"); Subscription profile.Subscription; Diff profile.Diff}`.
- Produces route `POST /v1/import {"text": string, "ua"?: string}` → `{"kind", "subscription": SubscriptionInfo, "diff"}`. `SubscriptionInfo` gains `"manual": bool`.

- [ ] **Step 1: Failing tests** (fixtures from `testdata/`):
  - `TestImportURL`: `https://…` (trimmed, one line) → same path as `Add` (exactly one fetch, through the tunnel when connected).
  - `TestImportLinks`: one or several share links, or base64 of them, or an Xray JSON object/array → profiles in the single manual subscription (ID `manual`, title "Мои серверы"/"My servers" chosen by the UI, `Manual true`, never fetched, never scheduled). A second import adds to it; a link with the same content is not duplicated (Diff shows it unchanged).
  - `TestImportHappRouting`: `happ://routing/onadd/<b64>` or Happ routing JSON → stored as a Happ routing profile on the subscription named by the request field `subscription` (`{"text","subscription"}`); without a target → 400 `routing_needs_subscription`.
  - `TestImportRefusals`: `happ://crypt…` → `encrypted_not_supported`; Clash YAML → `clash_not_supported`; garbage → `unrecognized`; empty → `bad_request`. No error message or log line contains the input text (assert with a secret-looking input).
  - `TestImportValidates`: a JSON profile that fails `validate` (schema or `xray -test` fake) is refused as a whole with `invalid_profile`, and the manual subscription is unchanged.
  - `TestManualCannotUpdate`: `POST /v1/subscriptions/manual/update` → 409 `manual_subscription`; `DELETE` works and removes its profiles.
- [ ] **Step 2:** Run the package tests; they fail.
- [ ] **Step 3:** Implement; detection order: http(s) URL → known link schemes/base64 → JSON (Xray vs Happ routing by shape) → refusals (spec §5.1–5.2).
- [ ] **Step 4:** Tests pass; `go test -tags xrayint ./internal/e2e/...` still passes locally with `ZATVOR_XRAY`.
- [ ] **Step 5: Commit** `feat(subsvc,api): import links, Xray JSON and Happ routing`.

### Task 3: Status: country, connected time, traffic

**Files:** Create `internal/geo/ipcountry/ipcountry.go`, `internal/xraystats/xraystats.go`; modify `internal/engine/engine_state.go`, `internal/daemon/backend.go`, `internal/api/sse.go`; tests.

**Interfaces:**
- Produces: `ipcountry.Load(geoipPath string) (*DB, error)`; `(*DB).Country(ip netip.Addr) string` (ISO 3166 upper-case, "" if unknown; ignores the `private` and non-country tags). Loaded lazily once per bundled file.
- Produces: `xraystats.Client{Addr string}`; `(c Client) Traffic(ctx) (up, down int64, err error)` summing `outbound>>>proxy*>>>traffic>>>uplink|downlink` via `StatsService.QueryStats` (gRPC, the already-required `xray-core/app/stats/command`), 2 s timeout, loopback only.
- Produces: `engine.State` fields `Country string \`json:"country,omitempty"\`` (from `Check.IPv4`, else `IPv6`) and `Since *time.Time \`json:"since,omitempty"\`` (set on Connected, cleared on leaving it). SSE event `traffic` `{"up":B/s,"down":B/s,"upTotal","downTotal"}`.

- [ ] **Step 1: Failing tests.**
  - `TestCountry`: a synthetic `geoip.dat` from `geo/synth` with `NL 185.12.40.0/24`, `RU 5.8.0.0/16`, `PRIVATE 10.0.0.0/8`: 185.12.40.17 → "NL", 5.8.1.1 → "RU", 10.1.1.1 → "", 2001:db8::1 → "".
  - `TestTrafficRate`: with a fake stats server (grpc in-process, bufconn or loopback) returning totals 1000 then 4000 one second apart (fake clock), the sampler emits `down 3000`; a stats error emits nothing and logs once per minute at most.
  - `TestTrafficOnlyWithSubscriber`: no SSE subscriber → zero `QueryStats` calls over 10 fake seconds; one subscriber → one per second; stops within 1 s after it leaves (idle CPU budget).
  - `TestSinceAndCountry`: Connected with check IPv4 185.12.40.17 → `country "NL"`, `since` = fake now; Disconnected → both empty.
  - `xrayint` test `TestStatsAgainstXray` (in `internal/e2e`): after one request through the e2e tunnel, `Traffic` returns `down > 0`.
- [ ] **Step 2:** Run; fail. **Step 3:** Implement. **Step 4:** Pass (`go test ./...` and the `xrayint` e2e locally).
- [ ] **Step 5: Commit** `feat(engine,daemon): exit country, connected time and traffic`.

### Task 4: Latency, quit, show event, CLI commands, error catalog check

**Files:** Modify `internal/api/{routes,sse,server}.go`, `internal/daemon/{backend,daemon}.go`, `cmd/zatvor/main.go`; create `internal/api/codes.go`, `internal/api/codes_test.go`; tests.

**Interfaces:**
- Produces routes: `POST /v1/latency {"ids"?: [string]}` → `{"results":[{"id","ms"?,"code"?}]}` (via `xrayrun.Latency`, one run per outbound as the 1a note says, at most one flight at a time: a second call while one runs → 409 `busy`); `POST /v1/quit` → 202, then the daemon disconnects (journal revert), stops the API and exits 0 so the supervisor stops too. SSE event `show` (no data) when `/v1/show` is called.
- Produces: `api.Codes() []string` — every code any route can return (API, engine, subsvc, devtools, plus Task 1–2 codes), plus the UI-only `daemon_unreachable` and `daemon_not_running`.
- Produces CLI: `zatvor profiles` (table: id, name, protocol, subscription), `zatvor add` (reads the link from stdin, never from argv, so it stays out of shell history), `zatvor connect <id>`, `zatvor disconnect`, `zatvor quit`. Exit codes as `status`: 3 daemon not running; 1 an API error (message printed from the code).

- [ ] **Step 1: Failing tests.**
  - `TestQuitRevertsAndExits` (daemon, fake sysapi): connected → `POST /v1/quit` → the recorder shows the proxy restored, `Run/api.json` removed, `Run()` returns nil (exit 0).
  - `TestSupervisorStopsOnQuit`: a helper child exiting 0 after quit is not restarted (existing supervisor rule; assert once more through the daemon path).
  - `TestShowEvent`: `POST /v1/show` → SSE subscriber receives `event: show`.
  - `TestLatencyBusy`, `TestLatencyUnknownID` (404).
  - `TestCodesComplete`: walks `internal/**/*.go` (non-test) for `Code[A-Za-z]* *= *"…"` constants of the error packages and asserts each is in `api.Codes()`.
  - `TestUICatalogHasEveryCode`: reads `ui/src/i18n/ru.json` and `en.json` (created empty-but-valid in this task with every key) and asserts `error.<code>` and `error.<code>.hint` exist and are non-empty for every `api.Codes()` entry. Texts are written now, in plain language (brief §6, examples: `proxy_conflict` → "Системный прокси уже настроен другой программой" / hint "Выберите, оставить его или включить Zatvor").
  - `TestAddReadsStdin`: `zatvor add` with argv holding a URL → usage error; with stdin → one `POST /v1/import`.
- [ ] **Step 2:** Run; fail. **Step 3:** Implement. **Step 4:** Pass.
- [ ] **Step 5: Commit** `feat(api,cli): latency, quit, show event, CLI commands, error catalog`.

### Task 5: Build default mode

**Files:** Modify `internal/safemode/safemode.go` (+ test), `cmd/zatvord/main.go`, `docs/decisions/0004-safe-mode-and-test-guard.md`.

**Interfaces:**
- Produces: `var buildDefault = "safe"` set by `-ldflags "-X github.com/ArtikGenius/zatvor/internal/safemode.buildDefault=<v>"` with `v ∈ {"safe", "live", "safe-only"}`. `Resolve(args, env)`:
  - `safe` (dev builds, tests): today's rules unchanged (live needs `--live` and `ZATVOR_ALLOW_LIVE=1`).
  - `live` (MSI, macOS CLI): live unless `--safe` or `ZATVOR_SAFE=1`; new source `SourceBuild`. Off Windows, where live does not exist, `live` resolves to safe with `SourceBuild` and the daemon starts (the macOS acceptance build must run).
  - `safe-only` (portable zip): always safe; `--live` prints "this build is safe-only" and exits 2.
  - Any other value: refuse to start (exit 2), never live.
- [ ] **Step 1: Failing tests:** a table test over the three values × flags × env × GOOS (`windows`, `darwin`), including `--safe --live` (safe wins), unknown value, and `safe-only` with `ZATVOR_ALLOW_LIVE=1` (still safe). `go test ./...` builds keep `safe`.
- [ ] **Step 2–4:** fail, implement, pass. ADR 0004 gets "Release builds" with the three values and why the portable build exists (Artur's main PC).
- [ ] **Step 5: Commit** `feat(safemode): build default mode for release and portable builds`.

### Task 6: Tauri shell (Rust core)

**Files:** Create `ui/src-tauri/{Cargo.toml,build.rs,tauri.conf.json,src/main.rs,src/api.rs,src/daemon.rs,src/tray.rs,src/place.rs,src/icon.rs}`, `ui/package.json`, `ui/vite.config.ts`, `ui/index.html`, `ui/popup.html`, `ui/panel.html`. Move the placement code from `proto/ui/tauri/src/main.rs` (`popup_position` and its tests).

**Interfaces:**
- Produces Tauri commands (the page's whole API): `api_get(path) -> Value`, `api_send(method, path, body) -> Value` (errors as `{code,message}`; transport failure → `{code:"daemon_unreachable"}`), `open_panel()`, `hide_popup()`, `save_diag(path)` (streams `GET /v1/diag` to a file the user picked in a save dialog), `quit()` (POST quit, then exit), `pick_file() -> String` (text of a chosen file ≤ 1 MiB for import). Events to the page: `daemon:state`, `daemon:subscription`, `daemon:warning`, `daemon:traffic`, `daemon:down`, `daemon:up`.
- Daemon launch: `zatvord.exe` next to `zatvor-ui.exe`, started detached with no console (`CREATE_NO_WINDOW`), passing `--safe` when the UI got `--safe`; supervisor mode is zatvord's default. Discovery: `Run/api.json` + `Run/token` in the per-user data dir (same resolution as Go `appdir.Default`, or `--data-dir`).
- Tray icon: `icon::render(state: Phase, country: &str, scale) -> RGBA` — a ring in the state colour (ok/warn/bad/muted tokens) with up to two upper-case letters from a built-in 5×7 pixel font; tooltip `Zatvor: <state>, <country>`.

- [ ] **Step 1: Failing Rust tests (`cargo test`):**
  - `discovery_rejects_stale`: `api.json` whose pid is not alive → not used; whose port answers 403 to our token → not used, and the token is sent only in that one authenticated status request.
  - `client_no_proxy`: with `HTTPS_PROXY`/`HTTP_PROXY`/`ALL_PROXY` set to a listening fake, requests still reach the fake API and the proxy fake sees nothing.
  - `host_header_exact`: the fake API asserts `Host: 127.0.0.1:<port>` and `Authorization: Bearer <64 hex>`.
  - `start_once`: two concurrent `ensure_daemon` calls spawn one process (spawn function injected).
  - `sse_reconnects`: the fake drops the stream; the core reconnects with backoff 0.5, 1, 2 … 10 s and emits `daemon:down` then `daemon:up`.
  - `icon_render`: golden RGBA hashes for (Connected,"NL"), (Connecting,""), (Error,"RU") at scale 1 and 2.
  - placement tests moved from the prototype (Retina numbers kept).
- [ ] **Step 2:** `cargo test` fails. **Step 3:** Implement. Popup: pre-created hidden window 360×560, no decorations, skip taskbar, always on top, hides on focus loss with the 250 ms debounce from the prototype; Windows: `MemoryUsageTargetLevel` Low while hidden; macOS: show once off-screen at start (pre-warm, ADR 0005). Single instance: a second `zatvor-ui` opens the panel. `--autostart`: if `GET /v1/settings` says `startAtLogin false`, exit without starting the daemon.
- [ ] **Step 4:** `cargo test` passes; `cargo clippy -- -D warnings` clean.
- [ ] **Step 5: Commit** `feat(ui): Tauri core: API bridge, daemon launch, tray icon and popup`.

### Task 7: Page foundation and the tray popup

**Files:** Create `ui/src/{main.tsx,bridge.ts,store.ts,i18n.ts,format.ts,theme.css,tokens.css}`, `ui/src/popup/*`, `ui/src/fake/fakeBridge.ts`, `ui/tests/popup.spec.ts`, `ui/design/*.dc.html` (the six approved mockups from the scratchpad copy), `ui/src/fonts/` (Onest from `proto/ui/shared/fonts`).

**Interfaces:**
- Produces: `Bridge` interface (`get`, `send`, `on(event, cb)`, `openPanel`, `quit`, `pickFile`, `saveDiag`) with `tauriBridge` and `fakeBridge` (scripted states, used by Playwright in a plain browser via `?fake=<scenario>`).
- Produces: `store` (state, profiles, subscriptions, settings, traffic; refreshed on events, never polled faster than SSE delivers); `t(key, vars)`; `errorText(code) -> {text, hint}` falling back to `error.internal` (never a raw code).

The popup, per the Main/TrayLight mockups, but only what exists in stage 1: header (iris, "Zatvor", panel button, "…" menu: theme, language, quit); the iris with country code and the state ring; state line (Подключено / Подключаюсь… / Отключено / Ошибка + human text); exit IP and country name; the profile card (name, connected time, ↓/↑ speed, the toggle) with a profile picker; a dev-tools row (toggle, with the fail-closed note from ADR 0013 when on and disconnected); bottom buttons "Проверить" and "Панель". The conflict card (foreign PAC/proxy: "Оставить как есть" / "Включить Zatvor") and the safe-mode badge. No protection rows, no "Пауза" (stage 2).

- [ ] **Step 1: Failing tests.** Vitest: `format` (bytes/s ru "3,2 МБ/с", en "3.2 MB/s"; durations "12 ч 40 мин" / "12 h 40 min"), `errorText` fallback, language pick (`ru-RU` → ru, `de` → en, saved choice wins). Playwright (`?fake=`): `connected` shows IP, "NL", speed; `connecting`; `error` shows `error.<code>` text + hint; `conflict` shows both buttons and sends `force:true` only on "Включить Zatvor"; `daemon-down` shows "Zatvor не запущен" with "Запустить"; dark/light screenshots match the mockup layout (manual review once, then stored as baselines); `no-inline-style`: no element has a `style` attribute after every scenario.
- [ ] **Step 2–4:** fail, implement, pass (`npm test`, `npx playwright test`).
- [ ] **Step 5: Commit** `feat(ui): page foundation and tray popup`.

### Task 8: Panel: overview, profiles and subscriptions

**Files:** `ui/src/panel/{Shell,Overview,Profiles,SubscriptionSettings,DiffCard,HappHint,AddDialog}.tsx`; `ui/tests/panel.spec.ts`.

Sections in the nav: Обзор, Профили и подписки, Маршрутизация, Настройки, О программе (stage 2+ sections are not shown at all). Overview per the Panel mockup, limited to: state hero (country, IP, connected time, "Проверить сейчас", connect/disconnect), Туннель facts (profile, mode "Системный прокси, порт N", routing source, speed, Xray version), subscription usage (`<meter>` used/total, expiry, last update "через туннель"/"напрямую", next update, "Обновить", "Поддержка провайдера" link opened in the system browser), the last check result. Profiles: grouped by subscription, protocol badge, latency (button "Проверить задержку" → `/v1/latency`), connect on click, add (dialog: paste/drag a file/open file → `/v1/import`), update with the diff card (added/removed/changed names, warnings), remove with a confirm naming the subscription. Subscription settings: UA presets (Zatvor / Zatvor happ-compatible / Happ / custom), the "Отправлять данные устройства" switch with the README text of what is sent, the Happ hint card (spec §5.3 text, one button = PATCH UA to happ-compatible + one update; never automatic), `hwidLimitReached` and `announce` shown as cards.

- [ ] **Step 1: Failing Playwright tests:** `add-subscription` (one `import` call per click, the button disabled while in flight, the field cleared after success); `update-diff`; `happ-hint` (one PATCH then one update; dismiss hides it for this subscription); `remove-confirm`; `latency` (results shown in ms, `busy` handled); `send-device-off` sends `{"sendDevice":false}`; keyboard: every control reachable with Tab and visible focus.
- [ ] **Step 2–4:** fail, implement, pass.
- [ ] **Step 5: Commit** `feat(ui): panel overview, profiles and subscriptions`.

### Task 9: Panel: routing, settings, about; first run

**Files:** `ui/src/panel/{Routing,Settings,About}.tsx`, `ui/src/firstrun/*`, `ui/tests/{settings,firstrun}.spec.ts`.

- Routing: per subscription the source ("Как прислал провайдер" only when it has one, the three presets, "Профиль маршрутизации Happ" with import via the Task 2 route), with "Применится при следующем подключении" and a "Переподключить" button when it is the active one. Dev tools: the toggle, the list of targets from the API, the fail-closed note, the PowerShell Restricted-policy note (STATUS deferred item), Codex `respect_system_proxy` explanation.
- Settings: language, theme, "Запускать при входе в Windows" (`startAtLogin`), "Обновлять подписки при запуске" (`updateOnStart`), "Собрать диагностику" (save dialog → `save_diag`), log level; safe-mode badge with its explanation.
- About: version, Xray version, licences (`NOTICE`), "Что Zatvor отправляет в сеть" (the README section, ru/en).
- First run (shown while there are no subscriptions and no manual profiles), per FirstRunLink: step 1 paste (or open file), the device-registration warning exactly as the mockup before the first request, "Добавить и подключиться" → one `import`; step 2 connect progress with human errors and "Попробовать снова"; step 3 "Готово" with the tray-pinning hint (brief §6 Windows) and the dev-tools offer. The mockup's step 3 "Что защищать" and "Считать QR с экрана" are not shown (stage 2 / later).
- [ ] **Step 1: Failing Playwright tests:** `firstrun-happy` (warning visible before the request; exactly one import; connect; done); `firstrun-device-limit` (`hwidLimitReached` → human text, no retry); `firstrun-encrypted` (`encrypted_not_supported` text); `settings-persist` (each toggle → one PUT with the full settings from GET); `theme-lang` (switch applies at once, survives reload); `routing-change` shows the reconnect note.
- [ ] **Step 2–4:** fail, implement, pass.
- [ ] **Step 5: Commit** `feat(ui): routing, settings, about and first run`.

### Task 10: MSI, portable zip, macOS CLI build

**Files:** Create `installer/zatvor.wxs`, `installer/build.ps1`, `installer/test-msi.ps1`; modify `cmd/zatvor/main.go` (`uninstall-cleanup`), `.github/workflows/ci.yml`; remove `proto/installer/inno` and the Inno branch of `install.ps1` (ADR 0006 consequence).

**Interfaces:**
- MSI content in `[ProgramFiles64Folder]Zatvor`: `zatvor-ui.exe`, `zatvord.exe`, `zatvor.exe`, `xray.exe`, the bundled geo files and pin, `NOTICE`, `LICENSE`. Start-menu shortcut "Zatvor". `HKLM\Software\Microsoft\Windows\CurrentVersion\Run` value `Zatvor` = `"[INSTALLDIR]zatvor-ui.exe" --autostart`. `INSTALLDIR` added to the machine `PATH` (for the CLI). `MajorUpgrade` with "a newer version is installed" refusal. Release ldflags: `buildDefault=live`, version from the tag or `0.1.0-dev.<run>`.
- Uninstall: an immediate, impersonated custom action before `RemoveFiles` runs `zatvor.exe uninstall-cleanup`: POST `/v1/quit` and wait ≤ 30 s for `api.json` to go; if the daemon is not running, run `zatvord --revert-only` (new flag: revert the journal and devtools, then exit). Other users' journals: stage 3 (B8 Active Setup).
- Portable zip `zatvor-portable-safe-<ver>.zip`: the same files, `buildDefault=safe-only`, a `README-ru.txt` saying it changes nothing on the system.
- macOS CLI artifact `zatvor-macos-cli-<ver>.tar.gz` (universal `zatvord`, `zatvor`, Xray darwin, geo), `buildDefault=live` (live is refused off Windows, so it runs safe and only Xray's local ports are used).

- [ ] **Step 1: Failing CI test `installer/test-msi.ps1`** (windows-latest, elevated runner): install `/qn` → files present, Run value present, PATH contains the dir, `zatvord --version` from PATH works; upgrade 0.1.0 → 0.1.1 → one ARP entry; start the daemon live (CI gate env), connect to the 1b test server, then uninstall `/qn` → the system proxy equals the value before install (registry snapshot), no `Run` value, no dir, no PATH entry, no ARP entry, `%LOCALAPPDATA%\Zatvor` kept (user data). Also `TestUninstallCleanupNoDaemon` (Go): with a journal and no daemon, `uninstall-cleanup` reverts.
- [ ] **Step 2:** It fails (no MSI). **Step 3:** Implement `zatvor.wxs`, `build.ps1` (builds Go with ldflags, `cargo tauri build --no-bundle`, then `wix build`), the CI job `package-windows` uploading MSI + zip + SHA256SUMS, and `build-macos-cli`.
- [ ] **Step 4:** CI green on the new jobs.
- [ ] **Step 5: Commit** `feat(installer): MSI, portable safe zip and macOS CLI build`.

### Task 11: Live UI check on the Windows runner

**Files:** Create `ui/src-tauri/src/selftest.rs` (cargo feature `selftest`, off in release), `scripts/ci/ui-selftest.ps1`; modify `.github/workflows/ci.yml`.

- [ ] **Step 1:** The script installs the MSI built with the `selftest` feature, starts `zatvor-ui --autostart` and checks: the daemon comes up through the UI; after 50 s hidden, the UI tree's private working set ≤ 120 MB; 20 programmatic popup opens with the external `pixelwatch` median ≤ 150 ms; the page reports `styles=ok` and made no network request; a connect through the UI command path to the 1b test server reaches Connected with the tray icon state Connected; "quit" reverts the proxy (registry equals the snapshot) and leaves no zatvor process; at no point does a `conhost.exe` or visible console window belong to our process tree (brief §6 Windows). Results go to the job summary and an artifact.
- [ ] **Step 2:** Run in CI; fix until green twice in a row.
- [ ] **Step 3: Commit** `test(ui): live UI self-test on windows-latest`.

### Task 12: Docs and the stage 1 acceptance checklist

**Files:** `docs/decisions/0014-ui-process-model.md` (UI ↔ daemon launch, token stays in Rust, HTTP only, autostart = HKLM Run + `startAtLogin`, quit semantics), ADR 0005 status (Mac check done 2026-11-22, Tauri settled), ADR 0009 (transport settled: HTTP only, the UI uses it from Rust), README.md/README.en.md (Install, first run, what is sent), `docs/checklists/stage-1c.md` (Russian, for Artur), STATUS (1b merged as 7f4b1a0; 1c done; deferred list), CHANGELOG.

- [ ] **Step 1:** The checklist has two parts:
  1. **Windows PC, safe mode** (nothing installed): unzip the portable build to a folder, run `zatvor-ui.exe`, paste the test subscription (the app shows the device warning first; this is the one request that registers the device, and Artur is warned in the chat before it), connect each of Hysteria2-DNS, XHTTP and Vision, look at the popup on his taskbar, the panel, both themes and languages, then quit. In safe mode the connection goes through his other VPN, so it proves the app flow, not home internet.
  2. **Home internet on Artur's Mac** (his choice, 2026-12-02): download `zatvor-macos-cli`, clear the quarantine flag (`xattr -dr com.apple.quarantine <dir>`), start `./zatvord` in one Terminal tab, then in another `./zatvor add` (paste the link at the prompt), `./zatvor profiles`, and for each of Hysteria2-DNS, XHTTP and Vision `./zatvor connect <id>` + `./zatvor check` (exit 0 and the VPN server's IP, not his home IP), then `./zatvor quit`. If a VPN is on on the Mac, the checklist asks him to turn it off for the check, since otherwise the result does not prove home internet. Nothing is changed on the Mac: off Windows the daemon runs safe and uses only Xray's local ports.
- [ ] **Step 2: Commit** `docs: stage 1c ADR, README install, checklist and status`.

---

## Rulings in this plan (what is in 1c and what is not)

- **Not in 1c, by stage:** protection UI (apps, pause, allow-list, the "VPN down, apps paused" popup), notifications, statistics and history, the extra checks (IPv6, DNS, time zone), auto-select and failover (R3.7 needs the protection rules): stage 2. QR from screen, the `zatvor://` deep link, the local-port-only and TUN modes, the updater, the full multi-user uninstall cleanup (B8 Active Setup), the signed release with Artur's Ed25519 key: stage 3. Each is listed in STATUS.
- **City is not shown:** the country comes from the bundled `geoip.dat`, offline; a city needs a network lookup we do not do.
- **The token never reaches the page:** the Rust core is the only API client, so no browser origin is added to the API and HTTP stays the only transport (ADR 0009, 0014).
- **Autostart:** one HKLM `Run` value written by the MSI and removed by its uninstall, plus the per-user `startAtLogin` setting that makes `--autostart` exit. No per-user registry writes.
- **Routing changes apply at the next connect;** the UI offers "Переподключить".
- **The atomic-file refactor** planned for 1c is deferred until after stage 1 acceptance: it touches the store, settings and dev-tool writers and buys nothing for the UI.
- **Speed and traffic are in 1c** (the approved popup shows them, brief §5.1), sampled only while a UI is subscribed.
