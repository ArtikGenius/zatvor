# Zatvor

Russian version: [README.md](README.md)

**Status: in development.** There is no release yet; stage 1 and app protection (stage 2, Windows) are accepted, and the service and per-app network blocks (stage 3a) are built and wait for Artur's check (see "Install" and [docs/checklists/stage-3a.md](docs/checklists/stage-3a.md), in Russian).

Zatvor is a free desktop client that (1) runs Xray-core and accepts what the Happ client accepts, (2) keeps chosen applications from ever using a non-allowed public address (they are frozen, then closed or cut off from the network), and (3) sends Russian traffic directly while AI services, blocked sites and developer tools go through the tunnel. It is aimed at non-technical users in Russia who paste a subscription link, and at developers running Claude Code, Codex and Gemini CLI.

No telemetry. No referral links.

Licence: GPL-3.0, see [LICENSE](LICENSE). Third-party components: [NOTICE](NOTICE).

## Install and first run

There is no signed release yet. CI on GitHub builds the packages: open the latest green run of the `ci` workflow at https://github.com/ArtikGenius/zatvor/actions and download the artifacts at the bottom of the page.

- `zatvor-windows`: `zatvor-<version>.msi` (per-machine, into `Program Files\Zatvor`, starts at login) and `zatvor-portable-safe-<version>.zip` (the portable safe build: unzip to a folder and run `zatvor-ui.exe`; it changes no system setting and cannot go live).
- `zatvor-macos-cli`: `zatvor-macos-cli-<version>.tar.gz` with `zatvord`, `zatvor` and Xray, no window. On macOS the daemon runs in safe mode and uses only Xray's local ports.

Check `SHA256SUMS` next to the files. The builds are unsigned, so Windows and macOS warn. Step by step acceptance of stage 1 (in Russian): [docs/checklists/stage-1c.md](docs/checklists/stage-1c.md). The MSI has not yet been checked by hand on a real system: do not install it on a computer you depend on.

First run: paste a subscription link (or a single server link, or a config file). Before adding it, Zatvor warns that the provider will see a new device: adding registers it with the provider and takes one place in the device limit. Then the app connects and checks the tunnel.

App protection (Windows, stage 2): on the third first-run step choose the apps (Claude, Claude Code, Codex, Cursor, browsers or your own). If the tunnel drops or the exit address leaves the allowed set, their whole process trees freeze and carry on from the same place after a new positive check. If the address has not returned in 60 seconds, the apps are closed while still frozen (unsaved data is lost; the "do not close programs" setting keeps them frozen). "Pause" in the tray popup turns protection off for 15 minutes or an hour after a warning. There is also a "protection only" mode beside your own VPN, and `zatvor run -- <command>` for a single command. Quitting Zatvor while apps are frozen closes them; a setting can change that to "keep frozen" or "resume". Details: [ADR 0015](docs/decisions/0015-protection-engine.md), [ADR 0016](docs/decisions/0016-process-identity.md); the check (in Russian): [docs/checklists/stage-2.md](docs/checklists/stage-2.md). The portable safe build freezes and closes nothing: it only records what it would have done.


The Zatvor service (stage 3a, installed MSI only, Windows). The MSI installs the service `ZatvorHelper` ("Zatvor Helper"). It runs as the system account so that it can cut one app's network (Windows Filtering Platform filters) and so that apps can be closed politely. It listens only on the pipe `\\.\pipe\zatvor-helper`, serves only `zatvord.exe` from its own folder, acts only on processes of your user, and touches neither your user registry, the system proxy nor your files. The network filters live under their own provider name, are tied to your user, survive Zatvor exiting and vanish on reboot; uninstalling the MSI removes the service, the filters and its state. The portable safe build contains no service. Details: [ADR 0017](docs/decisions/0017-helper-and-network-blocks.md), check: [docs/checklists/stage-3a.md](docs/checklists/stage-3a.md) (Russian).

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

Tunnel check: on every connect and recovery, on `zatvor check`, and then every 60 seconds while the tunnel is up, Zatvor asks three public IP-check services for your address through the tunnel: `https://api.ipify.org`, `https://ipv4.icanhazip.com` and `https://v4.ident.me` (over IPv4; the IPv6 services `https://api6.ipify.org`, `https://ipv6.icanhazip.com`, `https://v6.ident.me` are asked in parallel, their result is shown separately). All of them are queried in parallel, once per check, with a 10 second limit each. The check is OK when two of the three name the same address. After a network change or a wake from sleep the check runs at once. Each request is a plain GET with no cookies and no identifiers, on a new connection; the services see only the tunnel's exit address. When the result is undecided (too few answers) the check is repeated once after 2 seconds. The same three services also serve when Zatvor recovers by itself: after Xray restarts following a crash, and after a geo-set switch and its rollback. While recovering (a check failed or the proxy could not be applied), the check repeats with growing intervals up to 5 minutes: after 10 seconds, then 20, 40 and so on.

Volume probe: after every connect and recovery Zatvor downloads 128 KiB once through the tunnel from `https://speed.cloudflare.com/__down?bytes=131072` (15 second limit), to catch a tunnel that answers small requests and then hangs under load. The request carries nothing about you; the service sees the tunnel's exit address.

App protection (stage 2, only when you turn it on and choose apps). While at least one protected app runs, Zatvor checks the address the way the app goes out: through the Windows system proxy (as WinHTTP resolves it, auto-detect and PAC included), through the proxy in `env.HTTPS_PROXY` of `~/.claude/settings.json` (Claude Code) or the `HTTPS_PROXY` variable. A command-line tool without a proxy of its own is checked through Zatvor's dev-tools inbound only in our tunnel mode with the "Developer tools" switch on: only then does Zatvor hand that inbound to such tools. Otherwise (the switch off, the default, or "protection only" mode) the tool really goes direct, and the direct path is checked: if it shows an address that is not allowed, its group pauses. That is why first run puts such tools in a group of their own, "AI in the terminal", so their leak does not pause Claude or ChatGPT. Only the apps of a group that run now are checked: an app that is installed but not running checks nothing. While our tunnel is not connected nothing is checked at all: without the tunnel the answer is "not allowed" anyway, and a check would show your home address to the services. A group closed by the timer is checked again only once one of its apps runs again. What is sent, and how often:

- The address over IPv4 and IPv6: the same six services as above (`api.ipify.org`, `ipv4.icanhazip.com`, `v4.ident.me`, `api6.ipify.org`, `ipv6.icanhazip.com`, `v6.ident.me`). Every 60 seconds in our tunnel mode; every 5 seconds in "protection only" mode (beside your own VPN). In trouble more often: every 2 seconds for the first minute, then every 10 seconds. A network change, a wake from sleep and a settings change check at once. Waiting for answers lasts up to 10 seconds, and with no answer one retry follows after 2 seconds. Every check uses a new connection with no reuse.
- Route check of the services: `GET https://<host>/cdn-cgi/trace` for the services of the running catalog apps: `claude.ai`, `api.anthropic.com`, `chatgpt.com`, `api.openai.com`. The reply holds the address (`ip=`) and country (`loc=`) the service sees. Every 2 minutes, and at once on connect, a routing change, a network change, a wake and the start of another app of the group.
- DNS: one ordinary A query for `whoami.akamai.net` through the system resolver, at most every 10 minutes and on a network change (never a TXT query). It shows your DNS resolver's address and only warns, it never freezes anything.
- The time zone, the process list, the TCP connection table, the gateway MAC and the proxy settings are read locally and sent nowhere. Connections to local-network addresses (10.*, 172.16–31.*, 192.168.*, link-local), which the system proxy sends direct anyway, are not counted as a leak. The country of an address comes from the bundled `geoip.dat`.

All of this carries no cookies and no identifiers. The check services see the exit address (your provider's or the tunnel's), and `whoami.akamai.net` sees your DNS resolver's address. The event history, the statistics and the notifications stay on this computer (`history.jsonl`, up to 5 MiB per file, three files); notifications are local and nothing leaves the machine.

Geo data: the first connect with a Happ profile that names geo files Zatvor does not bundle downloads them through the tunnel from the URLs in that profile (https only). Bundled geo files are checked against pinned SHA-256 values.

Other network use: a verified download of Xray-core from the official GitHub releases (no data about you). Nothing about you is sent anywhere else.
