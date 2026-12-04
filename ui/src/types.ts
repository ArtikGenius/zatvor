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
  ui: { lang: "" | "ru" | "en"; theme: "system" | "light" | "dark" };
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
