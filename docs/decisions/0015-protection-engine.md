# 0015: Protection engine

Status: accepted, 2026-12-06 (stage 2). Decisions D1 to D8 were approved by Artur on 2026-12-03 with the plan; the rulings below were taken during the stage and are recorded in the stage ledger.

## Context

Apps the user marks as protected (Claude, Claude Code, Codex, Cursor, browsers, any exe) must never reach the network with a wrong address. When the tunnel drops, the exit leaves the allowed set, or a protected service sees the wrong address, their whole process trees are frozen at once and resumed only after a fresh positive check from the current network. This works in our own tunnel mode and in "protection only" mode beside someone else's VPN. The design follows spec §7 and the pitfall list K1 to K29 ([known-pitfalls](../known-pitfalls.md)). Process identity and the freezer are in [0016](0016-process-identity.md).

## Decision

### One pure automaton per group, one manager around it

`internal/protect/fsm` is a pure, deterministic automaton with no I/O and no clock reads; it runs on fake clocks in tests. One instance per group (apps that share one allow rule). Groups are independent: one group's failed route check never holds another (K9).

States: `idle` (no matched process runs), `checking` (running, no verdict of this network generation yet, not frozen), `ok`, `suspect` (frozen, waiting), `paused` (user pause), `closed` (closed after the timer, until the next positive verdict) and `off` (protection disabled or a trusted network). Every state has an exit on a fresh probe or a timer (K8; a property test checks it).

Inputs: apps running or gone, verdicts, tunnel down, network change, sleep, wake, user pause and resume, close now, keep, enable and disable, trusted and untrusted, adopt. Outputs: freeze, resume, close, want probe, notify. `protect.Manager` feeds the automaton, executes its actions through the freezer, schedules the probes and serves the API.

Rules of the automaton:

- A verdict is `ok`, `bad` or `unknown` (K13). Unknown never becomes ok; a second unknown in a row freezes, a single unknown in an ok group is re-probed on the trouble cadence at once. A verdict of an older network generation is dropped (K14). After sleep, wake, a network change, a restart or a settings change nothing resumes without a probe of the current generation (K11).
- Starting with a verdict that is at most two minutes old (the route-check cadence) a running idle group may go straight to ok; otherwise it is `checking` and a probe is requested.
- A process that starts while its group is frozen or closed is frozen within one scan (K6).
- A frozen process stays a member of its group while it lives, also when the process its rule matched (its root) is gone: a child whose root the user ended while the group was frozen is no longer matched, yet it is never resumed by "the apps are gone", only by a fresh ok verdict, and the close timer closes it otherwise (final review I1). The processes of an app the user removes from the group are not held this way.
- A child created in the same tick of the coarse Windows creation clock as its parent is the parent's child (final review I5).

### Probes and verdicts

- `rules.Evaluate` is the only place that turns answers into a verdict. `probe.Result.Status` is reachability only (ruling T6-1): `ok` when two or more answers arrived, `unknown` otherwise, `none` only for IPv6 with no IPv6 route; the probe never returns `bad`.
- An IP probe waits for every service up to 10 s and returns all answers. An answer outside the allowed set counts however late it comes (K15). Answers inside one allowed country agree (K17). For a tunnel-only rule the tunnel must be up and an answer is allowed when it is the tunnel's exit address or lies in the tunnel exit's country. Every kind needs two agreeing allowed answers for ok (ruling T2-1); a route trace of a service host decides from its single answer.
- IPv4 and IPv6 are judged separately (K16). Ruling T9-2 and T9-5: IPv6 "none" (no route) is ignored; on a proxied path (a system or environment proxy that resolves to a proxy), IPv6 with no answers while IPv4 on the same path is ok counts as "none", because the app's IPv6 goes through the same proxy and no IPv6 egress exists to leak; IPv6 "unknown" counts for the verdict (never ok) on a Direct path and whenever IPv4 on the path is not ok.
- Offline is declared only after one retry 2 s later (K18). Every probe uses a new HTTP client without keep-alive and carries the network generation.
- Split routing in the protection-only mode (acceptance, 2026-12-08, Artur's choice): another client's routing may send one IP service around the VPN (seen: `api.ipify.org` direct, the other two through the VPN). When the allowed answers alone are ok and every route trace of the group on that path sees an allowed address, the answers outside the rule are the warning `ip_split`, not bad. A VPN drop shows on every service and stays bad at the IP cadence; a protected service that sees the wrong address is bad through its trace. An app without services of its own (no trace) and our tunnel mode keep the strict rule.
- Route check (K27): `GET https://<service>/cdn-cgi/trace` for the services of the running catalog apps (`claude.ai`, `api.anthropic.com`, `chatgpt.com`, `api.openai.com`); `ip=` and `loc=` are read; a 404 or missing fields give unknown, never bad.
- Evidence is per app and only from the apps of a group that have running processes (spec §7: route checks for the services of running protected apps only; final review C1): an installed app that does not run adds no probe path and no route trace. An app that starts in a running group is probed at once. Only a `zatvor run --group` check of a group with nothing running takes every app of the group.
- Each app is probed through the path it uses (K28): the system proxy as WinHTTP resolves it (auto-detect and PAC included, re-read on every probe), for environment-proxy apps the `env.HTTPS_PROXY` of `~/.claude/settings.json` (Claude Code) or `HTTPS_PROXY` of the user environment, else direct. Only in our tunnel mode with dev-tools routing on (`Deps.DevToolsOn`, the daemon's dev-tools state) does such an app without a proxy of its own go through the dev-tools inbound (`http://127.0.0.1:<dev-tools port>`, which Zatvor's shell blocks and wrappers then hand to these tools), or the system path when that port is not known; with dev-tools routing off (the default) nothing hands it that inbound, so it really goes direct and is probed direct (final re-review C1). Turning dev-tools routing on or off probes again at once. First run puts the selected terminal tools (`AppInfo.Terminal`) in a group of their own, `ai-terminal` ("ИИ в терминале"), under the same rule as `ai`, so a terminal tool's direct leak freezes only that group, not Claude Desktop or ChatGPT. Files and the registry are only read.
- In our tunnel mode, while the tunnel is not connected, no probe runs at all: every verdict is bad without one, and a probe would only show the home address to the IP services and the protected services (final review I4). Groups that need a verdict then get bad at once, with the reason `tunnel_down` (the paused notice says the VPN is down, not that the address is not allowed). A closed group with nothing running is not probed until one of its apps runs again; that start is frozen until its probe is ok.

### Cadences

| What | When |
|---|---|
| Process scan | every 250 ms while any group is not ok; every 2 s while all are ok; at once on an engine event |
| Tunnel check (our tunnel modes) | on connect and recovery, every 60 s while connected, at once after a network change or wake |
| IP check of protected groups | every 60 s in tunnel mode and every 5 s in protection-only mode, only while a protected app runs, only for the paths of running apps, and never in tunnel mode while the tunnel is down |
| Route check (service hosts) | every 2 min and at once on connect, a routing or profile change, a network change, wake and the start of an app in a running group; only for running apps, never in tunnel mode while the tunnel is down |
| Trouble (any group not ok) | probes every 2 s for the first minute, then every 10 s (K24); a failed or unknown probe is repeated on this cadence, never back to back and never deferred to the 2 min timer (ruling T9-3) |
| DNS `whoami.akamai.net` | one A query at most every 10 min and on a network change, never TXT (K23) |
| Gateway-MAC and TCP-table reads | gateway on network events; TCP table for the bypass view every 5 s |

An engine event (tunnel up, down, degraded) triggers a scan immediately, so a tunnel loss needs no polling (spec §7, commit e28aa37). The network and power watch (netwatch) starts asynchronously; if its start has not returned after 5 s, the daemon logs it, the protection view carries the warning `netwatch_unavailable` and the diag bundle's `state.json` names its state (final review I6): until it runs, only the cadences above notice sleep, wake and network changes. Per group at most one probe round of any kind is in flight; every round carries a start sequence and a result older than the last applied one is dropped (rulings T11-11, T11-12).

### Close policy

- After 60 s (`CloseAfterSec`, default 60) in `suspect` without a positive verdict the group is closed while still frozen: `TerminateProcess` on the verified handle, never resumed first (K10, D3: the timer runs also before the first positive check of a session). Closed groups wait for the next positive verdict.
- `KeepFrozen` ("Не закрывать программы") keeps them frozen; "Закрыть сейчас" closes at once; "Не закрывать" in the popup keeps one group for the current episode without a persisted change (`POST /v1/protection/keep`, ruling P6). There is no polite close in stage 2 (stage 3).
- A failed freeze is retried with backoff (the next scan, then 1 s, 2 s, capped at 5 s) as long as the group is not ok; one notification per episode, kind `freeze_failed` when every freeze in the batch failed (ruling T9-7).
- **Give-up** (the supervisor cannot keep the daemon alive): every journaled process is closed on its verified handle unless `KeepFrozen` is on; what stays frozen is written to `giveup.json` and shown by the UI, and the next daemon start adopts it ([0016](0016-process-identity.md)).
- **Uninstall** (`zatvord --revert-only`, ruling T5-2): each verified frozen entry is closed regardless of `KeepFrozen`. Zatvor is being removed, so keep-frozen has no future, and resuming would release protected apps without the tunnel.
- **User quit** (`Protection.OnQuit`, owner's decision of 2026-12-06): `"close"` (the default; a missing value reads as it) closes the verified frozen apps like a give-up, unless `KeepFrozen` is on, then they stay frozen for the next start; `"keep"` leaves them frozen and journaled for the next start; `"resume"` resumes each once, after a warning that addresses will not be checked, and the setting is saved only after that confirmation. Only `POST /v1/quit` (the tray's and the panel's Quit) applies the setting. A termination by signal or a service stop, a crash, the supervisor's give-up and an uninstall never apply it; a signal or service stop currently leaves the apps frozen and journaled, which behaves like `"keep"`.

### Decisions of the plan (stage 2)

- **D1 Own processes** are identified by install directory and our WebView2 `--user-data-dir`, so no start-up race exists before the UI registers ([0016](0016-process-identity.md)).
- **D2 "Пауза"** (Artur's choice): protection off for 15 or 60 minutes after a warning and a confirmation. Frozen apps are resumed; nothing is frozen or closed while paused; the popup and tray show the time left; "Включить защиту" ends it early. When it ends every group with running apps goes to `checking` and needs a fresh probe; an app running then is frozen only on a bad verdict. The pause is in memory only, a daemon restart ends it and protection comes back on (ruling P5); turning protection off ends it too (final review M1). Turning protection off for good is a panel switch with its own confirmation.
- **D3** The 60 s close timer runs in every frozen state (above).
- **D4 Proxy-ignoring apps** (spec §7.8) are found in the TCP table: in system-proxy mode a protected process with an established connection to an address the proxy would carry bypasses the proxy and is shown "не защищён: идёт мимо прокси". Addresses our system proxy's bypass list sends direct by design are not a leak: loopback, private (10/8, 172.16/12, 192.168/16, IPv6 unique-local) and link-local (final review I3). Groups that are paused or off are not checked (M4), and the flag belongs to the process (PID and creation time), not to a PID (M5). A frozen group shows frozen first and bypass as a second flag (ruling T9-4).
- **D5 DNS** (spec §7.2): a freeze comes only from the config analysis (the protected services' domains resolve outside the proxy path; reason `dns_config`, re-run on every config change). The runtime `whoami.akamai.net` check is a warning only (K26).
- **D6 Volume probe**: after every connect and recovery the engine downloads 128 KiB through the tunnel from `https://speed.cloudflare.com/__down?bytes=131072` within 15 s; failure means not connected (error code `tunnel_check_volume`). Stage 1 found an XHTTP server that passed a tiny check and then hung.
- **D7 Failover** (R3.7) goes only to profiles on the user's fallback list, in order, only when that profile's last confirmed exit country is allowed by every group with protected apps running (the last country per profile is kept in `exits.json`, ruling P3), only after 30 s in degraded with a failed recovery, and is off by default.
- **D8 `zatvor run` with no daemon** exits 69 (the address cannot be confirmed). `run` and `check` (rulings T11-2 to T11-12): `run` needs a current ok verdict for its rule (the named group's verdict; tunnel-only needs the tunnel check ok), waits for one with `--wait`, otherwise exits 69 with the reason; the run group tracks the whole process tree and lives until no tracked process is left; the exit code is the root's, or 75 if the daemon closed any of the group in freeze; run groups are persisted in `runs.json` and restored before adopt; `zatvor check` with protection paused or off (trusted network) exits 2, never 0.

### Trusted networks and the allow-list

Trusted networks (by gateway MAC) put every group `off` with the reason "доверенная сеть"; they can be set only from the panel, with a confirmation and a warning in proxy mode (K22). The allow-list is never auto-filled, the home address is never suggested as allowed, IPv6 is confirmed separately and the last local change can be undone (K19 to K21).

## The leak windows

What can reach the network with a wrong address, and for how long:

- **Our tunnel mode, tunnel loss:** at most the latency of the engine event, which triggers an immediate scan and freeze. Measured on the CI runner: child and grandchild suspended 9 to 12 ms after the tunnel went down.
- **Our tunnel mode, exit leaves the allowed set without a tunnel loss:** at most the 60 s tunnel check period plus the probe time (up to 10 s); a network change or wake probes at once.
- **Protection-only mode:** at most 5 s plus the probe time (up to the 10 s window) after the other VPN drops, because no event of ours says so; a network change event shortens it.
- **A protected app that starts while frozen:** at most one scan, 250 ms plus the scan time (measured 230 to 261 ms).
- **Apps that ignore the proxy:** they are not frozen by a tunnel drop that never happens to them; they are shown "не защищён" (D4). Without our own network block (stage 3) only the address checks protect them.
- **Not covered in stage 2:** traffic of apps that cannot be matched by a rule, apps running elevated (shown "не защищён: запущен от администратора"), and Zatvor itself being killed between a drop and the freeze (a restarted daemon freezes what it matches and adopts what the journal holds).

## Consequences

- The automaton is testable without time or processes; the manager's tests run it with a fake table, fake control, fake clock and fake probes, and the Windows runners run the same manager with real processes the test spawned.
- Idle cost was measured on the runner: 0.326 % and 0.328 % CPU over 10 minutes (budget below 0.5 %), peak private working set 39.4 and 39.2 MB (budget 60 MB), with protection on, one group ok and no UI subscribed.
- IPv6 "unknown" on a Direct path freezes the group (it never counts as ok); a network with broken native IPv6 can therefore freeze apps that are checked directly. This was reported to the owner in the stage summary.
- Pause is lost on a daemon restart (fail safe).
- A user quit with the default setting closes frozen apps: their unsaved data is lost. The panel says so, and the other two settings exist for people who do not want that.
