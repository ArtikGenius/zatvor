// Texts and the UI language. The catalogs are flat JSON files; the error texts
// (error.<code> and error.<code>.hint) have a Go test that every API code is in.
import en from "./i18n/en.json";
import ru from "./i18n/ru.json";
import type { Lang } from "./format";

export type { Lang };

const catalogs: Record<Lang, Record<string, string>> = { ru, en };
let current: Lang = "en";

/** The language to use: a saved "ru"/"en" wins, else the system's first language (Russian, or English). */
export function pickLang(saved: string | undefined, system: readonly string[]): Lang {
  if (saved === "ru" || saved === "en") return saved;
  return (system[0] ?? "").toLowerCase().split("-")[0] === "ru" ? "ru" : "en";
}

export function setLang(l: Lang): void {
  current = l;
  if (typeof document !== "undefined") document.documentElement.lang = l;
}

export function getLang(): Lang {
  return current;
}

/** A text with {name} placeholders filled in; "" for a key nobody wrote. */
export function t(key: string, vars?: Record<string, string | number>): string {
  const s = catalogs[current][key] ?? catalogs.en[key] ?? "";
  return vars ? s.replace(/\{(\w+)\}/g, (m, k: string) => (k in vars ? String(vars[k]) : m)) : s;
}

/** The human text and the hint for an API error code; unknown codes read as error.internal. */
export function errorText(code: string | undefined): { text: string; hint: string } {
  const known = code !== undefined && catalogs.en[`error.${code}`] !== undefined;
  const k = known ? code : "internal";
  return { text: t(`error.${k}`), hint: t(`error.${k}.hint`) };
}
