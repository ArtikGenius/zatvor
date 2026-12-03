# Zatvor

Russian version: [README.md](README.md)

**Status: in development.** There is no release yet; CI builds are going through stage 1 acceptance (see "Install").

Zatvor is a free desktop client that (1) runs Xray-core and accepts what the Happ client accepts, (2) keeps chosen applications from ever using a non-allowed public address (they are frozen, then closed or cut off from the network), and (3) sends Russian traffic directly while AI services, blocked sites and developer tools go through the tunnel. It is aimed at non-technical users in Russia who paste a subscription link, and at developers running Claude Code, Codex and Gemini CLI.

No telemetry. No referral links.

Licence: GPL-3.0, see [LICENSE](LICENSE). Third-party components: [NOTICE](NOTICE).

## Install and first run

There is no signed release yet. CI on GitHub builds the packages: open the latest green run of the `ci` workflow at https://github.com/ArtikGenius/zatvor/actions and download the artifacts at the bottom of the page.

- `zatvor-windows`: `zatvor-<version>.msi` (per-machine, into `Program Files\Zatvor`, starts at login) and `zatvor-portable-safe-<version>.zip` (the portable safe build: unzip to a folder and run `zatvor-ui.exe`; it changes no system setting and cannot go live).
- `zatvor-macos-cli`: `zatvor-macos-cli-<version>.tar.gz` with `zatvord`, `zatvor` and Xray, no window. On macOS the daemon runs in safe mode and uses only Xray's local ports.

Check `SHA256SUMS` next to the files. The builds are unsigned, so Windows and macOS warn. Step by step acceptance of stage 1 (in Russian): [docs/checklists/stage-1c.md](docs/checklists/stage-1c.md). The MSI has not yet been checked by hand on a real system: do not install it on a computer you depend on.

First run: paste a subscription link (or a single server link, or a config file). Before adding it, Zatvor warns that the provider will see a new device: adding registers it with the provider and takes one place in the device limit. Then the app connects and checks the tunnel.

Uninstalling the MSI stops the daemon and restores the system proxy; if that cannot be done, the uninstall fails and Zatvor stays installed. Then run `"%ProgramFiles%\Zatvor\zatvord.exe" --revert-only --safe` as the same user (without `--safe` the MSI build wants `ZATVOR_ALLOW_LIVE=1` and refuses; if live mode ever ran with that variable set, set it for one command and use `--revert-only --live`) and uninstall again (the failed step's output is in `%TEMP%\zatvor-uninstall-cleanup.log`). Your data in `%LOCALAPPDATA%\Zatvor` is kept on uninstall; the web view's data is in `%LOCALAPPDATA%\dev.zatvor.ui`.

## What Zatvor sends

Zatvor contacts a subscription server when you add or refresh a subscription, at daemon start only if you turned on update-at-start (off by default), and on a schedule while the tunnel is up (see below). There is no telemetry.

A request to a provider carries:

- Your subscription URL (it usually holds your token). It is stored only in the encrypted file and never appears in logs or error messages.
- `User-Agent`. The default is `Zatvor/<version> (<OS>)`. A profile can choose `Zatvor/<version> (<OS>; happ-compatible)` or a Happ identity like `Happ/<version>/<OS>/zatvor`. Pick the Happ identity only on purpose: it pretends to be another client.
- `Accept-Encoding: gzip`.
- `x-hwid`: 32 hex characters, computed as HMAC-SHA256 of the machine id and the subscription host ([ADR 0008](docs/decisions/0008-hwid-algorithm.md)). The machine id cannot be recovered from it, and each provider sees a different value. It is always sent, because providers count devices by it. So the first request registers a device with the provider.
- `x-device-os`, `x-ver-os`, `x-device-model`: OS name, OS version and device model. Sent by default. Turn them off with the "send device info" switch (`SendDevice`) in the subscription settings; `x-hwid` stays.

New subscriptions are created with the device headers on (`SendDevice=true`, [ADR 0008](docs/decisions/0008-hwid-algorithm.md)); the switch to turn them off is in the subscription settings in the panel.

The app itself makes no network request: its window talks only to the daemon on this computer (127.0.0.1), and the server's country comes from the bundled `geoip.dat`.

Not sent: user name, computer name, installed programs, cookies. The request ignores the OS proxy settings. Adding a subscription, pressing refresh and the optional refresh at daemon start (setting `UpdateOnStart`, off by default) go through the tunnel when it is up and directly otherwise. Scheduled updates (every 24 hours by default, or the provider's interval, never more often than hourly) go only through the tunnel: with no tunnel they send nothing and are tried again a minute later.

If the server redirects to a different host, `x-hwid` and `x-device-*` are not forwarded. No redirect carries a `Referer` header (it would hold the subscription URL and its token). A redirect from https to http is refused.

Server latency test: only when you run it, Zatvor makes an HTTP GET to `https://www.gstatic.com/generate_204` through each tested server (via Xray, not directly from your address). The request carries nothing about you.

Tunnel check: on every connect, on `zatvor check` and in those recovery cases, Zatvor asks three public IP-check services for your address through the tunnel: `https://api.ipify.org`, `https://ipv4.icanhazip.com` and `https://v4.ident.me` (over IPv4; the IPv6 services `api6.ipify.org`, `ipv6.icanhazip.com`, `v6.ident.me` are asked in parallel, their result is shown separately and does not affect the check). All three are queried in parallel, once per check, with a 10 second limit each. The check is OK when two of them name the same address. Each request is a plain GET with no cookies and no identifiers; the services see only the tunnel's exit address. The same check, with the same three services, also runs when Zatvor recovers by itself: after Xray restarts following a crash, and after a geo-set switch and its rollback. While recovering (a check failed or the proxy could not be applied), the check repeats with growing intervals up to 5 minutes: after 10 seconds, then 20, 40 and so on. There is no timer that checks while everything works.

Geo data: the first connect with a Happ profile that names geo files Zatvor does not bundle downloads them through the tunnel from the URLs in that profile (https only). Bundled geo files are checked against pinned SHA-256 values.

Other network use: a verified download of Xray-core from the official GitHub releases (no data about you). Nothing about you is sent anywhere else.
