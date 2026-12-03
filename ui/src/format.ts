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
