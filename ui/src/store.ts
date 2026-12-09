// The page's state: what the daemon last said, refreshed by its events (never
// polled), and the user's actions. Every action is one API request.
import * as normalize from "./normalize";
import { useEffect, useState } from "preact/hooks";
import { type Bridge, toApiError } from "./bridge";
import { errorText, getLang, pickLang, setLang, t } from "./i18n";
import { shown } from "./protectionEdit";
import { protectionOnly } from "./protection";
import type {
  CatalogApp,
  DevTarget,
  Diff,
  EngineState,
  HelperStatus,
  HistoryEvent,
  Info,
  ImportResult,
  LatencyResult,
  NetworksInfo,
  Notice as DaemonNotice,
  ProfileInfo,
  ProtectionConfig,
  ProtectionView,
  Settings,
  Stats,
  SubscriptionInfo,
  Traffic,
} from "./types";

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
  /** Version, Xray version and the UA presets; undefined until GET info answers. */
  info?: Info;
  traffic?: Traffic;
  /** The profile the user picked while disconnected. */
  picked: string;
  checking: boolean;
  notice?: Notice;
  /** Bumps on a language change so views re-render. */
  lang: string;
  /** What each subscription's last import or update changed, until the user closes it. */
  diffs: Record<string, Diff>;
  /** Actions in flight ("import", "latency", "update:<id>", "remove:<id>", "edit:<id>"): their buttons are disabled. */
  busy: Record<string, true>;
  /** The last latency test, by profile id. */
  latency: Record<string, LatencyResult>;
  /** Subscriptions whose Happ hint the user closed. */
  hintsClosed: string[];
  /** The dev-tool targets as the daemon last reported them (unknown until devtools is called). */
  devTargets?: DevTarget[];
  /** False when this install has no startup entry (the portable zip): the start-at-login switch is hidden. */
  autostart?: boolean;
  /** Subscriptions whose routing changed since the last connect: it applies at the next connection. */
  routingPending: string[];
  /** App protection as the daemon last said (GET protection and its events); undefined until it answers. */
  protection?: ProtectionView;
  /** The privileged service as the daemon last said (GET helper and its events); undefined until it answers (an older daemon never does). */
  helper?: HelperStatus;
  /** The catalog with what is installed and running (GET apps); undefined until asked. */
  apps?: CatalogApp[];
  /** The current network (GET networks); undefined until asked. */
  networks?: NetworksInfo;
  /** The last 30 days of events, oldest first as the daemon sends them; undefined until asked. */
  history?: HistoryEvent[];
  /** The VPN health of the last week (GET stats); undefined until asked. */
  stats?: Stats;
}

/** How far back the history screen reads. */
export const HISTORY_DAYS = 30;

/** What a fresh daemon holds: protection off, tunnel mode, nothing configured. */
export const EMPTY_PROTECTION: ProtectionConfig = {
  enabled: false,
  mode: "tunnel",
  keepFrozen: false,
  closeAfterSec: 60,
  groups: [],
  trusted: [],
  failover: { enabled: false, profiles: [] },
};

const HINTS_KEY = "zatvor.happHintClosed";

function loadHintsClosed(): string[] {
  try {
    const v: unknown = JSON.parse(localStorage.getItem(HINTS_KEY) ?? "[]");
    return Array.isArray(v) ? v.filter((x): x is string => typeof x === "string") : [];
  } catch {
    return [];
  }
}

function saveHintsClosed(ids: string[]): void {
  try {
    localStorage.setItem(HINTS_KEY, JSON.stringify(ids));
  } catch {
    // A per-viewer convenience only: the hint reappears after a restart.
  }
}

/** An error as the dialogs show it. */
export interface Failure {
  text: string;
  hint: string;
}

const down = (c: string) => c === "daemon_unreachable" || c === "daemon_not_running";

export class Store {
  snap: Snapshot = {
    daemon: "unknown",
    profiles: [],
    subscriptions: [],
    picked: "",
    checking: false,
    lang: "en",
    diffs: {},
    busy: {},
    latency: {},
    hintsClosed: [],
    routingPending: [],
  };
  private subs = new Set<() => void>();
  private bridge!: Bridge;
  private noticeSeq = 0;

  subscribe(fn: () => void): () => void {
    this.subs.add(fn);
    return () => this.subs.delete(fn);
  }

  private set(patch: Partial<Snapshot>): void {
    // Lists the daemon may send as null become arrays here, once, for every screen.
    if (patch.settings) patch = { ...patch, settings: normalize.settings(patch.settings) };
    if (patch.protection) patch = { ...patch, protection: normalize.protectionView(patch.protection) };
    this.snap = { ...this.snap, ...patch };
    for (const fn of this.subs) fn();
  }

  /** Listens to the daemon's events, then loads everything once. */
  async init(bridge: Bridge): Promise<void> {
    this.bridge = bridge;
    this.set({ hintsClosed: loadHintsClosed() });
    this.applyPrefs(undefined);
    await Promise.all([
      bridge.on("daemon:up", () => void this.refresh()),
      bridge.on("daemon:down", () => this.set({ daemon: "down", state: undefined, traffic: undefined, protection: undefined, helper: undefined })),
      bridge.on("daemon:state", (d) => this.onState(d as EngineState)),
      bridge.on("daemon:traffic", (d) => this.set({ traffic: d as Traffic })),
      bridge.on("daemon:subscription", () => void this.refreshLists()),
      bridge.on("daemon:warning", () => void this.refreshStatus()),
      bridge.on("daemon:protection", (d) => this.set({ protection: d as ProtectionView })),
      bridge.on("daemon:helper", (d) => this.set({ helper: d as HelperStatus })),
      bridge.on("daemon:notify", (d) => this.onNotify(d as DaemonNotice)),
      // A settings change made in either window: the core announces it to both.
      bridge.on("ui:settings", (d) => this.onSettings(d as Settings)),
    ]);
    try {
      this.set({ autostart: await bridge.autostartSupported() });
    } catch {
      // unknown: the switch stays (the safe default is to show what the settings hold)
    }
    await this.refresh();
  }

  /**
   * A notice from the daemon. The live build lets the core show it as an OS
   * notification; the portable (safe-only) build has no notification identity,
   * so the text goes to the popup's toast. Before the first state is known the
   * toast is the safe choice.
   */
  onNotify(n: DaemonNotice): void {
    if (this.snap.state?.safe === false) return;
    const lang = getLang();
    const text = n.text?.[lang] || n.text?.ru || n.text?.en || t(`notice.${n.kind}`);
    if (text) this.info(text);
  }

  private onSettings(s: Settings): void {
    this.set({ settings: s });
    this.applyPrefs(s);
    // The dev-tool list belongs to the old setting: read it again when it is shown.
    if (!s.devTools) this.set({ devTargets: undefined });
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
      const [state, p, s, settings, info, protection, helper] = await Promise.all([
        this.bridge.get<EngineState>("status"),
        this.bridge.get<{ profiles: ProfileInfo[] }>("profiles"),
        this.bridge.get<{ subscriptions: SubscriptionInfo[] }>("subscriptions"),
        this.bridge.get<Settings>("settings"),
        this.bridge.get<Info>("info"),
        // A daemon without protection (or a failure here) leaves the popup as it was.
        this.bridge.get<ProtectionView>("protection").catch((): undefined => undefined),
        // Same for the service status: an older daemon has no such route.
        this.bridge.get<HelperStatus>("helper").catch((): undefined => undefined),
      ]);
      this.set({ daemon: "up", state, profiles: p.profiles, subscriptions: s.subscriptions, settings, info, protection, helper });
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
    await this.run(async () => {
      this.onState(await this.bridge.send<EngineState>("POST", "connect", { profile }));
      this.set({ routingPending: [] });
    });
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
    // Read before write: this window's copy may predate a change made in the other one.
    await this.saveSettings((cur) => ({ ...cur, activeProfile: id }));
  }

  async resolveConflict(force: boolean): Promise<void> {
    await this.run(async () =>
      this.onState(await this.bridge.send<EngineState>("POST", "proxy/resolve-conflict", { force })),
    );
  }

  async setDevTools(on: boolean): Promise<void> {
    await this.run(async () => {
      const r = await this.bridge.send<{ targets: DevTarget[] }>("POST", "devtools", { on });
      this.set({ devTargets: r.targets, settings: await this.bridge.get<Settings>("settings") });
    });
  }

  /** The target list while dev tools are on (a read; nothing is applied or written). */
  async loadDevTargets(): Promise<void> {
    if (!this.snap.settings?.devTools || this.snap.devTargets) return;
    await this.run(async () => {
      const r = await this.bridge.get<{ on: boolean; targets: DevTarget[] }>("devtools");
      this.set({ devTargets: r.targets });
    });
  }

  /** Pause (D2): the page asks for the warning and the confirm first; this is the request after it. */
  async pauseProtection(minutes: 15 | 60): Promise<boolean> {
    return this.protectionCall("pause", "protection/pause", { minutes });
  }

  async resumeProtection(): Promise<boolean> {
    return this.protectionCall("resume", "protection/resume");
  }

  /** "Закрыть сейчас": one request that closes every frozen group. */
  async closeFrozen(): Promise<boolean> {
    return this.protectionCall("close", "protection/close");
  }

  /** "Не закрывать": keeps one group frozen for this episode only (nothing is saved). */
  async keepFrozen(group: string): Promise<boolean> {
    return this.protectionCall(`keep:${group}`, "protection/keep", { group });
  }

  private async protectionCall(key: string, path: string, body?: unknown): Promise<boolean> {
    const v = await this.actionOrNotice(`protect:${key}`, () => this.bridge.send<ProtectionView>("POST", path, body));
    if (!v) return false;
    this.set({ protection: v });
    return true;
  }

  /** The catalog with installed/running marks; an unreadable answer leaves the list as it was. */
  async loadApps(): Promise<void> {
    try {
      this.set({ apps: (await this.bridge.get<{ apps: CatalogApp[] }>("apps")).apps });
    } catch (e) {
      this.fail(e);
    }
  }

  /** The events of the last HISTORY_DAYS days; an unreadable answer leaves the list as it was. */
  async loadHistory(): Promise<void> {
    try {
      const since = new Date(Date.now() - HISTORY_DAYS * 86_400_000).toISOString();
      this.set({ history: (await this.bridge.get<{ events: HistoryEvent[] }>(`history?since=${since}`)).events });
    } catch (e) {
      this.fail(e);
    }
  }

  async loadStats(): Promise<void> {
    try {
      this.set({ stats: await this.bridge.get<Stats>("stats") });
    } catch (e) {
      this.fail(e);
    }
  }

  async loadNetworks(): Promise<void> {
    try {
      this.set({ networks: await this.bridge.get<NetworksInfo>("networks") });
    } catch (e) {
      this.fail(e);
    }
  }

  /**
   * One protection change: the settings are read, the change applied to their
   * protection part, and the whole configuration written in one PUT. The error
   * (bad_app, bad_rule, ...) comes back as text for the screen to show.
   */
  async saveProtection(change: (cur: ProtectionConfig) => ProtectionConfig): Promise<Failure | undefined> {
    const r = await this.once("protection:save", async () => {
      const got = (await this.bridge.get<Settings>("settings")).protection;
      const cur = got ? normalize.protectionConfig(got) : EMPTY_PROTECTION;
      const view = await this.bridge.send<ProtectionView>("PUT", "protection", change(cur));
      this.set({ protection: view });
      await this.refreshSettings();
    });
    if (r && "fail" in r) return r.fail;
    return undefined;
  }

  /** "Отменить последнее изменение": one request; the daemon restores the earlier configuration. */
  async undoProtection(): Promise<boolean> {
    const ok = await this.protectionCall("undo", "protection/undo");
    if (ok) await this.refreshSettings();
    return ok;
  }

  private async refreshSettings(): Promise<void> {
    const settings = await this.bridge.get<Settings>("settings");
    this.set({ settings });
    this.applyPrefs(settings);
  }

  async check(): Promise<void> {
    this.set({ checking: true });
    try {
      const r = await this.bridge.send<{ status: string; ipv4?: string; ipv6?: string }>("POST", "check");
      const ip = r.ipv4 || r.ipv6;
      const hide = !!this.snap.settings?.ui.hideIP;
      // In the protection-only mode another client holds the tunnel: the
      // check found the exit address, it says nothing of a tunnel of ours.
      const k = protectionOnly(this.snap.protection) ? "check.only.ok" : "check.ok";
      if (r.status === "ok") this.info(ip ? t(k, { ip: shown(ip, hide) }) : t(`${k}.noip`));
      else this.info(t(r.status === "bad" ? "check.bad" : "check.unknown"));
    } catch (e) {
      this.fail(e);
    } finally {
      this.set({ checking: false });
    }
  }

  /** One settings change: the current settings are read, the change applied, and the whole object written back in one PUT. */
  async saveSettings(change: (cur: Settings) => Settings): Promise<void> {
    await this.run(async () => {
      const cur = normalize.settings(await this.bridge.get<Settings>("settings"));
      const saved = await this.bridge.send<Settings>("PUT", "settings", change(cur));
      this.set({ settings: saved });
      this.applyPrefs(saved);
    });
  }

  /** Saves a UI preference (theme or language) as one settings write. */
  async setPref(patch: Partial<Settings["ui"]>): Promise<void> {
    await this.saveSettings((cur) => ({ ...cur, ui: { ...cur.ui, ...patch } }));
  }

  private setBusy(key: string, on: boolean): void {
    const busy = { ...this.snap.busy };
    if (on) busy[key] = true;
    else delete busy[key];
    this.set({ busy });
  }

  /** Runs one request unless the same action is already in flight; the error, if any, is returned. */
  private async once<T>(key: string, fn: () => Promise<T>): Promise<{ ok: T } | { fail: Failure } | undefined> {
    if (this.snap.busy[key]) return undefined;
    this.setBusy(key, true);
    try {
      return { ok: await fn() };
    } catch (e) {
      const err = toApiError(e);
      if (down(err.code)) this.fail(e);
      return { fail: errorText(err.code) };
    } finally {
      this.setBusy(key, false);
    }
  }

  private async actionOrNotice<T>(key: string, fn: () => Promise<T>): Promise<T | undefined> {
    const r = await this.once(key, fn);
    if (!r) return undefined;
    if ("fail" in r) {
      this.set({ notice: { id: ++this.noticeSeq, text: r.fail.text, hint: r.fail.hint } });
      return undefined;
    }
    return r.ok;
  }

  /** Adds what the user pasted or dropped: one import request. "skipped" when one is already in flight. */
  async importText(text: string): Promise<ImportResult | "skipped" | Failure> {
    const r = await this.once("import", () => this.bridge.send<ImportResult>("POST", "import", { text }));
    if (!r) return "skipped";
    if ("fail" in r) return r.fail;
    this.set({ diffs: { ...this.snap.diffs, [r.ok.subscription.id]: r.ok.diff } });
    await this.refreshLists();
    return r.ok;
  }

  /** A Happ routing link or file for one subscription: one import request that names it. */
  async importHappRouting(id: string, text: string): Promise<"done" | "skipped" | Failure> {
    const r = await this.once(`happ:${id}`, () => this.bridge.send<ImportResult>("POST", "import", { text, subscription: id }));
    if (!r) return "skipped";
    if ("fail" in r) return r.fail;
    await this.refreshLists();
    return "done";
  }

  /** The routing source of a subscription; it applies at the next connection. */
  async setRouting(id: string, routing: { kind: "provider" | "preset" | "happ"; preset?: string }): Promise<boolean> {
    const r = await this.actionOrNotice(`routing:${id}`, () =>
      this.bridge.send("PATCH", `subscriptions/${encodeURIComponent(id)}`, { routing }),
    );
    if (!r) return false;
    this.set({ routingPending: [...new Set([...this.snap.routingPending, id])] });
    await this.refreshLists();
    return true;
  }

  /** Disconnects and connects the same profile again, so new routing takes effect. */
  async reconnect(): Promise<void> {
    const profile = this.snap.state?.profile;
    if (!profile || this.snap.busy.reconnect) return;
    this.setBusy("reconnect", true);
    try {
      await this.run(async () => {
        await this.bridge.send<EngineState>("POST", "disconnect");
        this.onState(await this.bridge.send<EngineState>("POST", "connect", { profile }));
        this.set({ routingPending: [] });
      });
    } finally {
      this.setBusy("reconnect", false);
    }
  }

  /** Connects for the first run: the error comes back as text instead of a toast. */
  async connectFirst(profile: string): Promise<Failure | undefined> {
    const r = await this.once("connect", async () => this.onState(await this.bridge.send<EngineState>("POST", "connect", { profile })));
    if (r && "fail" in r) return r.fail;
    return undefined;
  }

  /** "Собрать диагностику": the save dialog and the zip; the saved path, or undefined when cancelled. */
  async saveDiag(): Promise<string | undefined> {
    const r = await this.once("diag", () => this.bridge.saveDiag());
    if (!r) return undefined;
    if ("fail" in r) {
      this.set({ notice: { id: ++this.noticeSeq, text: r.fail.text, hint: r.fail.hint } });
      return undefined;
    }
    return r.ok ?? undefined;
  }

  /** "Обновить": one update request; its diff is shown on the subscription. */
  async updateSubscription(id: string): Promise<boolean> {
    const r = await this.actionOrNotice(`update:${id}`, () =>
      this.bridge.send<{ diff: Diff }>("POST", `subscriptions/${encodeURIComponent(id)}/update`),
    );
    if (!r) return false;
    this.set({ diffs: { ...this.snap.diffs, [id]: r.diff } });
    await this.refreshLists();
    return true;
  }

  async removeSubscription(id: string): Promise<boolean> {
    const r = await this.actionOrNotice(`remove:${id}`, () =>
      this.bridge.send("DELETE", `subscriptions/${encodeURIComponent(id)}`),
    );
    if (!r) return false;
    const { [id]: _gone, ...diffs } = this.snap.diffs;
    this.set({ diffs });
    await this.refreshLists();
    return true;
  }

  /** One PATCH with only the fields the user changed. */
  async editSubscription(id: string, patch: { ua?: string; sendDevice?: boolean }): Promise<boolean> {
    const r = await this.actionOrNotice(`edit:${id}`, () =>
      this.bridge.send("PATCH", `subscriptions/${encodeURIComponent(id)}`, patch),
    );
    if (!r) return false;
    await this.refreshLists();
    return true;
  }

  /** The Happ hint's button: UA to happ-compatible, then one update. Never runs by itself. */
  async fetchAsHapp(id: string): Promise<void> {
    const ua = this.snap.info?.uaPresets.happCompatible;
    if (!ua) return;
    if (await this.editSubscription(id, { ua })) await this.updateSubscription(id);
  }

  closeHint(id: string): void {
    const hintsClosed = [...new Set([...this.snap.hintsClosed, id])];
    saveHintsClosed(hintsClosed);
    this.set({ hintsClosed });
  }

  closeDiff(id: string): void {
    const { [id]: _gone, ...diffs } = this.snap.diffs;
    this.set({ diffs });
  }

  /** Latency of every profile (the daemon runs them one request at a time; busy means a test is already running). */
  async testLatency(): Promise<void> {
    const r = await this.actionOrNotice("latency", () =>
      this.bridge.send<{ results: LatencyResult[] }>("POST", "latency", {}),
    );
    if (!r) return;
    this.set({ latency: Object.fromEntries(r.results.map((x) => [x.id, x])) });
  }

  openUrl(url: string): void {
    void this.run(() => this.bridge.openUrl(url));
  }

  /** The text of a file the user picked, or undefined (cancelled, or the failure became a notice). */
  /** The path of a program the user picked, or undefined (cancelled, or the failure became a notice). */
  async pickPath(): Promise<string | undefined> {
    try {
      return (await this.bridge.pickPath()) ?? undefined;
    } catch (e) {
      this.fail(e);
      return undefined;
    }
  }

  async pickFile(): Promise<string | undefined> {
    try {
      return (await this.bridge.pickFile()) ?? undefined;
    } catch (e) {
      this.fail(e);
      return undefined;
    }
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
