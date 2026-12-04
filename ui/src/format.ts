// Number, speed, time and country formatting. Pure functions: the language is
// an argument so the tests need no page state.

export type Lang = "ru" | "en";

const SPEED_UNITS: Record<Lang, string[]> = {
  ru: ["Б/с", "КБ/с", "МБ/с", "ГБ/с"],
  en: ["B/s", "KB/s", "MB/s", "GB/s"],
};

/** Bytes per second as "3,2 МБ/с" / "3.2 MB/s": 1024 steps, one decimal below 10. */
export function formatSpeed(bytesPerSec: number, lang: Lang): string {
  let v = Math.max(0, Number.isFinite(bytesPerSec) ? bytesPerSec : 0);
  let u = 0;
  while (v >= 1000 && u < 3) {
    v /= 1024;
    u++;
  }
  const digits = u > 0 && v < 10 ? 1 : 0;
  const n = new Intl.NumberFormat(lang, { maximumFractionDigits: digits, minimumFractionDigits: 0 }).format(v);
  return `${n} ${SPEED_UNITS[lang][u]}`;
}

const DURATION_UNITS: Record<Lang, { d: string; h: string; m: string }> = {
  ru: { d: "д", h: "ч", m: "мин" },
  en: { d: "d", h: "h", m: "min" },
};

/** A duration in ms as "12 ч 40 мин", "1 д 2 ч" or "5 мин"; seconds are dropped. */
export function formatDuration(ms: number, lang: Lang): string {
  const total = Math.max(0, Math.floor((Number.isFinite(ms) ? ms : 0) / 60_000));
  const u = DURATION_UNITS[lang];
  const days = Math.floor(total / 1440);
  const hours = Math.floor((total % 1440) / 60);
  const mins = total % 60;
  if (days > 0) return `${days} ${u.d} ${hours} ${u.h}`;
  if (hours > 0) return `${hours} ${u.h} ${mins} ${u.m}`;
  return `${mins} ${u.m}`;
}

/** The country name for an ISO 3166 code in the UI language; "" when unknown. */
export function countryName(code: string, lang: Lang): string {
  if (!/^[A-Za-z]{2}$/.test(code)) return "";
  try {
    return new Intl.DisplayNames([lang], { type: "region", fallback: "none" }).of(code.toUpperCase()) ?? "";
  } catch {
    return "";
  }
}

const BYTE_UNITS: Record<Lang, string[]> = {
  ru: ["Б", "КБ", "МБ", "ГБ", "ТБ"],
  en: ["B", "KB", "MB", "GB", "TB"],
};

/** A size in bytes as "38,4 ГБ" / "38.4 GB": 1024 steps, one decimal below 10 and for GB. */
export function formatBytes(bytes: number, lang: Lang): string {
  let v = Math.max(0, Number.isFinite(bytes) ? bytes : 0);
  let u = 0;
  while (v >= 1000 && u < 4) {
    v /= 1024;
    u++;
  }
  const digits = u >= 3 || (u > 0 && v < 10) ? 1 : 0;
  const n = new Intl.NumberFormat(lang, { maximumFractionDigits: digits, minimumFractionDigits: 0 }).format(v);
  return `${n} ${BYTE_UNITS[lang][u]}`;
}

function parts(iso: string, now: number, lang: Lang, timeZone?: string) {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return undefined;
  const year = (x: Date) => new Intl.DateTimeFormat("en", { year: "numeric", timeZone }).format(x);
  const day = (x: Date) => new Intl.DateTimeFormat("en", { dateStyle: "short", timeZone }).format(x);
  const sameYear = year(d) === year(new Date(now));
  const date = new Intl.DateTimeFormat(lang === "en" ? "en-GB" : lang, { day: "numeric", month: "long", year: sameYear ? undefined : "numeric", timeZone }).format(d);
  const time = new Intl.DateTimeFormat(lang, { hour: "2-digit", minute: "2-digit", hourCycle: "h23", timeZone }).format(d);
  return { date, time, today: day(d) === day(new Date(now)) };
}

/** "14 января" (the year only when it is not this one); "" for a date nobody can read. */
export function formatDate(iso: string, now: number, lang: Lang, timeZone?: string): string {
  return parts(iso, now, lang, timeZone)?.date.replace(/\s?г\.$/, "") ?? "";
}

/** "сегодня в 15:02" / "30 ноября в 15:02"; "" for a date nobody can read. */
export function formatWhen(iso: string, now: number, lang: Lang, timeZone?: string): string {
  const p = parts(iso, now, lang, timeZone);
  if (!p) return "";
  const at = lang === "ru" ? "в" : "at";
  const day = p.today ? (lang === "ru" ? "сегодня" : "today") : p.date.replace(/\s?г\.$/, "");
  return `${day} ${at} ${p.time}`;
}

/** "21:41": the time of day in 24-hour form; "" for a date nobody can read. */
export function formatClock(iso: string, lang: Lang, timeZone?: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "";
  return new Intl.DateTimeFormat(lang, { hour: "2-digit", minute: "2-digit", hourCycle: "h23", timeZone }).format(d);
}
