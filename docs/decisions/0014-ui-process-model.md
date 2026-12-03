# 0014: UI process model

Status: accepted, 2026-12-03 (stage 1c).

## Context

`zatvor-ui` (Tauri 2, [0005](0005-ui-framework.md)) is the tray icon, the popup and the panel. It is a client of
`zatvord`'s local API ([0009](0009-local-api.md)) and must start, find and stop the daemon without handing
the page anything secret. Stage 1c also has to decide how the UI starts at login and what "quit" means.

## Decision

- **The Rust core is the only API client.** It reads `Run/api.json` and `Run/token` from the daemon's data
  directory, checks that the daemon answers as ours before the token is sent to a port, and calls
  `http://127.0.0.1:<port>` with `Host: 127.0.0.1:<port>`. Its HTTP client never uses a proxy (no environment,
  no system proxy). The page calls Tauri commands and receives API bodies, `daemon:*` events and `ui:settings` (below); it
  never sees the token. The settings it reads carry port numbers (`localApiPort`, `ports`), which are not secret.
- **Settings are shared by event.** The popup and the panel each have a store. After a settings write succeeds
  (`PUT /v1/settings`, or `POST /v1/devtools`, which changes `devTools`) the core emits `ui:settings` with the
  new settings to every window, which replace their copy and re-apply theme and language; the tray follows the
  same event. The page has no `emit` permission (listen and unlisten only). A window that writes settings reads
  them first, so it never sends a stale copy back.
- **HTTP only.** No named pipe and no browser origin is added to the API, which keeps one transport and one
  set of request checks ([0009](0009-local-api.md): `Origin` stays absent, empty or `null`). The question left
  open in 0009 is settled: the UI uses the HTTP API from Rust.
- **The page holds no secrets.** A subscription URL goes from the add dialog to the core in one request and is
  not kept (the add dialog clears it when it closes); listings carry no secrets ([0009](0009-local-api.md)). The core forwards bodies unchanged and
  strips nothing itself.
- **Launch.** The UI starts `zatvord` (found next to its own executable) when no daemon answers, passes `--safe`
  and `--data-dir` on when it was given them, and follows the daemon's event stream. A second UI process shows
  the panel of the first (single instance). In the portable safe-only build ([0004](0004-safe-mode-and-test-guard.md))
  the daemon cannot go live whatever the UI passes.
- **Autostart is one HKLM `Run` value** (`"[INSTALLFOLDER]zatvor-ui.exe" --autostart`) written by the MSI and
  removed by its uninstall, plus the per-user setting `startAtLogin`. With `--autostart` the UI exits at once
  when `startAtLogin` is false, before it starts a daemon (a start would re-apply dev tools and update
  subscriptions), and opens no window when it is true. There are no per-user registry writes. A running daemon
  answers `GET /v1/settings`; without one the settings file is read, never written.
- **Quit** (tray menu, panel) asks the daemon to quit (`POST /v1/quit`): it disconnects, restores the system
  proxy and removes its discovery file; then the UI exits. Closing the popup hides it; closing the panel destroys its window and the next "Open panel" creates it again. The UI keeps running in the tray either way.
- **Routing changes apply at the next connect.** The UI offers "Переподключить".
- **Uninstall and upgrade close the UI through the product** ([0006](0006-installer-and-install-script.md)):
  `zatvor uninstall-cleanup` writes `Run/uninstalling` before it quits the daemon; a UI that sees the daemon go
  and finds a fresh marker removes it and exits. No process is looked up by name. A marker older than ten
  minutes is ignored as the leftover of a failed uninstall.
- **Country, not city.** The country shown comes from the bundled `geoip.dat`, offline; a city would need a
  network lookup that Zatvor does not do.
- **Speed and traffic** are sampled only while a UI is subscribed to the event stream, so a daemon with no UI
  stays idle (spec §12, CPU < 0.5 %).

## Release builds and what each package is for

Per [0004](0004-safe-mode-and-test-guard.md) "Release builds": the MSI and the macOS CLI are `live` builds, the
portable zip is `safe-only`. Off Windows `live` resolves to safe, so on a Mac only Xray's local ports are used
and no system setting changes. ADR 0004 says the live MSI build needs no `ZATVOR_ALLOW_LIVE`, but the daemon's `liveGate` still
requires it; the owner approved the fix on 2026-12-03 and deferred it to before the first public release (STATUS
"Release blocker"). The live MSI is not verified on a real system. The developer's main PC runs only
the portable safe build.

## CI additions

- `package-windows` builds and tests the MSI and the portable zip on a disposable runner (artifact
  `zatvor-windows`); `build-macos-cli` builds the universal CLI (artifact `zatvor-macos-cli`).
- The `ui` job runs the Rust tests and clippy, the CSP greps (no inline styles, no network in the page),
  typecheck, vitest and the Playwright screenshots.
- **Refreshing screenshot baselines** (`ui-baselines` workflow): the linux baselines must come from the CI
  runner image, since font rasterising differs between distro releases. After a deliberate visual change, push
  the branch as `ui-baselines/<name>`. The workflow regenerates the images and commits them to that branch.
  Look at the committed images, bring the commit into the working branch, then delete `ui-baselines/<name>`.

## Consequences

- No UI feature can need the token in the page; anything that looks like it needs one is a new API route.
- Stage 3 (helper service, per-user cleanup, updater) revisits autostart and the uninstall of other users'
  state.
- The uninstall marker and the cleanup order are a contract between `cmd/zatvor/uninstall.go` and
  `ui/src-tauri/src/daemon.rs`; change both together.
