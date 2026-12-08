// What the Overview says about the last week's tunnel health: pure functions
// over GET stats, so the sentences are tested without a page.
import { formatDuration, type Lang } from "./format";
import { pluralForm } from "./protectionEdit";
import { t } from "./i18n";
import type { Stats } from "./types";

/** The busiest run of hours (to is exclusive), at most four wide; undefined with fewer than two drops. */
export function busiestWindow(byHour: readonly number[]): { from: number; to: number; share: number } | undefined {
  const total = byHour.reduce((a, b) => a + b, 0);
  if (total < 2) return undefined;
  let peak = 0;
  for (let h = 1; h < byHour.length; h++) if (byHour[h] > byHour[peak]) peak = h;
  let from = peak;
  let to = peak + 1;
  const near = (h: number) => h >= 0 && h < byHour.length && byHour[h] * 2 >= byHour[peak];
  // A neighbour joins when it holds at least half of the peak; the larger one first, up to four hours.
  while (to - from < 4) {
    const l = near(from - 1) ? byHour[from - 1] : -1;
    const r = near(to) ? byHour[to] : -1;
    if (l < 0 && r < 0) break;
    if (r >= l) to++;
    else from--;
  }
  let inside = 0;
  for (let h = from; h < to; h++) inside += byHour[h];
  return { from, to, share: inside / total };
}

function dayPart(hour: number): string {
  return hour < 5 ? "night" : hour < 12 ? "morning" : hour < 18 ? "day" : "evening";
}

/** "Чаще всего туннель падает с 8 до 10 утра."; "" when drops show no pattern. */
export function busiestSentence(byHour: readonly number[]): string {
  const w = busiestWindow(byHour);
  if (!w) return "";
  return t("stats.busiest", { from: w.from, to: w.to % 24, part: t(`stats.part.${dayPart(w.from)}`) });
}

/** Drops cluster when three or more fall into one short window and make up most of the week's drops. */
export function dropsCluster(stats: Stats): boolean {
  const w = busiestWindow(stats.byHour);
  return !!w && w.share >= 0.6 && stats.byHour.slice(w.from, w.to).reduce((a, b) => a + b, 0) >= 3;
}

/** The caption under the drop count: "падения, неделей раньше 9". */
export function dropsLabel(stats: Stats, lang: Lang): string {
  return t(`stats.drops.${pluralForm(stats.drops, lang)}`, { prev: stats.dropsPrevWeek });
}

/** "6 с" under a minute, else "2 мин" / "1 ч 5 мин". */
export function pauseText(ms: number, lang: Lang): string {
  const s = Math.round(Math.max(0, ms) / 1000);
  return s < 60 ? t("stats.sec", { n: s }) : formatDuration(ms, lang);
}
