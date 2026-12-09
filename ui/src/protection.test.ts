import { beforeEach, describe, expect, it } from "vitest";
import { setLang } from "./i18n";
import { appRow, checksLine, cutErrorText, cutOnlyGroups, onlyCut, formatAgo, formatCountdown, frozenGroups, processes, reasonText, ruleText, warningText } from "./protection";
import { formatClock } from "./format";
import type { AppView, GroupView, ProtectionView } from "./types";

beforeEach(() => setLang("ru"));

const app = (over: Partial<AppView>): AppView => ({ id: "a", name: "Claude", status: "running", procs: 1, ...over });

describe("app row text, Russian", () => {
  beforeEach(() => setLang("ru"));
  it("has a text for every status", () => {
    expect(appRow(app({ status: "running", procs: 1 })).text).toBe("работает");
    expect(appRow(app({ status: "running", procs: 3 })).text).toBe("работает, 3 процесса");
    expect(appRow(app({ status: "not_running", procs: 0 })).text).toBe("не запущен");
    expect(appRow(app({ status: "frozen", procs: 1 })).text).toBe("на паузе");
    expect(appRow(app({ status: "frozen", procs: 3 })).text).toBe("на паузе, 3 процесса");
    expect(appRow(app({ status: "closed", procs: 0 })).text).toBe("закрыт");
    expect(appRow(app({ status: "elevated", procs: 1 })).text).toBe("не защищён: запущен от администратора");
    expect(appRow(app({ status: "bypass", procs: 1 })).text).toBe("не защищён: идёт мимо прокси");
    expect(appRow(app({ status: "freeze_failed", procs: 2 })).text).toBe("не удалось поставить на паузу");
  });
  it("a running app that goes around the proxy is not protected, a frozen one stays frozen", () => {
    expect(appRow(app({ status: "running", bypass: true })).text).toBe("не защищён: идёт мимо прокси");
    expect(appRow(app({ status: "frozen", bypass: true, procs: 2 })).text).toBe("на паузе, 2 процесса");
  });
  it("tones", () => {
    expect(appRow(app({ status: "running" })).tone).toBe("ok");
    expect(appRow(app({ status: "not_running" })).tone).toBe("muted");
    expect(appRow(app({ status: "frozen" })).tone).toBe("warn");
    expect(appRow(app({ status: "elevated" })).tone).toBe("warn");
    expect(appRow(app({ status: "bypass" })).tone).toBe("warn");
    expect(appRow(app({ status: "closed" })).tone).toBe("muted");
  });
  it("an unknown status reads as not running, never as a raw code", () => {
    const r = appRow(app({ status: "weird" as AppView["status"] }));
    expect(r.text).toBe("не запущен");
  });
});

describe("app row text, English", () => {
  beforeEach(() => setLang("en"));
  it("statuses", () => {
    expect(appRow(app({ status: "running", procs: 3 })).text).toBe("running, 3 processes");
    expect(appRow(app({ status: "frozen", procs: 1 })).text).toBe("paused");
    expect(appRow(app({ status: "elevated" })).text).toBe("not protected: runs as administrator");
  });
});

describe("processes plural", () => {
  it("Russian: 1 процесс, 3 процесса, 5 процессов, 11, 21, 22", () => {
    const f = (n: number) => processes(n, "ru");
    expect(f(1)).toBe("1 процесс");
    expect(f(2)).toBe("2 процесса");
    expect(f(3)).toBe("3 процесса");
    expect(f(4)).toBe("4 процесса");
    expect(f(5)).toBe("5 процессов");
    expect(f(11)).toBe("11 процессов");
    expect(f(12)).toBe("12 процессов");
    expect(f(21)).toBe("21 процесс");
    expect(f(22)).toBe("22 процесса");
    expect(f(25)).toBe("25 процессов");
    expect(f(111)).toBe("111 процессов");
  });
  it("English", () => {
    setLang("en");
    expect(processes(1, "en")).toBe("1 process");
    expect(processes(3, "en")).toBe("3 processes");
  });
});

describe("countdown", () => {
  const now = Date.parse("2026-12-03T21:41:00Z");
  const at = (s: number) => new Date(now + s * 1000).toISOString();
  it("seconds with the right word", () => {
    setLang("ru");
    expect(formatCountdown(at(42), now, "ru")).toEqual({ value: "42", unit: "секунды" });
    expect(formatCountdown(at(1), now, "ru")).toEqual({ value: "1", unit: "секунда" });
    expect(formatCountdown(at(5), now, "ru")).toEqual({ value: "5", unit: "секунд" });
    expect(formatCountdown(at(21), now, "ru")).toEqual({ value: "21", unit: "секунда" });
    expect(formatCountdown(at(42), now, "en")).toEqual({ value: "42", unit: "seconds" });
    expect(formatCountdown(at(1), now, "en")).toEqual({ value: "1", unit: "second" });
  });
  it("rounds up, so the last tick is 1 and never a fake 0 before the close", () => {
    expect(formatCountdown(new Date(now + 400).toISOString(), now, "ru").value).toBe("1");
  });
  it("at or past the time it is 0", () => {
    expect(formatCountdown(at(0), now, "ru")).toEqual({ value: "0", unit: "секунд" });
    expect(formatCountdown(at(-5), now, "ru").value).toBe("0");
  });
  it("a long timer is minutes and seconds", () => {
    expect(formatCountdown(at(125), now, "ru")).toEqual({ value: "2:05", unit: "мин" });
  });
  it("an unreadable time is 0", () => {
    expect(formatCountdown("nope", now, "ru").value).toBe("0");
  });
});

describe("clock", () => {
  it("HH:MM in the given zone, 24-hour", () => {
    expect(formatClock("2026-12-03T18:41:00Z", "ru", "Europe/Moscow")).toBe("21:41");
    expect(formatClock("2026-12-03T18:05:00Z", "en", "Europe/Moscow")).toBe("21:05");
    expect(formatClock("nope", "ru")).toBe("");
  });
});

const group = (over: Partial<GroupView>): GroupView => ({
  id: "g", name: "G", state: "ok", since: "2026-12-03T18:00:00Z", reason: "", apps: [], ...over,
});
const view = (groups: GroupView[]): ProtectionView => ({
  enabled: true, mode: "tunnel", groups, trusted: false, canUndo: false, warnings: [],
  checks: { tunnel: ck(), ipv6: ck(), route: [], dns: ck(), dnsConfig: ck(), timeZone: ck() },
});
function ck() {
  return { status: "" as const, at: "", gen: 0 };
}

describe("frozen groups", () => {
  it("only suspect groups count", () => {
    const v = view([group({ id: "a", state: "ok" }), group({ id: "b", state: "suspect" }), group({ id: "c", state: "closed" })]);
    expect(frozenGroups(v).map((g) => g.id)).toEqual(["b"]);
    expect(frozenGroups(undefined)).toEqual([]);
  });
});

describe("rule text", () => {
  it("tunnel only, countries, addresses, nothing", () => {
    expect(ruleText({ tunnelOnly: true, countries: [], cidrs: [] }, "ru")).toBe("только через туннель Zatvor");
    expect(ruleText({ tunnelOnly: false, countries: ["DE", "NL"], cidrs: [] }, "ru")).toBe("Германия, Нидерланды");
    expect(ruleText({ tunnelOnly: false, countries: ["DE"], cidrs: ["203.0.113.0/24"] }, "ru")).toBe("Германия и свои адреса");
    expect(ruleText({ tunnelOnly: false, countries: [], cidrs: ["203.0.113.0/24"] }, "ru")).toBe("свои адреса");
    expect(ruleText({ tunnelOnly: false, countries: [], cidrs: [] }, "ru")).toBe("ничего не разрешено");
    setLang("en");
    expect(ruleText({ tunnelOnly: true, countries: ["DE"], cidrs: [] }, "en")).toBe("only through the Zatvor tunnel, Germany");
  });
});

describe("reasons and warnings never show a raw code", () => {
  it("unknown ones are empty text", () => {
    setLang("ru");
    expect(reasonText("tunnel_down", "21:41")).toBe("Туннель упал в 21:41");
    expect(reasonText("brand_new_reason", "21:41")).toBe("");
    expect(warningText("giveup")).not.toBe("");
    expect(warningText("brand_new_warning")).toBe("");
  });
});

describe("checks line and ago", () => {
  const c = (ipv6: string, dnsConfig: string) => {
    const v = view([]).checks;
    return { ...v, ipv6: { ...v.ipv6, status: ipv6 as never }, dnsConfig: { ...v.dnsConfig, status: dnsConfig as never } };
  };
  it("IPv6 none and DNS ok", () => {
    setLang("ru");
    expect(checksLine(c("none", "ok"))).toBe("IPv6 нет, DNS через туннель");
    expect(checksLine(c("bad", "bad"))).toBe("IPv6 мимо туннеля, DNS мимо туннеля");
    expect(checksLine(c("", ""))).toBe("");
    expect(checksLine(c("unknown", "unknown"))).toBe("");
    setLang("en");
    expect(checksLine(c("none", "ok"))).toBe("no IPv6, DNS through the tunnel");
  });
  it("ago", () => {
    setLang("ru");
    expect(formatAgo(40_000, "ru")).toBe("40 с");
    expect(formatAgo(125_000, "ru")).toBe("2 мин");
  });
});

describe("network blocks (stage 3a)", () => {
  const grp = (over: Partial<GroupView>): GroupView => ({ id: "g", name: "G", state: "suspect", since: "2026-12-08T10:00:00Z", reason: "tunnel_down", apps: [], ...over });
  const view = (groups: GroupView[]) => ({ enabled: true, mode: "tunnel", groups }) as ProtectionView;

  it("app rows, Russian", () => {
    setLang("ru");
    expect(appRow(app({ status: "cut" }))).toEqual({ text: "сеть отключена", tone: "ok" });
    expect(appRow(app({ status: "proxy_only" })).text).toBe("только через Затвор");
    expect(appRow(app({ status: "needs_devtools" }))).toEqual({ text: "нужна маршрутизация для инструментов", tone: "warn" });
    expect(appRow(app({ status: "not_blockable_args" })).text).toBe("будет заморожена: выбрана по аргументам");
    expect(appRow(app({ status: "close_pending" })).text).toBe("Не закрылась: ждёт ответа в окне программы");
  });

  it("app rows, English", () => {
    setLang("en");
    expect(appRow(app({ status: "cut" })).text).toBe("network cut");
    expect(appRow(app({ status: "needs_devtools" })).text).toBe("needs routing for developer tools");
  });

  it("the cut popup is for groups that are cut and not frozen, in any mix of cut groups only", () => {
    expect(onlyCut(view([grp({ isolation: "cut" })]))).toBe(true);
    expect(cutOnlyGroups(view([grp({ isolation: "cut" }), grp({ id: "h", state: "ok" })])).map((g) => g.id)).toEqual(["g"]);
    // block+freeze and freeze keep the stage 2 popup
    expect(onlyCut(view([grp({ isolation: "cut+frozen" })]))).toBe(false);
    expect(onlyCut(view([grp({ isolation: "frozen" })]))).toBe(false);
    expect(onlyCut(view([grp({ isolation: "" })]))).toBe(false);
    expect(onlyCut(view([grp({ isolation: "cut" }), grp({ id: "h", isolation: "frozen" })]))).toBe(false);
    expect(onlyCut(view([grp({ isolation: "cut", state: "ok" })]))).toBe(false);
    expect(onlyCut(undefined)).toBe(false);
  });

  it("why the cut failed", () => {
    setLang("ru");
    expect(cutErrorText("helper_unavailable")).toContain("служба Затвора недоступна");
    expect(cutErrorText("")).toBe("");
    expect(cutErrorText(undefined)).toBe("");
  });
});
