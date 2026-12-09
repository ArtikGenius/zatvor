// A scripted stand-in for the Tauri core, for tests in a plain browser:
// ?fake=<scenario>. It answers like the local API (same field names) and keeps
// every request in window.__fakeCalls so a test can see what the page sent.
import type { Bridge, Unlisten } from "../bridge";
import type {
  ApiError,
  AppRef,
  AppView,
  CatalogApp,
  CheckView,
  DevTarget,
  Diff,
  EngineState,
  GroupView,
  HelperStatus,
  ImportResult,
  LatencyResult,
  ProfileInfo,
  ProtectionConfig,
  ProtectionRule,
  ProtectionView,
  Suggestion,
  Settings,
  HistoryEvent,
  Stats,
  SubscriptionInfo,
  Traffic,
} from "../types";

export const SCENARIOS = [
  "connected",
  "connecting",
  "disconnected",
  "error",
  "conflict",
  "daemon-down",
  "dev-tools-down",
  "safe",
  "degraded",
  // Panel scenarios (connected unless said otherwise).
  "happ-hint",
  "notices",
  "manual",
  "empty",
  "latency-busy",
  "dev-tools-on",
  // The portable build: no autostart entry, so no start-at-login switch.
  "portable",
  // App protection (stage 2).
  "protected",
  "pause-confirm",
  "user-paused",
  "paused",
  "paused-kept",
  // Stage 3a: the network cut (OnProblem "block"): the cut popup, and the rows the blocks add.
  "cut",
  "protected-blocks",
  // The same two in the safe (portable) build: nothing is really frozen.
  "protected-safe",
  "paused-safe",
  "protection-only",
  // The same with no protected app running: no address until "Проверить".
  "protection-only-idle",
  "elevated",
  "bypass",
  "giveup",
  // The panel's protection screens: two groups, the tunnel's own exit as suggestions, a trusted network.
  "guarded",
  "guarded-hide",
  "guarded-trusted",
  // The Overview checks and weekly health, the Проверка and Статистика и история screens.
  "health",
  "health-hide",
  "health-empty",
  // The safe build's history: its app actions are marked as only recorded.
  "health-safe",
  "checks-mixed",
  "checks-unknown",
  // A fresh daemon as Go encodes it: settings and protection send every empty list as null.
  "go-nulls",
] as const;
export type Scenario = (typeof SCENARIOS)[number];

export interface FakeCall {
  method: string;
  path: string;
  body?: unknown;
}

declare global {
  interface Window {
    __fakeCalls?: FakeCall[];
    /** What the fake file dialog "picks" (null cancels). */
    __fakePick?: string | null;
    /** The path the fake program dialog "picks" (null cancels). */
    __fakePath?: string | null;
    /** What the fake save dialog "saves" (null cancels). */
    __fakeDiag?: string | null;
    /** A refusal the next PUT protection answers with (then cleared), for the 422 texts. */
    __fakeReject?: ApiError;
    /** Fires a daemon event (daemon:notify, daemon:protection, ...) at the page. */
    __fakeEmit?: (event: string, data: unknown) => void;
  }
}

const PORTS = { Mixed: 10808, Probe: 10809, DevTools: 10810, API: 10811 };
const MIN = 60_000;

const PROFILES: ProfileInfo[] = [
  { id: "p1", name: "Hysteria2-DNS, Амстердам", subscription: "s1", kind: "link", protocol: "hysteria2", routing: "provider", disabled: false },
  { id: "p2", name: "VLESS Reality, Франкфурт", subscription: "s1", kind: "link", protocol: "vless", routing: "provider", disabled: false },
];

function initialSettings(devTools: boolean): Settings {
  return {
    version: 2,
    ports: PORTS,
    activeProfile: "p1",
    devTools,
    logLevel: "info",
    updateOnStart: false,
    localApiPort: 0,
    startAtLogin: false,
    ui: { lang: "", theme: "system" },
    protection: emptyProtection(),
  };
}

function emptyProtection(): ProtectionConfig {
  return { enabled: false, mode: "tunnel", keepFrozen: false, closeAfterSec: 60, groups: [], trusted: [], failover: { enabled: false, profiles: [] } };
}

// The catalog as GET apps lists it: what is installed and running on this made-up computer.
const FAKE_APPS: CatalogApp[] = (
  [
    ["claude", "ai", true, true, false],
    ["claude-code", "ai", true, true, true],
    ["chatgpt", "ai", false, false, false],
    ["codex", "ai", true, false, true],
    ["cursor", "ai", true, false, false],
    ["gemini-cli", "ai", false, false, true],
    ["chrome", "browsers", true, true, false],
    ["edge", "browsers", true, false, false],
    ["firefox", "browsers", false, false, false],
    ["brave", "browsers", false, false, false],
    ["opera", "browsers", false, false, false],
    ["telegram", "messengers", true, true, false],
    ["discord", "messengers", false, false, false],
    ["whatsapp", "messengers", false, false, false],
    ["slack", "work", false, false, false],
    ["zoom", "work", true, false, false],
    ["notion", "work", false, false, false],
  ] as [string, string, boolean, boolean, boolean][]
).map(([id, category, installed, running, terminal]) => {
  const names: Record<string, string> = { claude: "Claude", "claude-code": "Claude Code", chatgpt: "ChatGPT", codex: "Codex", cursor: "Cursor", "gemini-cli": "Gemini CLI", chrome: "Google Chrome", edge: "Microsoft Edge", firefox: "Mozilla Firefox", brave: "Brave", opera: "Opera", telegram: "Telegram", discord: "Discord", whatsapp: "WhatsApp", slack: "Slack", zoom: "Zoom", notion: "Notion" };
  return { id, name: names[id], nameEn: names[id], category, installed, running, terminal };
});

/** The daemon's checks of a PUT protection (internal/protect Validate), as far as the page's tests need. */
function validateProtection(p: ProtectionConfig): ApiError | undefined {
  if (p.onQuit !== undefined && !["close", "keep", "resume"].includes(p.onQuit)) return { code: "bad_request", message: "bad onQuit" };
  if (p.onProblem !== undefined && p.onProblem !== ("" as string) && !["block", "block+freeze", "freeze"].includes(p.onProblem)) return { code: "bad_request", message: "bad onProblem" };
  const ids = new Set(FAKE_APPS.map((a) => a.id));
  for (const g of p.groups) {
    for (const a of g.apps) {
      const set = [a.catalog, a.path, a.exe, a.args].filter((x) => !!x);
      if (set.length !== 1 || (a.catalog && !ids.has(a.catalog)) || (a.exe && /[\\/]/.test(a.exe)) || (a.args && a.args.trim().length < 3)) {
        return { code: "bad_app", message: "bad app" };
      }
    }
    for (const c of g.rule.cidrs) if (!/^([0-9.]+|[0-9a-fA-F:]+)\/\d{1,3}$/.test(c.trim())) return { code: "bad_rule", message: "bad cidr" };
    for (const c of g.rule.countries) if (!/^[A-Za-z]{2}$/.test(c)) return { code: "bad_rule", message: "bad country" };
  }
  return undefined;
}

const TARGETS: DevTarget[] = [
  { name: "pwsh5", path: "C:\\Users\\u\\Documents\\WindowsPowerShell\\Microsoft.PowerShell_profile.ps1", state: "missing", note: "execution policy prevents profiles (Restricted)" },
  { name: "pwsh7", path: "C:\\Users\\u\\Documents\\PowerShell\\Microsoft.PowerShell_profile.ps1", state: "on" },
  { name: "bash", path: "C:\\Users\\u\\.bashrc", state: "on" },
  { name: "claude", path: "C:\\Users\\u\\.claude\\settings.json", state: "on" },
  { name: "vscode", path: "C:\\Users\\u\\AppData\\Roaming\\Code\\User\\settings.json", state: "missing" },
  { name: "codex", path: "C:\\Zatvor\\bin", state: "on", note: "config.toml sets respect_system_proxy = true: Codex then follows the system proxy" },
  { name: "gemini", path: "C:\\Zatvor\\bin", state: "on" },
];

function base(phase: EngineState["phase"], extra: Partial<EngineState> = {}): EngineState {
  return { phase, ports: PORTS, check: { status: "unknown", at: new Date().toISOString() }, safe: false, ...extra };
}

function connected(extra: Partial<EngineState> = {}): EngineState {
  return base("connected", {
    profile: "p1",
    country: "NL",
    since: new Date(Date.now() - (12 * 60 + 40) * MIN - 30_000).toISOString(),
    check: { status: "ok", ipv4: "185.12.40.17", at: new Date().toISOString() },
    ...extra,
  });
}

const GIB = 1024 ** 3;
const PRESETS = {
  zatvor: "Zatvor/0.1.0 (windows)",
  happCompatible: "Zatvor/0.1.0 (windows; happ-compatible)",
  happ: "Happ/4.7.2/Windows/zatvor",
};

function sub1(extra: Partial<SubscriptionInfo> = {}): SubscriptionInfo {
  return {
    id: "s1",
    host: "example.test",
    title: "Мой VPN",
    ua: "",
    sendDevice: true,
    upload: Math.round(8.4 * GIB),
    download: 30 * GIB,
    total: 200 * GIB,
    expire: new Date(Date.now() + 41 * 24 * 3600_000).toISOString(),
    updateIntervalSec: 6 * 3600,
    hwidNotSupported: false,
    hwidLimitReached: false,
    lastGood: new Date(Date.now() - 2 * 3600_000).toISOString(),
    profiles: 2,
    happHint: false,
    manual: false,
    routing: { kind: "provider" },
    hasProviderRouting: true,
    hasHappRouting: false,
    supportUrl: "https://support.example.test/chat?from=zatvor",
    ...extra,
  };
}

const MANUAL_SUB: SubscriptionInfo = {
  id: "manual",
  host: "",
  title: "",
  ua: "",
  sendDevice: true,
  upload: 0,
  download: 0,
  total: 0,
  updateIntervalSec: 0,
  hwidNotSupported: false,
  hwidLimitReached: false,
  profiles: 1,
  happHint: false,
  manual: true,
  routing: { kind: "preset", preset: "all-proxy" },
  hasProviderRouting: false,
  hasHappRouting: false,
};

const MANUAL_PROFILE: ProfileInfo = {
  id: "m1",
  name: "Мой сервер, Хельсинки",
  subscription: "manual",
  kind: "link",
  protocol: "trojan",
  routing: "preset",
  disabled: false,
};

const TRAFFIC: Traffic = { up: 410 * 1024, down: Math.round(3.2 * 1024 * 1024), upTotal: 90_000_000, downTotal: 1_200_000_000 };

const MIN_MS = MIN;
const iso = (offsetMs: number) => new Date(Date.now() + offsetMs).toISOString();
const ck = (status: CheckView["status"], extra: Partial<CheckView> = {}): CheckView => ({ status, at: iso(-30_000), gen: 1, ...extra });

const app = (id: string, name: string, status: AppView["status"], procs: number, extra: Partial<AppView> = {}): AppView => ({ id, name, status, procs, ...extra });

function group(id: string, name: string, apps: AppView[], extra: Partial<GroupView> = {}): GroupView {
  return { id, name, state: "ok", since: iso(-5 * MIN), reason: "", apps, ...extra };
}

function protectionView(groups: GroupView[], extra: Partial<ProtectionView> = {}): ProtectionView {
  return {
    enabled: true,
    mode: "tunnel",
    groups,
    checks: {
      tunnel: ck("ok", { value: "185.12.40.17", country: "NL" }),
      ipv6: ck("none"),
      route: [],
      dns: ck("ok", { country: "NL" }),
      dnsConfig: ck("ok"),
      timeZone: ck("ok"),
    },
    suggestions: [],
    trusted: false,
    canUndo: false,
    warnings: [],
    ...extra,
  };
}

const TUNNEL_RULE: ProtectionRule = { tunnelOnly: true, countries: [], cidrs: [] };
const CLAUDE_APPS = (extra: Partial<AppView> = {}): AppView[] => [
  app("claude", "Claude", "running", 1, extra),
  app("claude-code", "Claude Code", "running", 3),
  app("codex", "Codex", "not_running", 0),
  app("cursor", "Cursor", "not_running", 0),
];

const SUGGESTIONS: Suggestion[] = [
  { kind: "country", value: "DE" },
  { kind: "ipv4", value: "91.64.1.18" },
  { kind: "ipv6", value: "2a01:4f8:c17:8::1" },
];

interface Script {
  state: EngineState;
  hideIP?: boolean;
  stats?: Stats;
  history?: HistoryEvent[];
  trusted?: { mac: string; name: string }[];
  /** The gateway MAC GET networks answers with. */
  gateway?: string;
  protection?: ProtectionView;
  rules?: ProtectionRule[];
  /** The service status GET helper answers with; by default the safe build has none and the live one works. */
  helper?: HelperStatus;
  devTools: boolean;
  down?: boolean;
  traffic?: boolean;
  subs?: SubscriptionInfo[];
  profiles?: ProfileInfo[];
  latencyBusy?: boolean;
}

const ZERO_STATS: Stats = { drops: 0, dropsPrevWeek: 0, avgPauseMs: 0, closed: 0, byHour: Array.from({ length: 24 }, () => 0) };

/** The mockup's week: four drops (nine the week before), mostly 8 to 10 in the morning. */
const WEEK: Stats = { drops: 4, dropsPrevWeek: 9, avgPauseMs: 6000, closed: 0, byHour: ZERO_STATS.byHour.map((_, h) => ({ 8: 2, 9: 1, 18: 1 })[h] ?? 0) };

const EVENTS = (): HistoryEvent[] => [
  { at: iso(-26 * 3600_000), kind: "tunnel_down" },
  { at: iso(-26 * 3600_000 + 1000), kind: "frozen", group: "Claude", apps: ["Claude", "Claude Code"], reason: "tunnel_down" },
  { at: iso(-26 * 3600_000 + 6000), kind: "tunnel_up", durMs: 6000 },
  { at: iso(-26 * 3600_000 + 7000), kind: "resumed", group: "g1" },
  { at: iso(-5 * 3600_000), kind: "leak", group: "Claude", apps: ["Codex"], reason: "bypass" },
  { at: iso(-3 * 3600_000), kind: "tunnel_down" },
  { at: iso(-3 * 3600_000 + 1000), kind: "frozen", group: "Claude", apps: ["Claude"], reason: "tunnel_down" },
  { at: iso(-3 * 3600_000 + 61_000), kind: "closed", group: "Claude", apps: ["Claude"], reason: "closed_timeout" },
  { at: iso(-2 * 3600_000), kind: "failover", reason: "tunnel_down", exit: "NL" },
];

/** The checks as the mockup shows them: all fine but the time zone. */
function healthChecks(): ProtectionView["checks"] {
  const route = (host: string): ProtectionView["checks"]["route"][number] => ({ host, path: "proxy", status: "ok", ip: "185.12.40.17", country: "NL", at: iso(-40_000), gen: 1 });
  return {
    tunnel: ck("ok", { value: "185.12.40.17", country: "NL", agree: 3, total: 3 }),
    ipv6: ck("none"),
    route: [route("claude.ai"), route("chatgpt.com")],
    dns: ck("ok", { country: "NL" }),
    dnsConfig: ck("ok"),
    timeZone: ck("ok", { value: "Europe/Moscow" }),
  };
}

function healthScript(s: "health" | "health-hide" | "health-empty" | "health-safe" | "checks-mixed" | "checks-unknown"): Script {
  let checks = healthChecks();
  let warnings: string[] = [];
  const empty: CheckView = { status: "", at: "0001-01-01T00:00:00Z", gen: 0 };
  if (s === "checks-mixed") {
    checks = {
      ...checks,
      route: [{ ...checks.route[0], status: "bad", ip: "91.64.1.18", country: "DE" }, checks.route[1]],
      ipv6: ck("unknown"),
      dns: ck("ok", { value: "8.8.8.8", country: "US" }),
    };
    warnings = ["dns_resolver"];
  }
  if (s === "checks-unknown") checks = { tunnel: empty, ipv6: empty, route: [], dns: empty, dnsConfig: empty, timeZone: empty };
  return {
    state: connected(s === "checks-unknown" ? { check: { status: "unknown", at: "0001-01-01T00:00:00Z" } } : {}),
    devTools: false,
    traffic: true,
    protection: protectionView([group("g1", "Claude", CLAUDE_APPS())], { checks, warnings, suggestions: SUGGESTIONS }),
    rules: [{ tunnelOnly: true, countries: ["NL"], cidrs: ["185.12.40.17/32"] }],
    hideIP: s === "health-hide",
    trusted: [{ mac: "3c:84:6a:5e:10:f2", name: "Домашняя сеть" }],
    gateway: "3c:84:6a:5e:10:f2",
    stats: s === "health-empty" ? ZERO_STATS : WEEK,
    history: s === "health-empty" ? [] : s === "health-safe" ? EVENTS().map((e) => (["frozen", "resumed", "closed"].includes(e.kind) ? { ...e, safe: true } : e)) : EVENTS(),
  };
}

function script(s: Scenario): Script {
  const proxyConflict: ApiError = {
    code: "proxy_conflict",
    message: "another proxy is set",
    conflict: { conn: "", pac: true },
  };
  switch (s) {
    case "connected":
      return { state: connected(), devTools: false, traffic: true };
    case "safe":
      return { state: connected({ safe: true }), devTools: false, traffic: true };
    case "degraded":
      return { state: base("degraded", { profile: "p1" }), devTools: false };
    case "connecting":
      return { state: base("connecting", { profile: "p1" }), devTools: false };
    case "disconnected":
      return { state: base("disconnected"), devTools: false };
    case "error":
      return { state: base("failed", { profile: "p1", error: { code: "device_limit", message: "limit" } }), devTools: false };
    case "conflict":
      return { state: base("failed", { profile: "p1", error: proxyConflict }), devTools: false };
    case "happ-hint":
      return { state: connected(), devTools: false, traffic: true, subs: [sub1({ happHint: true })] };
    case "notices":
      return {
        state: connected(),
        devTools: false,
        traffic: true,
        subs: [sub1({ hwidLimitReached: true, announce: "Профилактика сервера в ночь на пятницу." })],
      };
    case "manual":
      return {
        state: connected(),
        devTools: false,
        traffic: true,
        subs: [sub1(), MANUAL_SUB],
        profiles: [...PROFILES, MANUAL_PROFILE],
      };
    case "empty":
      return { state: base("disconnected"), devTools: false, subs: [], profiles: [] };
    case "latency-busy":
      return { state: connected(), devTools: false, traffic: true, latencyBusy: true };
    case "dev-tools-on":
      return { state: connected(), devTools: true, traffic: true, subs: [sub1({ hasHappRouting: true })] };
    case "portable":
      return { state: connected(), devTools: false, traffic: true };
    case "go-nulls":
      return { state: connected({ safe: true }), devTools: false, traffic: true, protection: protectionView([], { enabled: false }) };
    case "protected":
    case "protected-safe":
    case "pause-confirm":
      return {
        state: connected({ safe: s === "protected-safe" }),
        devTools: false,
        traffic: true,
        protection: protectionView([group("g1", "Claude", CLAUDE_APPS())]),
        rules: [TUNNEL_RULE],
      };
    case "user-paused":
      return {
        state: connected(),
        devTools: false,
        traffic: true,
        protection: protectionView([group("g1", "Claude", CLAUDE_APPS(), { state: "paused", reason: "user_pause" })], { pausedUntil: iso(15 * MIN) }),
        rules: [TUNNEL_RULE],
      };
    case "paused":
    case "paused-safe":
    case "paused-kept": {
      const kept = s === "paused-kept";
      const g = group(
        "g1",
        "Claude",
        [app("claude", "Claude", "frozen", 1), app("claude-code", "Claude Code", "frozen", 3), app("codex", "Codex", "not_running", 0)],
        { state: "suspect", since: iso(-18_000), closeAt: kept ? undefined : iso(42_000), reason: "tunnel_down", kept },
      );
      return {
        state: base("degraded", { profile: "p1", safe: s === "paused-safe" }),
        devTools: false,
        protection: protectionView([g], { checks: { ...protectionView([]).checks, tunnel: ck("bad") } }),
        rules: [TUNNEL_RULE],
      };
    }
    case "cut": {
      const g = group(
        "g1",
        "Claude",
        [app("claude", "Claude", "cut", 1), app("claude-code", "Claude Code", "cut", 3), app("codex", "Codex", "not_running", 0)],
        { state: "suspect", since: iso(-18_000), reason: "tunnel_down", isolation: "cut", level: "cut" },
      );
      return {
        state: base("degraded", { profile: "p1" }),
        devTools: false,
        protection: protectionView([g], { checks: { ...protectionView([]).checks, tunnel: ck("bad") } }),
        rules: [TUNNEL_RULE],
      };
    }
    case "protected-blocks":
      return {
        state: connected(),
        devTools: false,
        traffic: true,
        protection: protectionView([
          group(
            "g1",
            "Claude",
            [
              app("claude", "Claude", "proxy_only", 1),
              app("codex", "Codex", "needs_devtools", 1),
              app("cursor", "Cursor", "not_blockable_args", 2),
              app("claude-code", "Claude Code", "close_pending", 1),
            ],
            { level: "proxy-only" },
          ),
        ]),
        rules: [TUNNEL_RULE],
      };
    case "protection-only": {
      const apps = [app("claude", "Claude", "running", 1), app("chatgpt", "ChatGPT", "running", 1), app("codex-term", "Codex в терминале", "bypass", 1)];
      const base_ = protectionView([group("g1", "Claude и ChatGPT", apps)], { mode: "protection-only" });
      return {
        state: base("disconnected"),
        devTools: false,
        protection: {
          ...base_,
          checks: {
            ...base_.checks,
            tunnel: ck("ok", { value: "91.64.1.18", country: "DE" }),
            route: [{ host: "claude.ai", path: "proxy", status: "ok", ip: "91.64.1.18", country: "DE", at: iso(-40_000), gen: 1 }],
          },
        },
        rules: [{ tunnelOnly: false, countries: ["DE", "NL"], cidrs: [] }],
      };
    }
    case "protection-only-idle": {
      const apps = [app("claude", "Claude", "not_running", 0), app("chatgpt", "ChatGPT", "not_running", 0)];
      const base_ = protectionView([group("g1", "Claude и ChatGPT", apps, { state: "idle" })], { mode: "protection-only" });
      return {
        state: base("disconnected"),
        devTools: false,
        protection: { ...base_, checks: { ...base_.checks, tunnel: { status: "", at: "0001-01-01T00:00:00Z", gen: 0 } } },
        rules: [{ tunnelOnly: false, countries: ["NL"], cidrs: [] }],
      };
    }
    case "elevated":
      return {
        state: connected(),
        devTools: false,
        traffic: true,
        protection: protectionView([group("g1", "Claude", [app("claude", "Claude", "elevated", 1), ...CLAUDE_APPS().slice(1)])]),
        rules: [TUNNEL_RULE],
      };
    case "bypass":
      return {
        state: connected(),
        devTools: false,
        traffic: true,
        protection: protectionView([group("g1", "Claude", [app("claude", "Claude", "running", 1), app("codex", "Codex", "bypass", 1, { bypass: true })])]),
        rules: [TUNNEL_RULE],
      };
    case "giveup":
      return {
        state: connected(),
        devTools: false,
        traffic: true,
        protection: protectionView([group("g1", "Claude", CLAUDE_APPS())], {
          warnings: ["giveup", "adopt_pending", "dns_resolver"],
          giveUp: { at: iso(-10 * MIN), apps: 4 },
        }),
        rules: [TUNNEL_RULE],
      };
    case "guarded":
    case "guarded-hide":
    case "guarded-trusted":
      return {
        state: connected(),
        devTools: false,
        traffic: true,
        protection: protectionView(
          [
            group("g1", "Claude", [app("claude", "Claude", "running", 1), app("claude-code", "Claude Code", "running", 3), app("codex", "Codex", "not_running", 0)]),
            group("g2", "Браузер для работы", [app("chrome", "Google Chrome", "running", 6)]),
          ],
          {
            suggestions: SUGGESTIONS,
            warnings: s === "guarded-trusted" ? ["trusted_proxy_mode"] : [],
            trusted: s === "guarded-trusted",
          },
        ),
        rules: [
          { tunnelOnly: true, countries: ["NL"], cidrs: ["185.12.40.17/32"] },
          { tunnelOnly: true, countries: [], cidrs: [] },
        ],
        hideIP: s === "guarded-hide",
        trusted: s === "guarded-trusted" ? [{ mac: "3c:84:6a:5e:10:f2", name: "Домашняя сеть" }] : [{ mac: "a4:2b:b0:11:22:33", name: "Работа" }],
        gateway: "3c:84:6a:5e:10:f2",
      };
    case "health":
    case "health-hide":
    case "health-empty":
    case "health-safe":
    case "checks-mixed":
    case "checks-unknown":
      return healthScript(s);
    case "dev-tools-down":
      return { state: base("disconnected"), devTools: true };
    case "daemon-down":
      return { state: base("disconnected"), devTools: false, down: true };
  }
}

export function fakeBridge(name: string): Bridge {
  const sc = (SCENARIOS as readonly string[]).includes(name) ? (name as Scenario) : "connected";
  const sp = script(sc);
  let state = sp.state;
  let prot = sp.protection;
  // Settings survive a reload of the fake page (a test of "survives restart"), per browser context.
  const KEY = "zatvor.fake.settings";
  let cfg = initialSettings(sp.devTools);
  if (prot && sp.rules) {
    cfg = {
      ...cfg,
      protection: {
        enabled: true,
        mode: prot.mode,
        keepFrozen: false,
        closeAfterSec: 60,
        groups: prot.groups.map((g, i) => ({ id: g.id, name: g.name, apps: g.apps.map((a): AppRef => ({ catalog: a.id })), rule: sp.rules![Math.min(i, sp.rules!.length - 1)] })),
        trusted: sp.trusted ?? [],
        failover: { enabled: false, profiles: [] },
      },
    };
  }
  if (sp.hideIP) cfg = { ...cfg, ui: { ...cfg.ui, hideIP: true } };
  try {
    const saved = sessionStorage.getItem(KEY);
    if (saved) cfg = { ...cfg, ...(JSON.parse(saved) as Partial<Settings>), devTools: sp.devTools };
  } catch {
    // no storage: the fake starts from its defaults
  }
  let down = !!sp.down;
  let subs = (sp.subs ?? [sub1()]).map((x) => ({ ...x }));
  let profiles = (sp.profiles ?? PROFILES).map((x) => ({ ...x }));
  let nextSub = 2;
  const wait = (ms: number) => new Promise((r) => setTimeout(r, ms));
  const listeners = new Map<string, Set<(d: unknown) => void>>();
  const calls: FakeCall[] = (window.__fakeCalls = []);

  const emit = (event: string, data: unknown) => listeners.get(event)?.forEach((cb) => cb(data));
  window.__fakeEmit = emit;
  // The settings live in the (fake) daemon, so pages of one browser context
  // share them; like the real core, a saved change is announced to every
  // window, the one that made it included.
  let channel: BroadcastChannel | undefined;
  try {
    channel = new BroadcastChannel("zatvor.fake.core");
    channel.onmessage = (m: MessageEvent<Settings>) => {
      cfg = m.data;
      emit("ui:settings", cfg);
    };
  } catch {
    // no BroadcastChannel: a single page still works
  }
  const announceSettings = () => {
    channel?.postMessage(cfg);
    emit("ui:settings", { ...cfg });
  };
  const setState = (s: EngineState) => {
    state = s;
    emit("daemon:state", s);
    return s;
  };
  const setProt = (v: ProtectionView) => {
    prot = v;
    emit("daemon:protection", v);
    return v;
  };
  let previous: ProtectionConfig | undefined;
  const saveCfg = () => {
    try {
      sessionStorage.setItem(KEY, JSON.stringify(cfg));
    } catch {
      // see above
    }
  };
  // The daemon's view of a configuration: its groups with their apps, the rest as it was.
  const viewOf = (p: ProtectionConfig): ProtectionView => {
    const cur = prot ?? protectionView([]);
    const groups = p.groups.map((g): GroupView => {
      const old = cur.groups.find((x) => x.id === g.id);
      const apps = g.apps.map((a): AppView => {
        const c = a.catalog ? FAKE_APPS.find((x) => x.id === a.catalog) : undefined;
        const running = !!c?.running;
        return { id: a.catalog ?? a.path ?? a.exe ?? a.args ?? "", name: c?.name ?? a.path ?? a.exe ?? a.args ?? "", status: running ? "running" : "not_running", procs: running ? 1 : 0 };
      });
      return { ...(old ?? group(g.id, g.name, [])), name: g.name, apps, state: p.enabled ? (old?.state ?? "checking") : "off" };
    });
    return { ...cur, enabled: p.enabled, mode: p.mode, groups, trusted: p.trusted.some((t) => t.mac === (sp.gateway ?? "")) };
  };
  const unreachable = (): ApiError => ({ code: "daemon_unreachable", message: "no daemon" });

  const bridge: Bridge = {
    async get<T>(path: string) {
      calls.push({ method: "GET", path });
      if (down) throw unreachable();
      if (path === "history" || path.startsWith("history?since=")) return { events: sp.history ?? [] } as T;
      switch (path) {
        case "status":
          return state as T;
        case "profiles":
          return { profiles } as T;
        case "subscriptions":
          return { subscriptions: subs } as T;
        case "settings":
          return { ...cfg } as T;
        case "devtools":
          return { on: cfg.devTools, targets: cfg.devTools ? TARGETS : [] } as T;
        case "helper":
          return (sp.helper ?? (sp.state.safe ? { state: "absent", reason: "safe_mode", since: iso(-MIN) } : { state: "ok", version: "0.1.0", since: iso(-MIN) })) as T;
        case "protection":
          if (!prot) throw { code: "not_found", message: "no protection" } satisfies ApiError;
          return prot as T;
        case "apps":
          return { apps: FAKE_APPS } as T;
        case "stats":
          return (sp.stats ?? ZERO_STATS) as T;
        case "networks":
          return { gatewayMAC: sp.gateway ?? "", trusted: !!prot?.trusted } as T;
        case "info":
          return { version: "0.1.0", os: "windows", xrayVersion: "26.11.9", uaPresets: PRESETS } as T;
      }
      throw { code: "bad_request", message: "unknown path" } satisfies ApiError;
    },
    async send<T>(method: string, path: string, body?: unknown) {
      calls.push({ method, path, body });
      if (down) throw unreachable();
      switch (path) {
        case "connect": {
          const id = (body as { profile: string }).profile;
          await wait(100);
          if (id.startsWith("bad")) {
            setState(base("failed", { profile: id, error: { code: "xray_start_failed", message: "xray did not start" } }));
            throw { code: "xray_start_failed", message: "xray did not start" } satisfies ApiError;
          }
          return setState(connected({ profile: id })) as T;
        }
        case "disconnect":
          return setState(base("disconnected")) as T;
        case "proxy/resolve-conflict": {
          const force = (body as { force: boolean }).force;
          return setState(
            connected(force ? {} : { warnings: [{ code: "proxy_kept_foreign", message: "kept the foreign proxy" }] }),
          ) as T;
        }
        case "devtools": {
          const on = (body as { on: boolean }).on;
          cfg = { ...cfg, devTools: on };
          announceSettings();
          return { targets: on ? TARGETS : [] } as T;
        }
        case "check": {
          const check = { status: "ok" as const, ipv4: "185.12.40.17", at: new Date().toISOString() };
          if (prot?.enabled && prot.mode === "protection-only") {
            // The system path, not our tunnel (protect.CheckAddress).
            await wait(150);
            setProt({ ...prot, checks: { ...prot.checks, tunnel: ck("ok", { value: check.ipv4, country: "NL", at: check.at }) } });
            return { ...check, gen: 1 } as T;
          }
          setState({ ...state, check });
          return { ...check, gen: 1 } as T;
        }
        case "import": {
          await wait(150);
          const text = (body as { text: string }).text;
          if (text.includes("garbage")) throw { code: "unrecognized", message: "not a subscription" } satisfies ApiError;
          if (text.includes("devicelimit")) throw { code: "device_limit", message: "limit" } satisfies ApiError;
          if (text.includes("encrypted")) throw { code: "encrypted_not_supported", message: "encrypted" } satisfies ApiError;
          const target = (body as { subscription?: string }).subscription;
          if (text.startsWith("happ://") && target) {
            const cur = subs.find((x) => x.id === target);
            if (!cur) throw { code: "not_found", message: "no such subscription" } satisfies ApiError;
            const next = { ...cur, hasHappRouting: true };
            subs = subs.map((x) => (x.id === target ? next : x));
            return { kind: "happ-routing", subscription: next, diff: { added: [], removed: [], changed: [], warnings: [] } } satisfies ImportResult as T;
          }
          const sub = sub1({ id: `s${nextSub++}`, host: "new.example.test", title: "Новая подписка", profiles: 1, happHint: false, hasProviderRouting: false });
          subs = [...subs, sub];
          const count = text.includes("several") ? 2 : 1;
          profiles = [
            ...profiles,
            ...Array.from({ length: count }, (_, i) => ({
              ...PROFILES[0],
              id: `${text.includes("connectfail") ? "bad" : "n"}${sub.id}-${i}`,
              name: i === 0 ? "Новый сервер" : "Второй сервер",
              subscription: sub.id,
            })),
          ];
          const diff: Diff = { added: ["Новый сервер"], removed: [], changed: [], warnings: [] };
          return { kind: "subscription", subscription: sub, diff } satisfies ImportResult as T;
        }
        case "latency": {
          await wait(50);
          if (sp.latencyBusy) throw { code: "busy", message: "a test is running" } satisfies ApiError;
          const results: LatencyResult[] = profiles.map((p, i) =>
            i === 1 ? { id: p.id, code: "latency_timeout" } : { id: p.id, ms: 84 + i * 40 },
          );
          return { results } as T;
        }
        case "protection/pause": {
          const minutes = (body as { minutes: number }).minutes;
          if (!prot || (minutes !== 15 && minutes !== 60)) throw { code: "bad_request", message: "minutes must be 15 or 60" } satisfies ApiError;
          return setProt({ ...prot, pausedUntil: iso(minutes * MIN_MS), groups: prot.groups.map((g) => ({ ...g, state: "paused" as const, reason: "user_pause" })) }) as T;
        }
        case "protection/resume": {
          if (!prot) throw { code: "not_found", message: "no protection" } satisfies ApiError;
          const { pausedUntil: _gone, ...rest } = prot;
          return setProt({ ...rest, groups: rest.groups.map((g) => ({ ...g, state: "checking" as const, reason: "" })) }) as T;
        }
        case "protection/close": {
          if (!prot) throw { code: "not_found", message: "no protection" } satisfies ApiError;
          return setProt({
            ...prot,
            groups: prot.groups.map((g) =>
              g.state === "suspect"
                ? {
                    ...g,
                    state: "closed" as const,
                    closeAt: undefined,
                    reason: "closed_by_user",
                    isolation: "" as const,
                    apps: g.apps.map((a) => (a.status === "frozen" || a.status === "cut" ? { ...a, status: "closed" as const, procs: 0 } : a)),
                  }
                : g,
            ),
          }) as T;
        }
        case "protection/keep": {
          const id = (body as { group: string }).group;
          if (!prot || !prot.groups.some((g) => g.id === id)) throw { code: "not_found", message: "no such protection group" } satisfies ApiError;
          return setProt({ ...prot, groups: prot.groups.map((g) => (g.id === id ? { ...g, kept: true, closeAt: undefined } : g)) }) as T;
        }
        case "protection/undo": {
          if (!previous) throw { code: "nothing_to_undo", message: "nothing to undo" } satisfies ApiError;
          cfg = { ...cfg, protection: previous };
          previous = undefined;
          return setProt({ ...viewOf(cfg.protection!), canUndo: false }) as T;
        }
        case "protection": {
          if (method !== "PUT") break;
          const next = body as ProtectionConfig;
          const bad = window.__fakeReject ?? validateProtection(next);
          window.__fakeReject = undefined;
          if (bad) throw bad;
          previous = cfg.protection;
          cfg = { ...cfg, protection: next };
          saveCfg();
          announceSettings();
          return setProt({ ...viewOf(next), canUndo: true }) as T;
        }
        case "settings":
          cfg = { ...(body as Settings) };
          try {
            sessionStorage.setItem(KEY, JSON.stringify(cfg));
          } catch {
            // see above
          }
          announceSettings();
          return { ...cfg } as T;
      }
      const m = /^subscriptions\/([^/]+)(\/update)?$/.exec(path);
      if (m) {
        const id = decodeURIComponent(m[1]);
        const cur = subs.find((x) => x.id === id);
        if (!cur) throw { code: "not_found", message: "no such subscription" } satisfies ApiError;
        if (method === "DELETE") {
          subs = subs.filter((x) => x.id !== id);
          profiles = profiles.filter((p) => p.subscription !== id);
          return { ok: true } as T;
        }
        if (method === "PATCH") {
          const patch = body as { ua?: string; sendDevice?: boolean; routing?: { kind: "provider" | "preset" | "happ"; preset?: string } };
          const next = { ...cur };
          if (patch.routing) {
            if (patch.routing.kind === "provider" && !cur.hasProviderRouting) throw { code: "no_provider_routing", message: "none" } satisfies ApiError;
            if (patch.routing.kind === "happ" && !cur.hasHappRouting) throw { code: "no_happ_routing", message: "none" } satisfies ApiError;
            next.routing = patch.routing;
          }
          if (patch.ua !== undefined) next.ua = patch.ua;
          if (patch.sendDevice !== undefined) next.sendDevice = patch.sendDevice;
          subs = subs.map((x) => (x.id === id ? next : x));
          return { subscription: next } as T;
        }
        if (m[2]) {
          await wait(150);
          subs = subs.map((x) => (x.id === id ? { ...x, happHint: false, lastGood: new Date().toISOString() } : x));
          const diff: Diff = {
            added: ["Новый сервер"],
            removed: ["Старый сервер"],
            changed: ["Hysteria2-DNS, Амстердам"],
            warnings: ["plain_http", "profile_kept_old: VLESS Reality, Франкфурт"],
          };
          return { diff } as T;
        }
      }
      throw { code: "bad_request", message: "unknown path" } satisfies ApiError;
    },
    async on(event, cb): Promise<Unlisten> {
      let set = listeners.get(event);
      if (!set) listeners.set(event, (set = new Set()));
      set.add(cb);
      if (event === "daemon:traffic" && sp.traffic) setTimeout(() => cb(TRAFFIC), 0);
      return () => set.delete(cb);
    },
    async startDaemon() {
      calls.push({ method: "CMD", path: "start_daemon" });
      down = false;
      state = base("disconnected");
      emit("daemon:up", {});
      return state;
    },
    async autostartSupported() {
      return sc !== "portable";
    },
    async openPanel() {
      calls.push({ method: "CMD", path: "open_panel" });
    },
    async hidePopup() {},
    async openUrl(url) {
      calls.push({ method: "CMD", path: "open_url", body: { url } });
    },
    async quit() {
      calls.push({ method: "CMD", path: "quit" });
    },
    async pickPath() {
      calls.push({ method: "CMD", path: "pick_path" });
      return window.__fakePath ?? null;
    },
    async pickFile() {
      calls.push({ method: "CMD", path: "pick_file" });
      return window.__fakePick ?? null;
    },
    async saveDiag() {
      calls.push({ method: "CMD", path: "save_diag" });
      return window.__fakeDiag === undefined ? "C:\\Users\\u\\zatvor-diagnostics.zip" : window.__fakeDiag;
    },
  };
  if (sc !== "go-nulls") return bridge;
  // Settings and protection come back the way a Go nil slice reaches JSON: null.
  const goShaped = (path: string) => path === "settings" || path === "protection" || path.startsWith("protection/");
  return {
    ...bridge,
    get: async <T>(path: string) => {
      const v = await bridge.get<T>(path);
      return (goShaped(path) ? goNulls(v) : v) as T;
    },
    send: async <T>(method: Parameters<Bridge["send"]>[0], path: string, body?: unknown) => {
      const v = await bridge.send<T>(method, path, body);
      return (goShaped(path) ? goNulls(v) : v) as T;
    },
  };
}

/** Every empty array in v as null, the way encoding/json writes a nil slice. */
function goNulls(v: unknown): unknown {
  if (Array.isArray(v)) return v.length === 0 ? null : v.map(goNulls);
  if (v && typeof v === "object") return Object.fromEntries(Object.entries(v).map(([k, x]) => [k, goNulls(x)]));
  return v;
}
