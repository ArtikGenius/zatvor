import { beforeEach, describe, expect, it } from "vitest";
import type { Bridge } from "./bridge";
import { Store } from "./store";
import type { Settings } from "./types";

// The store runs in node here: the little of the DOM it touches is a stub.
beforeEach(() => {
  const g = globalThis as unknown as Record<string, unknown>;
  g.document = { documentElement: { dataset: {} as Record<string, string>, lang: "" } };
  g.localStorage = { getItem: () => null, setItem: () => {} };
});

const settings = (over: Partial<Settings> = {}): Settings => ({
  version: 2,
  ports: { Mixed: 1, Probe: 2, DevTools: 3, API: 4 },
  activeProfile: "p1",
  devTools: false,
  logLevel: "info",
  updateOnStart: false,
  localApiPort: 0,
  startAtLogin: false,
  ui: { lang: "", theme: "system" },
  ...over,
});

/** A bridge whose daemon holds `current` settings and whose events the test fires. */
function rig() {
  const daemon = { current: settings() };
  const handlers = new Map<string, (d: unknown) => void>();
  const puts: Settings[] = [];
  const bridge = {
    async get(path: string) {
      switch (path) {
        case "status":
          return { phase: "disconnected" };
        case "profiles":
          return { profiles: [{ id: "p1", name: "A", disabled: false }, { id: "p2", name: "B", disabled: false }] };
        case "subscriptions":
          return { subscriptions: [] };
        case "settings":
          return { ...daemon.current };
        case "info":
          return {};
      }
      throw new Error(path);
    },
    async send(method: string, path: string, body: unknown) {
      if (method === "PUT" && path === "settings") {
        puts.push(body as Settings);
        daemon.current = body as Settings;
        return { ...daemon.current };
      }
      throw new Error(`${method} ${path}`);
    },
    async on(event: string, cb: (d: unknown) => void) {
      handlers.set(event, cb);
      return () => handlers.delete(event);
    },
  } as unknown as Bridge;
  return { daemon, handlers, puts, bridge };
}

describe("settings changed in the other window", () => {
  it("ui:settings replaces the cached settings and applies theme and language", async () => {
    const r = rig();
    const store = new Store();
    await store.init(r.bridge);
    expect(store.snap.settings?.ui.theme).toBe("system");

    r.handlers.get("ui:settings")!(settings({ devTools: true, ui: { lang: "en", theme: "light" } }));
    expect(store.snap.settings?.devTools).toBe(true);
    expect((document.documentElement as unknown as { dataset: Record<string, string> }).dataset.theme).toBe("light");
    expect(store.snap.lang).toBe("en");
  });

  it("a server pick does not write back a stale copy, even if the event never came", async () => {
    const r = rig();
    const store = new Store();
    await store.init(r.bridge);
    // the other window changed the theme; this window has not heard of it
    r.daemon.current = settings({ ui: { lang: "", theme: "dark" }, devTools: true });
    await store.pick("p2");
    expect(r.puts).toHaveLength(1);
    expect(r.puts[0].activeProfile).toBe("p2");
    expect(r.puts[0].ui.theme).toBe("dark");
    expect(r.puts[0].devTools).toBe(true);
    expect(store.snap.settings?.ui.theme).toBe("dark");
  });
});
