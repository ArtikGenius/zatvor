// A scripted stand-in for the Tauri core, for tests in a plain browser:
// ?fake=<scenario>. It answers like the local API (same field names) and keeps
// every request in window.__fakeCalls so a test can see what the page sent.
import type { Bridge, Unlisten } from "../bridge";
import type { ApiError, EngineState, ProfileInfo, Settings, Traffic } from "../types";

export const SCENARIOS = ["connected", "connecting", "disconnected", "error", "conflict", "daemon-down", "dev-tools-down", "safe"] as const;
export type Scenario = (typeof SCENARIOS)[number];

export interface FakeCall {
  method: string;
  path: string;
  body?: unknown;
}

declare global {
  interface Window {
    __fakeCalls?: FakeCall[];
  }
}

const PORTS = { Mixed: 10808, Probe: 10809, DevTools: 10810, API: 10811 };
const MIN = 60_000;

const PROFILES: ProfileInfo[] = [
  { id: "p1", name: "Hysteria2-DNS, Амстердам", subscription: "s1", kind: "link", protocol: "hysteria2", routing: "provider", disabled: false },
  { id: "p2", name: "VLESS Reality, Франкфурт", subscription: "s1", kind: "link", protocol: "vless", routing: "provider", disabled: false },
];

function settings(devTools: boolean, ui: Settings["ui"]): Settings {
  return {
    version: 2,
    ports: PORTS,
    activeProfile: "p1",
    devTools,
    logLevel: "info",
    updateOnStart: false,
    localApiPort: 0,
    startAtLogin: false,
    ui,
  };
}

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

const TRAFFIC: Traffic = { up: 410 * 1024, down: Math.round(3.2 * 1024 * 1024), upTotal: 90_000_000, downTotal: 1_200_000_000 };

interface Script {
  state: EngineState;
  devTools: boolean;
  down?: boolean;
  traffic?: boolean;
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
    case "connecting":
      return { state: base("connecting", { profile: "p1" }), devTools: false };
    case "disconnected":
      return { state: base("disconnected"), devTools: false };
    case "error":
      return { state: base("failed", { profile: "p1", error: { code: "device_limit", message: "limit" } }), devTools: false };
    case "conflict":
      return { state: base("failed", { profile: "p1", error: proxyConflict }), devTools: false };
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
  let devTools = sp.devTools;
  let down = !!sp.down;
  let ui: Settings["ui"] = { lang: "", theme: "system" };
  const listeners = new Map<string, Set<(d: unknown) => void>>();
  const calls: FakeCall[] = (window.__fakeCalls = []);

  const emit = (event: string, data: unknown) => listeners.get(event)?.forEach((cb) => cb(data));
  const setState = (s: EngineState) => {
    state = s;
    emit("daemon:state", s);
    return s;
  };
  const unreachable = (): ApiError => ({ code: "daemon_unreachable", message: "no daemon" });

  const bridge: Bridge = {
    async get<T>(path: string) {
      calls.push({ method: "GET", path });
      if (down) throw unreachable();
      switch (path) {
        case "status":
          return state as T;
        case "profiles":
          return { profiles: PROFILES } as T;
        case "subscriptions":
          return { subscriptions: [{ id: "s1", host: "example.test", title: "Example", profiles: 2, manual: false }] } as T;
        case "settings":
          return settings(devTools, ui) as T;
      }
      throw { code: "bad_request", message: "unknown path" } satisfies ApiError;
    },
    async send<T>(method: string, path: string, body?: unknown) {
      calls.push({ method, path, body });
      if (down) throw unreachable();
      switch (path) {
        case "connect": {
          const id = (body as { profile: string }).profile;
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
        case "devtools":
          devTools = (body as { on: boolean }).on;
          return { targets: [] } as T;
        case "check":
          return { status: "ok", ipv4: "185.12.40.17", at: new Date().toISOString(), gen: 1 } as T;
        case "settings":
          ui = (body as Settings).ui;
          return settings(devTools, ui) as T;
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
    async openPanel() {
      calls.push({ method: "CMD", path: "open_panel" });
    },
    async hidePopup() {},
    async quit() {
      calls.push({ method: "CMD", path: "quit" });
    },
    async pickFile() {
      return null;
    },
    async saveDiag() {
      return null;
    },
  };
  return bridge;
}
