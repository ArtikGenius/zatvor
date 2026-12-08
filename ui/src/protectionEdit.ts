// Editing the protection configuration: the checks the panel makes before it
// asks the daemon (which validates again), and the texts of a change's
// consequence. Pure functions, tested without a page.
import { countryName, type Lang } from "./format";
import { t } from "./i18n";
import type { AppRef, CatalogApp, GroupConfig, ProtectionConfig, ProtectionRule } from "./types";

/** What screen-share mode shows instead of an address. */
export const MASK = "•••";

/** An IP or MAC as the screen may show it. */
export function shown(value: string, hide: boolean): string {
  return hide ? MASK : value;
}

/** "one" / "few" / "many" for a count (Russian rules; English has one and many). */
export function pluralForm(n: number, lang: Lang): "one" | "few" | "many" {
  if (lang === "en") return n === 1 ? "one" : "many";
  const m10 = n % 10;
  const m100 = n % 100;
  return m10 === 1 && m100 !== 11 ? "one" : m10 >= 2 && m10 <= 4 && (m100 < 12 || m100 > 14) ? "few" : "many";
}

/** The category order of the catalog lists. */
export const CATEGORIES = ["ai", "work", "freelance", "crypto", "messengers", "browsers"] as const;

/** The catalog name in the UI language. */
export function catalogName(a: CatalogApp, lang: Lang): string {
  return (lang === "en" ? a.nameEn : a.name) || a.name || a.id;
}

/** Catalog apps by category, in CATEGORIES order; empty categories left out, unknown ones last. */
export function byCategory(apps: CatalogApp[]): { category: string; apps: CatalogApp[] }[] {
  const order = [...CATEGORIES, ...apps.map((a) => a.category).filter((c) => !(CATEGORIES as readonly string[]).includes(c))];
  return [...new Set(order)].map((category) => ({ category, apps: apps.filter((a) => a.category === category) })).filter((c) => c.apps.length > 0);
}

/** How a user rule finds the program. */
export type CustomKind = "path" | "exe" | "args";

const MIN_ARGS = 3;

/** One custom program as typed: the AppRef, or the key of the text that says what is wrong. */
export function customApp(kind: CustomKind, raw: string): { app: AppRef } | { error: string } {
  const v = raw.trim();
  if (v === "") return { error: "apps.custom.empty" };
  if (kind === "args" && v.length < MIN_ARGS) return { error: "apps.custom.args.short" };
  if (kind === "exe" && /[\\/]/.test(v)) return { error: "apps.custom.exe.folder" };
  return { app: { [kind]: v } };
}

/** The same app twice in one configuration is not added again. */
export function sameApp(a: AppRef, b: AppRef): boolean {
  return (a.catalog ?? "") === (b.catalog ?? "") && (a.path ?? "") === (b.path ?? "") && (a.exe ?? "") === (b.exe ?? "") && (a.args ?? "") === (b.args ?? "");
}

export function hasApp(cfg: ProtectionConfig, a: AppRef): boolean {
  return cfg.groups.some((g) => g.apps.some((x) => sameApp(x, a)));
}

/** A free group id: "g1", "g2", ... */
export function nextGroupId(groups: { id: string }[]): string {
  const used = new Set(groups.map((g) => g.id));
  for (let i = 1; ; i++) if (!used.has(`g${i}`)) return `g${i}`;
}

export const TUNNEL_ONLY: ProtectionRule = { tunnelOnly: true, countries: [], cidrs: [] };

/** The ids of the groups first run writes; a second run replaces both. */
export const FIRST_RUN_GROUP_IDS = ["ai", "ai-terminal"];

/** First run's groups, under the one rule chosen there: the selected terminal tools in "ai-terminal", the rest in "ai". A terminal tool goes direct unless dev-tools routing is on, and its leak then pauses only its own group, never the desktop apps. An empty group is left out. */
export function firstRunGroups(selected: CatalogApp[], rule: ProtectionRule): GroupConfig[] {
  const group = (id: string, key: string, apps: CatalogApp[]): GroupConfig[] => (apps.length > 0 ? [{ id, name: t(key), apps: apps.map((a) => ({ catalog: a.id })), rule }] : []);
  return [...group("ai", "first.apps.group", selected.filter((a) => !a.terminal)), ...group("ai-terminal", "first.apps.group.terminal", selected.filter((a) => a.terminal))];
}

/** A catalog app's display name, or its id when the catalog is not loaded. */
export function appLabel(a: AppRef, catalog: CatalogApp[], lang: Lang): string {
  if (a.catalog) {
    const c = catalog.find((x) => x.id === a.catalog);
    return c ? catalogName(c, lang) : a.catalog;
  }
  if (a.path) return t("apps.item.path", { v: a.path });
  if (a.exe) return t("apps.item.exe", { v: a.exe });
  return t("apps.item.args", { v: a.args ?? "" });
}

const MIN_PREFIX = { 4: 8, 6: 16 } as const;

/** One address or subnet as typed, as the rule stores it (a bare address gets /32 or /128). */
export function parseAddress(raw: string, family: 4 | 6): { cidr: string; ip: string } | { error: string } {
  const v = raw.trim();
  if (v === "") return { error: "allowed.err.empty" };
  const [host, len, ...rest] = v.split("/");
  if (rest.length > 0 || host === "") return { error: family === 4 ? "allowed.err.addr" : "allowed.err.v6" };
  const v4 = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/.exec(host);
  const isV4 = !!v4 && v4.slice(1).every((o) => Number(o) <= 255 && (o === "0" || !o.startsWith("0")));
  const isV6 = !isV4 && host.includes(":") && validV6(host);
  if (family === 4 && isV6) return { error: "allowed.err.wrongfamily.v6" };
  if (family === 6 && isV4) return { error: "allowed.err.wrongfamily.v4" };
  if ((family === 4 && !isV4) || (family === 6 && !isV6)) return { error: family === 4 ? "allowed.err.addr" : "allowed.err.v6" };
  const max = family === 4 ? 32 : 128;
  let n = max;
  if (len !== undefined) {
    if (!/^\d{1,3}$/.test(len) || Number(len) > max) return { error: family === 4 ? "allowed.err.addr" : "allowed.err.v6" };
    n = Number(len);
    if (n < MIN_PREFIX[family]) return { error: "allowed.err.broad" };
  }
  return { cidr: `${host}/${n}`, ip: host };
}

function validV6(host: string): boolean {
  if (!/^[0-9a-fA-F:.]+$/.test(host)) return false;
  try {
    return new URL(`http://[${host}]/`).hostname !== "";
  } catch {
    return false;
  }
}

/** True for a rule entry that is an IPv6 subnet. */
export function isV6(cidr: string): boolean {
  return cidr.includes(":");
}

/** "из Нидерландов": the country in the genitive for the picker's countries (Intl gives only the nominative). */
const GENITIVE_RU: Record<string, string> = {
  AE: "ОАЭ", AM: "Армении", AT: "Австрии", AU: "Австралии", AZ: "Азербайджана", BE: "Бельгии", BG: "Болгарии", BR: "Бразилии", BY: "Беларуси", CA: "Канады", CH: "Швейцарии", CY: "Кипра", CZ: "Чехии",
  DE: "Германии", DK: "Дании", EE: "Эстонии", ES: "Испании", FI: "Финляндии", FR: "Франции", GB: "Великобритании", GE: "Грузии", GR: "Греции", HK: "Гонконга", HR: "Хорватии", HU: "Венгрии",
  IE: "Ирландии", IL: "Израиля", IN: "Индии", IS: "Исландии", IT: "Италии", JP: "Японии", KG: "Киргизии", KR: "Южной Кореи", KZ: "Казахстана", LT: "Литвы", LU: "Люксембурга", LV: "Латвии",
  MD: "Молдовы", ME: "Черногории", MK: "Северной Македонии", MT: "Мальты", MX: "Мексики", NL: "Нидерландов", NO: "Норвегии", NZ: "Новой Зеландии", PL: "Польши", PT: "Португалии", RO: "Румынии",
  RS: "Сербии", RU: "России", SE: "Швеции", SG: "Сингапура", SI: "Словении", SK: "Словакии", TH: "Таиланда", TR: "Турции", UA: "Украины", US: "США", UZ: "Узбекистана", ZA: "ЮАР",
};

export function countryFrom(code: string, lang: Lang): string {
  const up = code.toUpperCase();
  return (lang === "ru" ? GENITIVE_RU[up] : undefined) ?? (countryName(up, lang) || up);
}

/** The words before a change is saved: what the group's programs will do. */
export function consequence(opts: {
  group: GroupConfig;
  catalog: CatalogApp[];
  lang: Lang;
  kind: "country" | "ipv4" | "ipv6";
  value: string;
  /** The tunnel's current exit, to say "IP ..." when the country is the one in use. */
  exit?: { country?: string; ip?: string };
  hideIP: boolean;
}): string {
  const { group, catalog, lang, kind, value, exit, hideIP } = opts;
  const one = group.apps.length === 1;
  const who = one ? appLabel(group.apps[0], catalog, lang) : group.name;
  const form = one ? "one" : "many";
  if (kind === "country") {
    const name = countryFrom(value, lang);
    const ip = exit?.ip && exit.country?.toUpperCase() === value.toUpperCase() ? t("allowed.cons.ip", { ip: shown(exit.ip, hideIP) }) : "";
    return t(`allowed.cons.country.${form}`, { who, place: name, ip });
  }
  return t(`allowed.cons.addr.${form}`, { who, value: shown(value, hideIP) });
}

/** Countries the picker offers (ISO codes); names come from Intl in the UI language. */
export const COUNTRY_CODES = [
  "AE", "AM", "AT", "AU", "AZ", "BE", "BG", "BR", "BY", "CA", "CH", "CY", "CZ", "DE", "DK", "EE", "ES", "FI", "FR", "GB", "GE", "GR", "HK", "HR", "HU", "IE", "IL", "IN", "IS", "IT", "JP", "KG", "KR", "KZ", "LT", "LU", "LV", "MD", "ME", "MK", "MT", "MX", "NL", "NO", "NZ", "PL", "PT", "RO", "RS", "SE", "SG", "SI", "SK", "TH", "TR", "UA", "US", "UZ", "ZA",
] as const;

/** The picker's options: code and name, by name. */
export function countryOptions(lang: Lang): { code: string; name: string }[] {
  return COUNTRY_CODES.map((code) => ({ code, name: countryName(code, lang) || code })).sort((a, b) => a.name.localeCompare(b.name, lang));
}
