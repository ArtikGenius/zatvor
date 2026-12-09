import { beforeEach, describe, expect, it } from "vitest";
import { buildChecks, helperItem } from "./checks";
import { setLang } from "./i18n";
import type { CheckView, ProtectionView } from "./types";

const at = "2026-12-06T10:00:00Z";
const ck = (status: CheckView["status"], extra: Partial<CheckView> = {}): CheckView => ({ status, at, gen: 1, ...extra });
const view = (checks: Partial<ProtectionView["checks"]> = {}, warnings: string[] = []): ProtectionView => ({
  enabled: true,
  mode: "tunnel",
  groups: [],
  checks: {
    tunnel: ck("ok", { value: "185.12.40.17", country: "NL", agree: 3, total: 3 }),
    ipv6: ck("none"),
    route: [{ host: "claude.ai", path: "proxy", status: "ok", ip: "185.12.40.17", country: "NL", at, gen: 1 }],
    dns: ck("ok", { country: "NL" }),
    dnsConfig: ck("ok"),
    timeZone: ck("ok", { value: "Europe/Moscow" }),
    ...checks,
  },
  trusted: false,
  canUndo: false,
  warnings,
});

const byId = (v: ProtectionView | undefined, hide = false) => Object.fromEntries(buildChecks(v, undefined, "ru", hide).map((c) => [c.id, c]));

describe("checks", () => {
  beforeEach(() => setLang("ru"));

  it("the mockup: four fine, the time zone with a caveat", () => {
    const c = byId(view());
    expect(c.route).toMatchObject({ tone: "ok", text: "Сервисы видят 185.12.40.17, Нидерланды" });
    expect(c.ipv4).toMatchObject({ tone: "ok", text: "3 из 3 сервисов совпали" });
    expect(c.ipv6).toMatchObject({ tone: "ok", text: "На этом компьютере IPv6 нет, утечь нечему" });
    expect(c.tz).toMatchObject({ tone: "warn", text: "Москва при IP из Нидерландов: сайты это видят" });
    expect(c.dns).toMatchObject({ tone: "ok", text: "Домены ИИ-сервисов разрешаются через туннель" });
  });

  it("unknown is grey with 'не удалось проверить', never green (K13)", () => {
    const empty = { status: "" as const, at: "0001-01-01T00:00:00Z", gen: 0 };
    const c = byId(view({ tunnel: empty, ipv6: ck("unknown"), route: [], dns: empty, dnsConfig: ck("unknown"), timeZone: ck("unknown") }));
    for (const item of Object.values(c)) {
      expect(item.tone, item.id).toBe("unknown");
      expect(item.text, item.id).toBe("не удалось проверить");
    }
  });

  it("no protection view and no state: all five unknown", () => {
    for (const item of buildChecks(undefined, undefined, "ru", false)) expect(item.tone).toBe("unknown");
  });

  it("a route with one unanswered service is unknown, with one bad service bad", () => {
    const ok = { host: "claude.ai", path: "proxy", status: "ok" as const, ip: "1.2.3.4", country: "NL", at, gen: 1 };
    expect(byId(view({ route: [ok, { ...ok, host: "chatgpt.com", status: "unknown", ip: undefined }] })).route.tone).toBe("unknown");
    expect(byId(view({ route: [ok, { ...ok, host: "chatgpt.com", status: "bad", ip: "9.9.9.9" }] })).route.tone).toBe("bad");
  });

  it("a count that is missing still reads fine, a bad check reads bad", () => {
    expect(byId(view({ tunnel: ck("ok", { value: "1.2.3.4" }) })).ipv4.text).toBe("Сервисы назвали один и тот же адрес");
    expect(byId(view({ tunnel: ck("bad") })).ipv4).toMatchObject({ tone: "bad", text: "Сервисы назвали разные адреса" });
  });

  it("the clock of the exit country is fine; an unknown zone is only shown", () => {
    expect(byId(view({ timeZone: ck("ok", { value: "Europe/Amsterdam" }) })).tz.tone).toBe("ok");
    expect(byId(view({ timeZone: ck("ok", { value: "Pacific/Chatham" }) })).tz).toMatchObject({ tone: "info", text: "Часовой пояс компьютера: Chatham" });
  });

  it("DNS: a foreign resolver is a caveat, a config leak is bad", () => {
    expect(byId(view({ dns: ck("ok", { value: "8.8.8.8", country: "US" }) }, ["dns_resolver"])).dns).toMatchObject({ tone: "warn", text: "DNS-сервер не в стране выхода, 8.8.8.8" });
    expect(byId(view({ dnsConfig: ck("bad") })).dns.tone).toBe("bad");
  });

  it("screen-share mode hides every address", () => {
    const c = Object.values(byId(view({ dns: ck("ok", { value: "8.8.8.8" }) }, ["dns_resolver"]), true));
    const text = JSON.stringify(c);
    expect(text).not.toMatch(/\d+\.\d+\.\d+\.\d+/);
    expect(text).toContain("•••");
  });

  it("without a protection view the engine's check is the IPv4 row", () => {
    const st = { check: { status: "ok", ipv4: "185.12.40.17", at } } as never;
    expect(buildChecks(undefined, st, "ru", false)[1]).toMatchObject({ tone: "ok" });
  });

  it("each service's answer is shown, and one in another country is a warning", () => {
    const answers = [
      { service: "api.ipify.org", value: "178.62.243.89", country: "NL" },
      { service: "ipv4.icanhazip.com", value: "178.62.243.89", country: "NL" },
      { service: "v4.ident.me", value: "95.24.1.2", country: "RU" },
    ];
    const c = byId(view({ tunnel: ck("ok", { value: "178.62.243.89", country: "NL", agree: 2, total: 3, answers }) }));
    expect(c.ipv4).toMatchObject({ tone: "warn", text: "Не все сервисы видят одну страну: v4.ident.me видит Россия" });
    expect(c.ipv4.rows).toEqual([
      { host: "api.ipify.org", text: "178.62.243.89, Нидерланды" },
      { host: "ipv4.icanhazip.com", text: "178.62.243.89, Нидерланды" },
      { host: "v4.ident.me", text: "95.24.1.2, Россия" },
    ]);
    const same = answers.slice(0, 2);
    expect(byId(view({ tunnel: ck("ok", { value: "178.62.243.89", country: "NL", agree: 2, total: 2, answers: same }) })).ipv4).toMatchObject({ tone: "ok" });
  });

  it("protection-only: the DNS row is the Windows DNS server and its country", () => {
    const only = (dns: CheckView) => ({ ...view({ dns, dnsConfig: ck("") }), mode: "protection-only" as const });
    const warn = byId(only(ck("ok", { value: "95.1.1.1", country: "RU" })));
    expect(warn.dns).toMatchObject({ tone: "warn", text: "DNS-сервер Windows: 95.1.1.1, Россия, а выход: Нидерланды" });
    expect(byId(only(ck("ok", { value: "1.2.3.4", country: "NL" }))).dns).toMatchObject({ tone: "ok", text: "DNS-сервер Windows: 1.2.3.4, Нидерланды" });
    expect(byId(only(ck("unknown"))).dns).toMatchObject({ tone: "unknown" });
    expect(byId(only(ck("ok", { value: "95.1.1.1", country: "RU" })), true).dns.text).not.toContain("95.1.1.1");
  });
});

describe("the service row", () => {
  it("says what the service does, in Russian", () => {
    setLang("ru");
    expect(helperItem({ state: "ok", version: "0.4.0" })).toMatchObject({ id: "helper", title: "Служба Затвора", tone: "ok", text: "Работает, версия 0.4.0" });
    expect(helperItem({ state: "ok" }).text).toBe("Работает");
    expect(helperItem({ state: "absent", reason: "safe_mode" })).toMatchObject({ tone: "info", text: "Не установлена (портативная версия)" });
    expect(helperItem({ state: "stopped" })).toMatchObject({ tone: "warn", text: "Остановлена" });
    expect(helperItem({ state: "version" }).text).toBe("Другой версии — переустановите Затвор");
    expect(helperItem({ state: "error" }).text).toBe("Не отвечает");
  });
  it("an unknown status reads as not installed, never as running", () => {
    setLang("en");
    expect(helperItem(undefined)).toMatchObject({ tone: "info", text: "Not installed" });
  });
  it("says portable only for the safe-mode reason", () => {
    setLang("ru");
    expect(helperItem({ state: "absent" })).toMatchObject({ tone: "info", text: "Не установлена" });
    expect(helperItem({ state: "absent", reason: "dial_failed" }).text).toBe("Не установлена");
    expect(helperItem({ state: "absent", reason: "safe_mode" }).text).toBe("Не установлена (портативная версия)");
    setLang("en");
    expect(helperItem({ state: "absent", reason: "safe_mode" }).text).toBe("Not installed (portable version)");
  });
});
