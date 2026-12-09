// Shapes of the local API (internal/api, internal/engine) that the page reads.

export type Phase = "disconnected" | "connecting" | "connected" | "degraded" | "failed";

export interface Conflict {
  conn: string;
  pac: boolean;
}

export interface ApiError {
  code: string;
  message: string;
  conflict?: Conflict;
}

export interface CheckResult {
  status: "unknown" | "ok" | "bad";
  ipv4?: string;
  ipv6?: string;
  at: string;
}

export interface EngineState {
  phase: Phase;
  profile?: string;
  ports: { Mixed: number; Probe: number; DevTools: number; API: number };
  check: CheckResult;
  country?: string;
  since?: string;
  error?: ApiError;
  warnings?: ApiError[];
  geoBootstrap?: boolean;
  netGen?: number;
  safe: boolean;
}

export interface ProfileInfo {
  id: string;
  name: string;
  subscription: string;
  kind: "link" | "json";
  protocol?: string;
  routing: string;
  disabled: boolean;
}

/** The User-Agent strings of the three presets, as the daemon would send them. */
export interface UaPresets {
  zatvor: string;
  happCompatible: string;
  happ: string;
}

/** GET info: what the page cannot know itself. */
export interface Info {
  version: string;
  os: string;
  /** "" when the daemon could not tell. */
  xrayVersion: string;
  uaPresets: UaPresets;
}

export interface RoutingInfo {
  kind: "provider" | "preset" | "happ";
  preset?: string;
}

export interface SubscriptionInfo {
  id: string;
  host: string;
  title: string;
  /** "" is the default Zatvor UA. */
  ua: string;
  sendDevice: boolean;
  upload: number;
  download: number;
  /** 0 is unlimited. */
  total: number;
  expire?: string;
  updateIntervalSec: number;
  announce?: string;
  hwidNotSupported: boolean;
  hwidLimitReached: boolean;
  lastGood?: string;
  profiles: number;
  happHint: boolean;
  manual: boolean;
  routing: RoutingInfo;
  /** The provider sent routing rules ("Как прислал провайдер" exists). */
  hasProviderRouting: boolean;
  /** The user imported a Happ routing profile for it. */
  hasHappRouting: boolean;
  supportUrl?: string;
}

export interface Diff {
  added: string[];
  removed: string[];
  changed: string[];
  /** Short codes, "code: name" for a server. */
  warnings: string[];
}

export interface ImportResult {
  kind: string;
  subscription: SubscriptionInfo;
  diff: Diff;
}

export interface LatencyResult {
  id: string;
  ms?: number;
  code?: string;
}

export interface Settings {
  version: number;
  ports: { Mixed: number; Probe: number; DevTools: number; API: number };
  activeProfile: string;
  devTools: boolean;
  logLevel: string;
  updateOnStart: boolean;
  localApiPort: number;
  startAtLogin: boolean;
  ui: { lang: "" | "ru" | "en"; theme: "system" | "light" | "dark"; hideIP?: boolean };
  /** The protection configuration (the popup reads the groups' rules from it). */
  protection?: ProtectionConfig;
}

/** One group's allow rule (internal/settings Rule). */
export interface ProtectionRule {
  tunnelOnly: boolean;
  countries: string[];
  cidrs: string[];
}

/** One app of a group (internal/settings AppRef): exactly one field is set. */
export interface AppRef {
  catalog?: string;
  path?: string;
  exe?: string;
  args?: string;
}

export interface GroupConfig {
  id: string;
  name: string;
  apps: AppRef[];
  rule: ProtectionRule;
}

/** A network (by gateway MAC) where protection stands down. */
export interface TrustedNet {
  mac: string;
  name: string;
}

/** The whole protection configuration (internal/settings Protection): PUT protection writes all of it. */
export interface ProtectionConfig {
  enabled: boolean;
  mode: "tunnel" | "protection-only";
  keepFrozen: boolean;
  /** What quitting Zatvor does with apps that are paused: "close" (default), "keep" or "resume". */
  onQuit?: OnQuit;
  /** What a failed check does while the service works; "" reads as "block". */
  onProblem?: OnProblem;
  closeAfterSec: number;
  groups: GroupConfig[];
  trusted: TrustedNet[];
  failover: { enabled: boolean; profiles: string[] };
}

export type OnQuit = "close" | "keep" | "resume";

export type OnProblem = "block" | "block+freeze" | "freeze";

/** GET /v1/helper and the "helper" event (internal/sysapi HelperStatus): the privileged service as zatvord sees it. */
export interface HelperStatus {
  state: "ok" | "absent" | "stopped" | "version" | "error";
  version?: string;
  since?: string;
  /** A stable code (helper.reason.<code>): safe_mode, untrusted_server, ... */
  reason?: string;
}

/** A catalog app of GET apps. */
export interface CatalogApp {
  id: string;
  name: string;
  nameEn: string;
  category: string;
  installed: boolean;
  running: boolean;
  /** A command-line tool that follows the proxy environment. */
  terminal: boolean;
}

/** GET networks. */
export interface NetworksInfo {
  /** "" when unknown. */
  gatewayMAC: string;
  trusted: boolean;
}

/** A value the daemon offers to add to a rule (the tunnel's own exit). */
export interface Suggestion {
  kind: "country" | "ipv4" | "ipv6";
  value: string;
}

export interface Traffic {
  up: number;
  down: number;
  upTotal: number;
  downTotal: number;
}

/** The daemon's "notify" event (internal/history Notice): a notification to show. */
export interface Notice {
  kind: "blink" | "paused" | "freeze_failed" | "closed" | "leak" | "failover";
  /** Quiet: no sound and no focus steal. */
  quiet: boolean;
  text: { ru: string; en: string };
}

/** One dev-tool target as POST devtools reports it. */
export interface DevTarget {
  name: string;
  path: string;
  state: "on" | "off" | "conflict" | "missing";
  /** English developer text; the page does not show it, only looks for respect_system_proxy. */
  note?: string;
}

/** An app's status in a group (internal/protect AppView.Status). */
export type AppStatus =
  | "running"
  | "not_running"
  | "frozen"
  | "closed"
  | "elevated"
  | "bypass"
  | "freeze_failed"
  | "cut"
  | "proxy_only"
  | "needs_devtools"
  | "not_blockable_args"
  | "close_pending";

export interface AppView {
  id: string;
  name: string;
  status: AppStatus;
  procs: number;
  /** One of its processes has a connection around the proxy; shown with any status. */
  bypass?: boolean;
}

/** The group automaton's state (internal/protect/fsm). */
export type GroupState = "idle" | "checking" | "ok" | "suspect" | "paused" | "closed" | "off";

export interface GroupView {
  id: string;
  name: string;
  state: GroupState;
  since: string;
  /** The end of the close timer; absent while the group is not frozen or is kept. */
  closeAt?: string;
  /** A stable reason code (protect.reason.<code>). */
  reason: string;
  kept?: boolean;
  /** How the group is held now: its network cut through the service, frozen, both, or neither (""/absent). */
  isolation?: "cut" | "frozen" | "cut+frozen" | "";
  /** The block the service confirmed: "none", "proxy-only" or "cut". */
  level?: "" | "none" | "proxy-only" | "cut";
  /** Why the network could not be cut, so the group was frozen instead. */
  cutError?: "helper_unavailable" | "helper_timeout" | "helper_failed" | "";
  /** A polite close is waiting for the apps to exit. */
  closing?: boolean;
  apps: AppView[];
}

/** What one IP service saw. */
export interface AnswerView {
  service: string;
  value: string;
  country?: string;
}

export interface CheckView {
  status: "ok" | "bad" | "unknown" | "none" | "";
  /** Each service's answer (the protection's own IP check); every one counts. */
  answers?: AnswerView[];
  value?: string;
  country?: string;
  /** How many of the services that answered name `value` ("3 из 3"); absent when the check has no count. */
  agree?: number;
  total?: number;
  at: string;
  gen: number;
}

/** One route trace: the path an app's host takes. */
export interface TraceView {
  host: string;
  path: string;
  status: "ok" | "bad" | "unknown" | "none" | "";
  ip?: string;
  country?: string;
  at: string;
  gen: number;
}

/** GET /v1/protection and the "protection" event (internal/protect View). */
export interface ProtectionView {
  enabled: boolean;
  mode: "tunnel" | "protection-only";
  groups: GroupView[];
  suggestions?: Suggestion[];
  checks: { tunnel: CheckView; ipv6: CheckView; route: TraceView[]; dns: CheckView; dnsConfig: CheckView; timeZone: CheckView };
  trusted: boolean;
  /** The end of a user pause; absent when not paused. */
  pausedUntil?: string;
  canUndo: boolean;
  /** Stable warning codes (protect.warning.<code>). */
  warnings: string[];
  giveUp?: { at: string; apps: number };
}

export type HistoryKind = "tunnel_down" | "tunnel_up" | "frozen" | "freeze_failed" | "resumed" | "closed" | "leak" | "failover" | "profile";

/** One entry of GET history (internal/history Event). */
export interface HistoryEvent {
  at: string;
  kind: HistoryKind;
  group?: string;
  apps?: string[];
  reason?: string;
  /** The length of the pause a tunnel_up ends, in ms. */
  durMs?: number;
  exit?: string;
  /** An app action of the safe build: only recorded, nothing was frozen or closed. */
  safe?: boolean;
}

/** GET stats: the VPN health of the last week (internal/history Stats). */
export interface Stats {
  drops: number;
  dropsPrevWeek: number;
  avgPauseMs: number;
  closed: number;
  /** Drops by local hour of the day, 24 numbers. */
  byHour: number[];
}
