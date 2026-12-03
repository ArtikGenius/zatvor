// The page's state: what the daemon last said, refreshed by its events (never
// polled), and the user's actions. Every action is one API request.
import { useEffect, useState } from "preact/hooks";
import { type Bridge, toApiError } from "./bridge";
import { errorText, pickLang, setLang, t } from "./i18n";
import type { EngineState, ProfileInfo, Settings, SubscriptionInfo, Traffic } from "./types";

export interface Notice {
  id: number;
  text: string;
  hint?: string;
}

export interface Snapshot {
  /** unknown until the first answer; "starting" while the Start button works. */
  daemon: "unknown" | "up" | "down" | "starting";
  state?: EngineState;
  profiles: ProfileInfo[];
  subscriptions: SubscriptionInfo[];
  settings?: Settings;
  traffic?: Traffic;
  /** The profile the user picked while disconnected. */
  picked: string;
  checking: boolean;
  notice?: Notice;
  /** Bumps on a language change so views re-render. */
  lang: string;
}

const down = (c: string) => c === "daemon_unreachable" || c === "daemon_not_running";

export class Store {
  snap: Snapshot = { daemon: "unknown", profiles: [], subscriptions: [], picked: "", checking: false, lang: "en" };
  private subs = new Set<() => void>();
  private bridge!: Bridge;
  private noticeSeq = 0;

  subscribe(fn: () => void): () => void {
    this.subs.add(fn);
    return () => this.subs.delete(fn);
  }

  private set(patch: Partial<Snapshot>): void {
    this.snap = { ...this.snap, ...patch };
    for (const fn of this.subs) fn();
  }

  /** Listens to the daemon's events, then loads everything once. */
  async init(bridge: Bridge): Promise<void> {
    this.bridge = bridge;
    this.applyPrefs(undefined);
    await Promise.all([
      bridge.on("daemon:up", () => void this.refresh()),
      bridge.on("daemon:down", () => this.set({ daemon: "down", state: undefined, traffic: undefined })),
      bridge.on("daemon:state", (d) => this.onState(d as EngineState)),
      bridge.on("daemon:traffic", (d) => this.set({ traffic: d as Traffic })),
      bridge.on("daemon:subscription", () => void this.refreshLists()),
      bridge.on("daemon:warning", () => void this.refreshStatus()),
    ]);
    await this.refresh();
  }

  private onState(s: EngineState): void {
    this.set({ daemon: "up", state: s, traffic: s.phase === "connected" ? this.snap.traffic : undefined });
  }

  private async refreshStatus(): Promise<void> {
    try {
      this.onState(await this.bridge.get<EngineState>("status"));
    } catch (e) {
      this.fail(e);
    }
  }

  private async refreshLists(): Promise<void> {
    try {
      const [p, s] = await Promise.all([
        this.bridge.get<{ profiles: ProfileInfo[] }>("profiles"),
        this.bridge.get<{ subscriptions: SubscriptionInfo[] }>("subscriptions"),
      ]);
      this.set({ profiles: p.profiles, subscriptions: s.subscriptions });
    } catch (e) {
      this.fail(e);
    }
  }

  async refresh(): Promise<void> {
    try {
      const [state, p, s, settings] = await Promise.all([
        this.bridge.get<EngineState>("status"),
        this.bridge.get<{ profiles: ProfileInfo[] }>("profiles"),
        this.bridge.get<{ subscriptions: SubscriptionInfo[] }>("subscriptions"),
        this.bridge.get<Settings>("settings"),
      ]);
      this.set({ daemon: "up", state, profiles: p.profiles, subscriptions: s.subscriptions, settings });
      this.applyPrefs(settings);
    } catch (e) {
      this.fail(e);
    }
  }

  /** Language and theme from the saved settings (system defaults before they load). */
  private applyPrefs(s: Settings | undefined): void {
    const langs = typeof navigator !== "undefined" ? navigator.languages : [];
    setLang(pickLang(s?.ui.lang, langs));
    const theme = s?.ui.theme ?? "system";
    if (theme === "system") delete document.documentElement.dataset.theme;
    else document.documentElement.dataset.theme = theme;
    this.set({ lang: document.documentElement.lang });
  }

  private fail(e: unknown): void {
    const err = toApiError(e);
    if (down(err.code)) {
      this.set({ daemon: "down", state: undefined, traffic: undefined });
      return;
    }
    const x = errorText(err.code);
    this.set({ notice: { id: ++this.noticeSeq, text: x.text, hint: x.hint } });
  }

  info(text: string): void {
    this.set({ notice: { id: ++this.noticeSeq, text } });
  }

  dismissNotice(id: number): void {
    if (this.snap.notice?.id === id) this.set({ notice: undefined });
  }

  /** The profile the toggle would connect to, or the one in use. */
  activeId(): string {
    const { state, picked, settings, profiles } = this.snap;
    const usable = (id: string | undefined) => !!id && profiles.some((p) => p.id === id && !p.disabled);
    if (state && state.phase !== "disconnected" && usable(state.profile)) return state.profile!;
    for (const id of [picked, settings?.activeProfile, state?.profile]) if (usable(id)) return id!;
    return profiles.find((p) => !p.disabled)?.id ?? "";
  }

  private async run(fn: () => Promise<unknown>): Promise<void> {
    try {
      await fn();
    } catch (e) {
      this.fail(e);
    }
  }

  async toggle(): Promise<void> {
    const phase = this.snap.state?.phase;
    if (phase === "connected" || phase === "connecting") {
      await this.run(async () => this.onState(await this.bridge.send<EngineState>("POST", "disconnect")));
    } else {
      await this.connect(this.activeId());
    }
  }

  async connect(profile: string): Promise<void> {
    if (!profile) return;
    await this.run(async () => this.onState(await this.bridge.send<EngineState>("POST", "connect", { profile })));
  }

  /** The picker: connects at once when the tunnel is up, else remembers the choice. */
  async pick(id: string): Promise<void> {
    const phase = this.snap.state?.phase;
    if (phase === "connected" || phase === "connecting") {
      this.set({ picked: id });
      await this.connect(id);
      return;
    }
    this.set({ picked: id });
    const cur = this.snap.settings;
    if (cur) await this.run(async () => this.set({ settings: await this.bridge.send<Settings>("PUT", "settings", { ...cur, activeProfile: id }) }));
  }

  async resolveConflict(force: boolean): Promise<void> {
    await this.run(async () =>
      this.onState(await this.bridge.send<EngineState>("POST", "proxy/resolve-conflict", { force })),
    );
  }

  async setDevTools(on: boolean): Promise<void> {
    await this.run(async () => {
      await this.bridge.send("POST", "devtools", { on });
      this.set({ settings: await this.bridge.get<Settings>("settings") });
    });
  }

  async check(): Promise<void> {
    this.set({ checking: true });
    try {
      const r = await this.bridge.send<{ status: string; ipv4?: string; ipv6?: string }>("POST", "check");
      const ip = r.ipv4 || r.ipv6;
      if (r.status === "ok") this.info(ip ? t("check.ok", { ip }) : t("check.ok.noip"));
      else this.info(t(r.status === "bad" ? "check.bad" : "check.unknown"));
    } catch (e) {
      this.fail(e);
    } finally {
      this.set({ checking: false });
    }
  }

  /** Saves a UI preference (theme or language) as one settings write. */
  async setPref(patch: Partial<Settings["ui"]>): Promise<void> {
    await this.run(async () => {
      const cur = await this.bridge.get<Settings>("settings");
      const saved = await this.bridge.send<Settings>("PUT", "settings", { ...cur, ui: { ...cur.ui, ...patch } });
      this.set({ settings: saved });
      this.applyPrefs(saved);
    });
  }

  async startDaemon(): Promise<void> {
    this.set({ daemon: "starting" });
    try {
      await this.bridge.startDaemon();
      await this.refresh();
    } catch (e) {
      this.set({ daemon: "down" });
      this.fail(e);
    }
  }

  openPanel(): void {
    void this.run(() => this.bridge.openPanel());
  }

  hidePopup(): void {
    void this.run(() => this.bridge.hidePopup());
  }

  quit(): void {
    void this.run(() => this.bridge.quit());
  }
}

export const store = new Store();

/** Re-renders the caller when the store changes. */
export function useSnapshot(): Snapshot {
  const [snap, setSnap] = useState(store.snap);
  useEffect(() => {
    setSnap(store.snap);
    return store.subscribe(() => setSnap(store.snap));
  }, []);
  return snap;
}
