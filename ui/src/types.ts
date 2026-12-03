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

export interface SubscriptionInfo {
  id: string;
  host: string;
  title: string;
  profiles: number;
  manual: boolean;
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
