import { countryName, formatBytes, formatDate, formatDuration, formatSpeed, formatWhen } from "../format";
import { errorText, getLang, t } from "../i18n";
import { Iris, toneOf } from "../popup/Iris";
import { canCheck } from "../protection";
import { store, type Snapshot } from "../store";
import type { EngineState, SubscriptionInfo } from "../types";
import { useNow } from "../useNow";
import { shown } from "../protectionEdit";
import { CheckList, snapChecks } from "./Checks";
import { DiffCard } from "./DiffCard";
import { subName } from "./RemoveDialog";
import { HealthCard } from "./Stats";
import { useEffect } from "preact/hooks";

const STATE_LABEL = {
  connected: "state.connected",
  connecting: "state.connecting",
  disconnected: "state.disconnected",
  degraded: "state.degraded",
  failed: "state.error",
} as const;

function routingText(sub: SubscriptionInfo | undefined): string {
  const r = sub?.routing;
  if (!r) return "—";
  if (r.kind === "preset") return t(`routing.preset.${r.preset}`) || "—";
  return t(`routing.${r.kind}`);
}

function Hero({ snap, now }: { snap: Snapshot; now: number }) {
  const st = snap.state as EngineState;
  const lang = getLang();
  const tone = toneOf(st.phase);
  const live = st.phase === "connected" || st.phase === "connecting";
  const hide = !!snap.settings?.ui.hideIP;
  const ip = shown(st.check.ipv4 || st.check.ipv6 || "", hide);
  const country = countryName(st.country ?? "", lang);
  const fault = st.phase === "failed" || st.phase === "degraded";
  const err = errorText(st.error?.code);
  const stateLine =
    st.phase === "connected" && st.since
      ? t(snap.protection?.enabled ? "ov.state.protected" : "ov.state.connected", { time: formatDuration(now - Date.parse(st.since), lang) })
      : t(STATE_LABEL[st.phase]);

  return (
    <section class={`panel-hero hero-${tone}`} aria-label={t("ov.tunnel")}>
      <Iris tone={tone} code={st.phase === "connected" ? st.country ?? "" : ""} />
      <div class="panel-hero-text" aria-live="polite">
        <div class="state-line" id="state-line">
          {stateLine}
        </div>
        {st.phase === "connected" ? (
          <>
            <h1 id="exit-ip">{ip || t("exit.none")}</h1>
            <div class="text2" id="exit-country">
              {country ? t("ov.exit.text", { country }) : t("ov.exit.text.nocountry")}
            </div>
          </>
        ) : fault ? (
          <>
            <h1 id="error-text" class="headline-sm">
              {st.error ? err.text : t("state.degraded.text")}
            </h1>
            {st.error && (
              <div class="text2" id="error-hint">
                {err.hint}
              </div>
            )}
          </>
        ) : (
          <h1 class="headline-sm">{t(st.phase === "connecting" ? "state.connecting.text" : "state.disconnected.text")}</h1>
        )}
      </div>
      <div class="panel-hero-actions">
        <button class="button button-lg" disabled={!canCheck(st.phase, snap.protection, !!snap.checking)} onClick={() => void store.check()}>
          {t("ov.check")}
        </button>
        <button class="button button-lg button-strong" disabled={!live && !store.activeId()} onClick={() => void store.toggle()}>
          {t(live ? "ov.disconnect" : "ov.connect")}
        </button>
      </div>
    </section>
  );
}

function Facts({ snap, sub }: { snap: Snapshot; sub?: SubscriptionInfo }) {
  const lang = getLang();
  const st = snap.state as EngineState;
  const active = snap.profiles.find((p) => p.id === store.activeId());
  const port = st.ports.Mixed;
  const speed =
    st.phase === "connected" && snap.traffic
      ? `↓ ${formatSpeed(snap.traffic.down, lang)}, ↑ ${formatSpeed(snap.traffic.up, lang)}`
      : "—";
  return (
    <section aria-labelledby="h-tunnel" class="block">
      <h2 id="h-tunnel">{t("ov.tunnel")}</h2>
      <dl id="tunnel-facts" class="facts">
        <dt>{t("ov.profile")}</dt>
        <dd class="strong">{active?.name ?? "—"}</dd>
        <dt>{t("ov.mode")}</dt>
        <dd>{t(st.safe ? "ov.mode.safe" : "ov.mode.proxy", { port })}</dd>
        <dt>{t("ov.routing")}</dt>
        <dd>{routingText(sub)}</dd>
        <dt>{t("ov.speed")}</dt>
        <dd class="tabular">{speed}</dd>
        {snap.info?.xrayVersion && (
          <>
            <dt>{t("ov.core")}</dt>
            <dd>Xray {snap.info.xrayVersion}</dd>
          </>
        )}
      </dl>
    </section>
  );
}

function Usage({ sub, snap, now }: { sub: SubscriptionInfo; snap: Snapshot; now: number }) {
  const lang = getLang();
  const used = sub.upload + sub.download;
  const updating = !!snap.busy[`update:${sub.id}`];
  const diff = snap.diffs[sub.id];
  // Scheduled updates run only while the tunnel is up, and not more often than hourly (README).
  const every = Math.max(sub.updateIntervalSec || 24 * 3600, 3600) * 1000;
  const next = sub.lastGood && snap.state?.phase === "connected" ? Math.max(Date.parse(sub.lastGood) + every, now) : 0;
  return (
    <section aria-labelledby="h-sub" class="block" id="sub-usage">
      <h2 id="h-sub">{t("ov.sub.title", { name: subName(sub) })}</h2>
      <div class="usage-line tabular">
        <span>
          {sub.total > 0
            ? t("ov.sub.used", { used: formatBytes(used, lang), total: formatBytes(sub.total, lang) })
            : t("ov.sub.used.unlimited", { used: formatBytes(used, lang) })}
        </span>
        {sub.expire && <span>{t("ov.sub.expire", { date: formatDate(sub.expire, now, lang) })}</span>}
      </div>
      {sub.total > 0 && <meter min={0} max={sub.total} value={Math.min(used, sub.total)} aria-label={t("ov.sub.title", { name: subName(sub) })} />}
      <div class="muted">
        {sub.lastGood ? t("ov.sub.updated", { when: formatWhen(sub.lastGood, now, lang) }) : t("ov.sub.neverUpdated")}
        {next > 0 && ` ${t("ov.sub.next", { when: formatWhen(new Date(next).toISOString(), now, lang) })}`}
      </div>
      <div class="links">
        <button class="link" disabled={updating} onClick={() => void store.updateSubscription(sub.id)}>
          {updating ? t("ov.sub.updating") : t("ov.sub.update")}
        </button>
        {sub.supportUrl && (
          <button class="link" onClick={() => store.openUrl(sub.supportUrl!)}>
            {t("ov.sub.support")}
          </button>
        )}
      </div>
      {diff && <DiffCard diff={diff} onClose={() => store.closeDiff(sub.id)} />}
    </section>
  );
}

function LastCheck({ st, now, hide }: { st: EngineState; now: number; hide: boolean }) {
  const c = st.check;
  const ip = shown(c.ipv4 || c.ipv6 || "", hide);
  const known = Date.parse(c.at) > Date.parse("2000-01-01");
  const text =
    c.status === "ok" ? (ip ? t("ov.last.ok", { ip }) : t("ov.last.ok.noip")) : c.status === "bad" ? t("ov.last.bad") : t("ov.last.unknown");
  return (
    <section aria-labelledby="h-last" class="block" id="last-check">
      <h2 id="h-last">{t("ov.last")}</h2>
      <div>{text}</div>
      {c.status !== "unknown" && known && <div class="muted">{t("ov.last.at", { when: formatWhen(c.at, now, getLang()) })}</div>}
    </section>
  );
}

/** "Проверки": the five checks as rows, each with its tone; the Проверка screen has the detail. */
function ChecksCard({ snap, now }: { snap: Snapshot; now: number }) {
  return (
    <section aria-labelledby="h-checks" class="block" id="checks-card">
      <h2 id="h-checks">{t("ov.checks.title")}</h2>
      <CheckList items={snapChecks(snap)} now={now} />
      <div class="links">
        <a href="#checks">{t("ov.checks.more")}</a>
      </div>
    </section>
  );
}

/** The state hero and, under it, the tunnel facts, the subscription in use, the checks and the week's health. */
export function Overview({ snap }: { snap: Snapshot }) {
  const now = useNow();
  const st = snap.state;
  // The week's numbers are read when the screen opens and when the tunnel changes (a drop or a return).
  const phase = st?.phase;
  useEffect(() => {
    void store.loadStats();
  }, [phase]);
  if (!st) return <div aria-busy="true" />;
  const activeProfile = snap.profiles.find((p) => p.id === store.activeId());
  const sub = snap.subscriptions.find((s) => s.id === activeProfile?.subscription) ?? snap.subscriptions.find((s) => !s.manual);
  return (
    <>
      <Hero snap={snap} now={now} />
      {snap.profiles.length === 0 && (
        <p class="empty">
          {t("ov.empty")}{" "}
          <a href="#profiles">{t("ov.empty.add")}</a>
        </p>
      )}
      <div class="blocks">
        <Facts snap={snap} sub={sub} />
        {sub && !sub.manual && <Usage sub={sub} snap={snap} now={now} />}
        {!snap.protection && <LastCheck st={st} now={now} hide={!!snap.settings?.ui.hideIP} />}
        {snap.protection && <ChecksCard snap={snap} now={now} />}
        {snap.protection && snap.stats && <HealthCard stats={snap.stats} failoverOn={!!snap.settings?.protection?.failover.enabled} />}
      </div>
    </>
  );
}
