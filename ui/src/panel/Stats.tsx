import { formatClock, formatWhen, type Lang } from "../format";
import { getLang, t } from "../i18n";
import { reasonText } from "../protection";
import { busiestSentence, dropsCluster, dropsLabel, pauseText } from "../stats";
import { store, type Snapshot } from "../store";
import type { HistoryEvent, HistoryKind, Stats as StatsData } from "../types";
import { useNow } from "../useNow";
import { useEffect, useState } from "preact/hooks";

/** The 24-hour bar chart: one <meter> per hour, the busiest hours full height. */
function Hours({ byHour }: { byHour: number[] }) {
  const max = Math.max(1, ...byHour);
  const sentence = busiestSentence(byHour);
  return (
    <>
      <div class="hours" role="group" aria-label={sentence ? `${t("ov.health.chart")}: ${sentence}` : t("ov.health.chart")}>
        {byHour.map((n, h) => (
          <span key={h} class="hour">
            <meter min={0} max={max} value={n} aria-label={t("ov.health.hour", { hour: h, n })} />
          </span>
        ))}
      </div>
      <div class="hours-scale muted tabular" aria-hidden="true">
        <span>00</span>
        <span>06</span>
        <span>12</span>
        <span>18</span>
        <span>23</span>
      </div>
    </>
  );
}

/** "Здоровье VPN за неделю": drops with the week before, the average pause, closings, the hours chart and what follows from it. */
export function HealthCard({ stats, failoverOn }: { stats: StatsData; failoverOn: boolean }) {
  const lang = getLang();
  const sentence = busiestSentence(stats.byHour);
  return (
    <section aria-labelledby="h-health" class="block" id="health">
      <h2 id="h-health">{t("ov.health.title")}</h2>
      <div class="health-nums tabular">
        <div>
          <div class="stat-num" id="health-drops">
            {stats.drops}
          </div>
          <div class="muted">{dropsLabel(stats, lang)}</div>
        </div>
        <div>
          <div class="stat-num" id="health-pause">
            {pauseText(stats.avgPauseMs, lang)}
          </div>
          <div class="muted">{t("ov.health.pause")}</div>
        </div>
        <div>
          <div class="stat-num" id="health-closed">
            {stats.closed}
          </div>
          <div class="muted">{t("ov.health.closed")}</div>
        </div>
      </div>
      <Hours byHour={stats.byHour} />
      {stats.drops === 0 ? (
        <p class="text2">{t("ov.health.none")}</p>
      ) : (
        sentence && (
          <p class="text2" id="health-sentence">
            {sentence}
            {dropsCluster(stats) && !failoverOn && <> {t("ov.health.failover")}</>}
          </p>
        )
      )}
    </section>
  );
}

const FILTERS = {
  all: [] as HistoryKind[],
  drops: ["tunnel_down", "tunnel_up"] as HistoryKind[],
  pauses: ["frozen", "freeze_failed", "resumed"] as HistoryKind[],
  closed: ["closed"] as HistoryKind[],
  leaks: ["leak"] as HistoryKind[],
  switches: ["failover", "profile"] as HistoryKind[],
};
type Filter = keyof typeof FILTERS;

/** The event's second line: who it concerned and why. */
function detail(e: HistoryEvent, lang: Lang, hide: boolean): string {
  const parts: string[] = [];
  if (e.apps?.length) parts.push(e.apps.join(", "));
  if (e.group && !e.apps?.length) parts.push(t("hist.group", { name: e.group }));
  if (e.kind === "leak" && e.reason) parts.push(t(`hist.leak.${e.reason}`) || e.reason);
  else if ((e.kind === "frozen" || e.kind === "closed" || e.kind === "freeze_failed") && e.reason) parts.push(reasonText(e.reason, formatClock(e.at, lang)));
  if (e.kind === "failover" && e.exit) parts.push(hide ? "•••" : e.exit);
  return parts.filter(Boolean).join(". ");
}

/** Статистика и история: the week's health, then the events, newest first, with filters by kind. */
export function History({ snap }: { snap: Snapshot }) {
  const now = useNow();
  const lang = getLang();
  const [filter, setFilter] = useState<Filter>("all");
  // The list is read when the screen opens and again when a group's state changes (a drop, a pause, a close).
  const key = snap.protection?.groups.map((g) => g.state).join(",") ?? "";
  useEffect(() => {
    void store.loadHistory();
    void store.loadStats();
  }, [key]);
  const all = snap.history;
  const shown = (all ?? [])
    .filter((e) => filter === "all" || FILTERS[filter].includes(e.kind))
    .slice()
    .sort((a, b) => Date.parse(b.at) - Date.parse(a.at));
  return (
    <>
      <div class="page-head">
        <h1>{t("hist.title")}</h1>
      </div>
      <p class="muted page-lead">{t("hist.lead")}</p>
      {snap.stats && <HealthCard stats={snap.stats} failoverOn={!!snap.settings?.protection?.failover.enabled} />}
      {all && (
        <>
          <div class="chips filters" role="group" aria-label={t("hist.filter")}>
            {(Object.keys(FILTERS) as Filter[]).map((f) => (
              <button key={f} class="filter" id={`filter-${f}`} aria-pressed={filter === f} onClick={() => setFilter(f)}>
                {t(`hist.filter.${f}`)}
              </button>
            ))}
          </div>
          {shown.length === 0 ? (
            <p class="empty" id="history-empty">
              {t(all.length === 0 ? "hist.empty" : "hist.empty.filtered")}
            </p>
          ) : (
            <ol class="events" aria-label={t("hist.list")} id="history-list">
              {shown.map((e) => {
                const more = detail(e, lang, !!snap.settings?.ui.hideIP);
                return (
                  <li key={`${e.at}-${e.kind}-${e.group ?? ""}`} class="event" data-kind={e.kind}>
                    <time class="event-time muted tabular" dateTime={e.at}>
                      {formatWhen(e.at, now, lang)}
                    </time>
                    <div>
                      <div class="event-title">
                        {t(`hist.ev.${e.kind}`)}
                        {!!e.durMs && <span class="muted tabular"> {t("hist.dur", { d: pauseText(e.durMs, lang) })}</span>}
                        {e.safe && <span class="muted event-safe"> {t("hist.safe")}</span>}
                      </div>
                      {more && <div class="muted">{more}</div>}
                    </div>
                  </li>
                );
              })}
            </ol>
          )}
        </>
      )}
    </>
  );
}
