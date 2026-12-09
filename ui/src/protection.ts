// What the popup says about app protection: pure functions over the daemon's
// protection view, so the texts are tested without a page.
import { countryName, formatDuration, type Lang } from "./format";
import { getLang, t } from "./i18n";
import type { AppView, GroupView, ProtectionRule, ProtectionView } from "./types";

export type Tone = "ok" | "muted" | "warn";

/** "1 процесс / 3 процесса / 5 процессов" (Russian), "1 process / 3 processes". */
export function processes(n: number, lang: Lang): string {
  if (lang === "en") return t(n === 1 ? "protect.proc.one" : "protect.proc.many", { n });
  const m10 = n % 10;
  const m100 = n % 100;
  const form = m10 === 1 && m100 !== 11 ? "one" : m10 >= 2 && m10 <= 4 && (m100 < 12 || m100 > 14) ? "few" : "many";
  return t(`protect.proc.${form}`, { n });
}

/** One app row: the text on the right and its tone. */
export function appRow(app: AppView, lang: Lang = getLang()): { text: string; tone: Tone } {
  const count = app.procs > 1 ? `, ${processes(app.procs, lang)}` : "";
  // A running app whose connections go around the proxy is not protected (D4);
  // a frozen one is stopped, so it stays "paused".
  const status = app.status === "running" && app.bypass ? "bypass" : app.status;
  switch (status) {
    case "running":
      return { text: t("protect.app.running") + count, tone: "ok" };
    case "frozen":
      return { text: t("protect.app.frozen") + count, tone: "warn" };
    case "closed":
      return { text: t("protect.app.closed"), tone: "muted" };
    case "elevated":
      return { text: t("protect.app.elevated"), tone: "warn" };
    case "bypass":
      return { text: t("protect.app.bypass"), tone: "warn" };
    case "freeze_failed":
      return { text: t("protect.app.freeze_failed"), tone: "warn" };
    case "cut":
      return { text: t("protect.app.cut"), tone: "ok" };
    case "proxy_only":
      return { text: t("protect.app.proxy_only"), tone: "ok" };
    case "needs_devtools":
      return { text: t("protect.app.needs_devtools"), tone: "warn" };
    case "not_blockable_args":
      return { text: t("protect.app.not_blockable_args"), tone: "warn" };
    case "close_pending":
      return { text: t("protect.app.close_pending"), tone: "warn" };
    default:
      return { text: t("protect.app.not_running"), tone: "muted" };
  }
}

/** The groups that are frozen now (state "suspect"). */
export function frozenGroups(v: ProtectionView | undefined): GroupView[] {
  return v?.groups.filter((g) => g.state === "suspect") ?? [];
}

/**
 * The groups whose network is cut and nothing is frozen: nothing counts down
 * for them (OnProblem "block"), so they get the cut popup, not the paused one.
 */
export function cutOnlyGroups(v: ProtectionView | undefined): GroupView[] {
  return frozenGroups(v).filter((g) => g.isolation === "cut");
}

/** The popup for a cut group: every group that is held is cut only, none frozen. */
export function onlyCut(v: ProtectionView | undefined): boolean {
  const held = frozenGroups(v);
  return held.length > 0 && held.every((g) => g.isolation === "cut");
}

/** Why a group's network could not be cut, in words; "" when it could, or for a code nobody wrote text for. */
export function cutErrorText(code: string | undefined): string {
  return code ? t(`protect.cutError.${code}`) : "";
}

const SEC_FORMS: Record<Lang, [string, string, string]> = {
  ru: ["секунда", "секунды", "секунд"],
  en: ["second", "seconds", "seconds"],
};

/** The close countdown: whole seconds left (rounded up), with the word that agrees; m:ss from 100 seconds. */
export function formatCountdown(closeAt: string, now: number, lang: Lang): { value: string; unit: string } {
  const at = Date.parse(closeAt);
  const left = Number.isNaN(at) ? 0 : Math.max(0, Math.ceil((at - now) / 1000));
  if (left >= 100) {
    const s = left % 60;
    return { value: `${Math.floor(left / 60)}:${s < 10 ? "0" : ""}${s}`, unit: t("protect.countdown.min") };
  }
  const [one, few, many] = SEC_FORMS[lang];
  let unit = many;
  if (lang === "en") unit = left === 1 ? one : few;
  else if (left % 10 === 1 && left % 100 !== 11) unit = one;
  else if (left % 10 >= 2 && left % 10 <= 4 && (left % 100 < 12 || left % 100 > 14)) unit = few;
  return { value: String(left), unit };
}

/** "Германия, Нидерланды", "только через туннель Zatvor", "свои адреса". */
export function ruleText(rule: ProtectionRule, lang: Lang): string {
  const parts: string[] = [];
  if (rule.tunnelOnly) parts.push(t("protect.rule.tunnel"));
  const countries = rule.countries.map((c) => countryName(c, lang) || c.toUpperCase());
  if (countries.length > 0) parts.push(countries.join(", "));
  if (rule.cidrs.length > 0) {
    const own = t("protect.rule.cidrs");
    if (countries.length > 0 && !rule.tunnelOnly) return `${countries.join(", ")} ${t("protect.rule.and")} ${own}`;
    parts.push(own);
  }
  return parts.length > 0 ? parts.join(", ") : t("protect.rule.nothing");
}

/** Why a group is frozen, in words; "" for a code nobody wrote text for. */
export function reasonText(reason: string, time: string): string {
  return t(`protect.reason.${reason}`, { time });
}

export function reasonHint(reason: string): string {
  return t(`protect.reason.${reason}.hint`);
}

/** A protection warning's line; "" for an unknown code. */
export function warningText(code: string): string {
  return t(`protect.warning.${code}`);
}

/** "IPv6 нет, DNS через туннель" from the checks; "" while nothing is known. */
export function checksLine(c: ProtectionView["checks"]): string {
  const known = (s: string | undefined) => s === "ok" || s === "bad" || s === "none";
  const parts: string[] = [];
  if (known(c.ipv6.status)) parts.push(t(`protect.checks.ipv6.${c.ipv6.status}`));
  if (known(c.dnsConfig.status) && c.dnsConfig.status !== "none") parts.push(t(`protect.checks.dns.${c.dnsConfig.status}`));
  return parts.join(", ");
}

/** "40 с" under a minute, else "2 мин" / "1 ч 5 мин". */
export function formatAgo(ms: number, lang: Lang): string {
  const s = Math.max(0, Math.floor(ms / 1000));
  return s < 60 ? t("protect.ago.sec", { n: s }) : formatDuration(ms, lang);
}

/** The protection-only mode is on: another client holds the tunnel, Zatvor only checks and protects. */
export function protectionOnly(v: ProtectionView | undefined): boolean {
  return !!v?.enabled && v.mode === "protection-only";
}

/**
 * "Проверить" works: through our connected tunnel, or, in the protection-only
 * mode, on the system path whatever our tunnel does (there is none).
 */
export function canCheck(phase: string | undefined, v: ProtectionView | undefined, checking: boolean): boolean {
  if (checking) return false;
  return phase === "connected" || protectionOnly(v);
}

/**
 * Some group probes by itself: one of its apps runs (checking, ok, suspect).
 * Without one the protection-only hero has no address until "Проверить".
 */
export function anyProbing(v: ProtectionView | undefined): boolean {
  return !!v?.groups.some((g) => g.state === "checking" || g.state === "ok" || g.state === "suspect");
}
