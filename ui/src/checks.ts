// The panel's checks as rows: what each check found, in words and as a tone.
// Pure functions over the daemon's protection view (and the engine's own check
// when there is no view), so every text is tested without a page. A check that
// has not run, or could not tell, is "unknown": grey, never green (K13).
import { countryName, type Lang } from "./format";
import { t } from "./i18n";
import { countryFrom, shown } from "./protectionEdit";
import type { CheckView, EngineState, HelperStatus, ProtectionView, TraceView } from "./types";

export type CheckTone = "ok" | "warn" | "bad" | "unknown" | "info";

export interface CheckRow {
  host: string;
  text: string;
}

export interface CheckItem {
  id: "route" | "ipv4" | "ipv6" | "tz" | "dns" | "helper";
  title: string;
  text: string;
  tone: CheckTone;
  /** When the daemon last ran it; undefined when it never did. */
  at?: string;
  /** Per-service detail lines the Проверка screen adds under the row. */
  rows?: CheckRow[];
}

/** [country, Russian name] of the common IANA zones, to tell whether the computer's clock matches the exit country. */
const ZONES: Record<string, [string, string]> = {
  "Europe/Moscow": ["RU", "Москва"],
  "Europe/Kaliningrad": ["RU", "Калининград"],
  "Europe/Samara": ["RU", "Самара"],
  "Asia/Yekaterinburg": ["RU", "Екатеринбург"],
  "Asia/Omsk": ["RU", "Омск"],
  "Asia/Novosibirsk": ["RU", "Новосибирск"],
  "Asia/Krasnoyarsk": ["RU", "Красноярск"],
  "Asia/Irkutsk": ["RU", "Иркутск"],
  "Asia/Vladivostok": ["RU", "Владивосток"],
  "Europe/Amsterdam": ["NL", "Амстердам"],
  "Europe/Berlin": ["DE", "Берлин"],
  "Europe/London": ["GB", "Лондон"],
  "Europe/Paris": ["FR", "Париж"],
  "Europe/Madrid": ["ES", "Мадрид"],
  "Europe/Rome": ["IT", "Рим"],
  "Europe/Warsaw": ["PL", "Варшава"],
  "Europe/Kyiv": ["UA", "Киев"],
  "Europe/Minsk": ["BY", "Минск"],
  "Europe/Helsinki": ["FI", "Хельсинки"],
  "Europe/Stockholm": ["SE", "Стокгольм"],
  "Europe/Zurich": ["CH", "Цюрих"],
  "Europe/Vienna": ["AT", "Вена"],
  "Europe/Prague": ["CZ", "Прага"],
  "Europe/Istanbul": ["TR", "Стамбул"],
  "Europe/Riga": ["LV", "Рига"],
  "Europe/Vilnius": ["LT", "Вильнюс"],
  "Europe/Tallinn": ["EE", "Таллин"],
  "Europe/Bucharest": ["RO", "Бухарест"],
  "Europe/Sofia": ["BG", "София"],
  "Europe/Belgrade": ["RS", "Белград"],
  "Europe/Dublin": ["IE", "Дублин"],
  "Europe/Lisbon": ["PT", "Лиссабон"],
  "Asia/Almaty": ["KZ", "Алматы"],
  "Asia/Tbilisi": ["GE", "Тбилиси"],
  "Asia/Yerevan": ["AM", "Ереван"],
  "Asia/Tashkent": ["UZ", "Ташкент"],
  "Asia/Dubai": ["AE", "Дубай"],
  "Asia/Tokyo": ["JP", "Токио"],
  "Asia/Singapore": ["SG", "Сингапур"],
  "Asia/Hong_Kong": ["HK", "Гонконг"],
  "America/New_York": ["US", "Нью-Йорк"],
  "America/Chicago": ["US", "Чикаго"],
  "America/Denver": ["US", "Денвер"],
  "America/Los_Angeles": ["US", "Лос-Анджелес"],
  "America/Toronto": ["CA", "Торонто"],
};

/** The zone's name for the screen: "Москва", or the city of an IANA name ("Los Angeles"). */
export function zoneName(zone: string, lang: Lang): string {
  const known = ZONES[zone];
  if (known && lang === "ru") return known[1];
  return (zone.split("/").pop() ?? zone).replace(/_/g, " ");
}

/** The country a known zone belongs to; "" for a zone this table does not know. */
export function zoneCountry(zone: string): string {
  return ZONES[zone]?.[0] ?? "";
}

const none = (c: CheckView | undefined): c is undefined => !c;
const known = (s: string | undefined): s is "ok" | "bad" => s === "ok" || s === "bad";
const ran = (at: string | undefined): string | undefined => (at && Date.parse(at) > Date.parse("2000-01-01") ? at : undefined);
const place = (code: string | undefined, lang: Lang) => (code ? countryName(code, lang) || code.toUpperCase() : "");

function unknownItem(id: CheckItem["id"], at?: string): Pick<CheckItem, "id" | "title" | "text" | "tone" | "at"> {
  return { id, title: t(`chk.${id === "ipv4" ? "ipv4" : id}`), text: t("chk.unknown"), tone: "unknown", at: ran(at) };
}

function routeItem(p: ProtectionView | undefined, lang: Lang, hide: boolean): CheckItem {
  const traces: TraceView[] = p?.checks.route ?? [];
  const at = traces.map((r) => r.at).sort().pop();
  const base = unknownItem("route", at);
  if (traces.length === 0) return base;
  const rows = traces.map((r) => ({
    host: r.host,
    text:
      r.status === "ok" || r.status === "bad"
        ? [shown(r.ip ?? "", hide), place(r.country, lang), t(`chk.route.path.${r.path}`)].filter(Boolean).join(", ")
        : t("chk.unknown"),
  }));
  const bad = traces.find((r) => r.status === "bad");
  if (bad) {
    const ip = shown(bad.ip ?? "", hide);
    return { ...base, rows, tone: "bad", text: ip ? t("chk.route.bad", { ip }) : t("chk.route.bad.noip") };
  }
  if (traces.every((r) => r.status === "ok")) {
    const first = traces[0];
    const ip = shown(first.ip ?? "", hide);
    const country = place(first.country, lang);
    return { ...base, rows, tone: "ok", text: !ip ? t("chk.route.ok.noc", { ip: country }) : country ? t("chk.route.ok", { ip, country }) : t("chk.route.ok.noc", { ip }) };
  }
  return { ...base, rows };
}

function ipv4Item(p: ProtectionView | undefined, st: EngineState | undefined, hide: boolean, lang: Lang): CheckItem {
  const c = p?.checks.tunnel;
  // Without a protection view the engine's own tunnel check is all there is.
  const status = c ? c.status : st?.check.status;
  const at = c ? c.at : st?.check.at;
  const ip = c ? c.value : st?.check.ipv4;
  const base = unknownItem("ipv4", at);
  if (status === "bad") return { ...base, tone: "bad", text: t("chk.ipv4.bad") };
  if (status !== "ok") return base;
  const count = c?.agree && c.total ? t("chk.ipv4.ok", { agree: c.agree, total: c.total }) : t("chk.ipv4.ok.nocount");
  const answers = c?.answers ?? [];
  if (answers.length > 0) {
    // Every service's answer counts (one that saw another country is a leak
    // for protection), so each is shown, and a country that differs is a warning.
    const rows = answers.map((a) => ({ host: a.service, text: [shown(a.value, hide), place(a.country, lang)].filter(Boolean).join(", ") }));
    const countries = new Set(answers.map((a) => (a.country ?? "").toUpperCase()));
    if (countries.size > 1) {
      const odd = answers.find((a) => (a.country ?? "").toUpperCase() !== (c?.country ?? "").toUpperCase());
      const where = odd ? place(odd.country, lang) || t("chk.ipv4.nocountry") : "";
      return { ...base, tone: "warn", rows, text: t("chk.ipv4.mixed", { service: odd?.service ?? "", where }) };
    }
    return { ...base, tone: "ok", text: count, rows };
  }
  return { ...base, tone: "ok", text: count, rows: ip ? [{ host: "", text: t("chk.ipv4.value", { ip: shown(ip, hide) }) }] : undefined };
}

function ipv6Item(p: ProtectionView | undefined): CheckItem {
  const c = p?.checks.ipv6;
  const base = unknownItem("ipv6", c?.at);
  if (none(c)) return base;
  if (c.status === "ok") return { ...base, tone: "ok", text: t("chk.ipv6.ok") };
  if (c.status === "none") return { ...base, tone: "ok", text: t("chk.ipv6.none") };
  if (c.status === "bad") return { ...base, tone: "bad", text: t("chk.ipv6.bad") };
  return base;
}

function tzItem(p: ProtectionView | undefined, lang: Lang): CheckItem {
  const c = p?.checks.timeZone;
  const base = unknownItem("tz", c?.at);
  const zone = c?.status === "ok" ? c.value || c.country || "" : "";
  if (!zone) return base;
  const exit = p?.checks.tunnel.status === "ok" ? p.checks.tunnel.country : undefined;
  const home = zoneCountry(zone);
  const name = zoneName(zone, lang);
  // Without a country on both sides the clock can only be shown, not judged.
  if (!exit || !home) return { ...base, tone: "info", text: t("chk.tz.info", { zone: name }) };
  if (home.toUpperCase() === exit.toUpperCase()) return { ...base, tone: "ok", text: t("chk.tz.ok", { zone: name }) };
  return { ...base, tone: "warn", text: t("chk.tz.warn", { zone: name, country: countryFrom(exit, lang) }) };
}

function dnsItem(p: ProtectionView | undefined, hide: boolean, lang: Lang): CheckItem {
  if (p?.mode === "protection-only") return resolverItem(p, hide, lang);
  const cfg = p?.checks.dnsConfig;
  const base = unknownItem("dns", cfg?.at);
  if (none(cfg) || !known(cfg.status)) return base;
  if (cfg.status === "bad") return { ...base, tone: "bad", text: t("chk.dns.bad") };
  if (p?.warnings.includes("dns_resolver")) {
    const ip = p.checks.dns.value;
    return { ...base, tone: "warn", text: t("chk.dns.warn", { resolver: ip ? t("chk.dns.resolver", { ip: shown(ip, hide) }) : "" }) };
  }
  return { ...base, tone: "ok", text: t("chk.dns.ok") };
}

/**
 * DNS in the protection-only mode: another client's DNS routing cannot be
 * read, so the row is the resolver check alone (whoami.akamai.net, the DNS
 * server Windows uses): its address and country against the exit country.
 * A warning at most, never bad.
 */
function resolverItem(p: ProtectionView, hide: boolean, lang: Lang): CheckItem {
  const c = p.checks.dns;
  const base = unknownItem("dns", c?.at);
  if (none(c) || c.status !== "ok" || !c.value) return base;
  const server = [shown(c.value, hide), place(c.country, lang)].filter(Boolean).join(", ");
  const exit = p.checks.tunnel.status === "ok" ? p.checks.tunnel.country : undefined;
  if (exit && c.country && exit.toUpperCase() !== c.country.toUpperCase()) {
    return { ...base, tone: "warn", text: t("chk.dns.only.warn", { server, exit: place(exit, lang) }), rows: [{ host: "", text: t("chk.dns.only.hint") }] };
  }
  return { ...base, tone: "ok", text: t("chk.dns.only.ok", { server }) };
}

/** The five checks in the order of the Overview card. */
export function buildChecks(p: ProtectionView | undefined, st: EngineState | undefined, lang: Lang, hide: boolean): CheckItem[] {
  return [routeItem(p, lang, hide), ipv4Item(p, st, hide, lang), ipv6Item(p), tzItem(p, lang), dnsItem(p, hide, lang)];
}

/**
 * The «Служба Затвора» row of Проверка: whether the privileged service that cuts
 * an app's network is working. Not a verdict on the address, so a missing
 * service is a note (not installed; "portable version" only when the daemon says
 * so with reason safe_mode) or a warning (installed but not answering), never "bad".
 */
export function helperItem(h: HelperStatus | undefined): CheckItem {
  const state = h?.state ?? "absent";
  const tone: CheckTone = state === "ok" ? "ok" : state === "absent" ? "info" : "warn";
  const text =
    state === "ok" && h?.version
      ? t("chk.helper.ok.version", { version: h.version })
      : state === "absent" && h?.reason === "safe_mode"
        ? t("chk.helper.absent.safe_mode")
        : t(`chk.helper.${state}`);
  return { id: "helper", title: t("chk.helper"), text, tone, at: undefined };
}
