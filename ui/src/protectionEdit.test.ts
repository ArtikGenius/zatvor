import { beforeEach, describe, expect, it } from "vitest";
import { setLang } from "./i18n";
import { byCategory, consequence, customApp, FIRST_RUN_GROUP_IDS, firstRunGroups, nextGroupId, parseAddress, pluralForm, shown, TUNNEL_ONLY } from "./protectionEdit";
import type { CatalogApp, GroupConfig } from "./types";

beforeEach(() => setLang("ru"));

const app = (id: string, category: string, extra: Partial<CatalogApp> = {}): CatalogApp => ({ id, name: id, nameEn: id, category, installed: true, running: false, terminal: false, ...extra });

describe("customApp", () => {
  it("refuses an empty entry of every kind", () => {
    for (const k of ["path", "exe", "args"] as const) {
      expect(customApp(k, "")).toEqual({ error: "apps.custom.empty" });
      expect(customApp(k, "   ")).toEqual({ error: "apps.custom.empty" });
    }
  });
  it("a command-line rule needs 3 characters", () => {
    expect(customApp("args", "ab")).toEqual({ error: "apps.custom.args.short" });
    expect(customApp("args", " ab ")).toEqual({ error: "apps.custom.args.short" });
    expect(customApp("args", "--x")).toEqual({ app: { args: "--x" } });
  });
  it("an exe name has no folder", () => {
    expect(customApp("exe", "C:\\x\\tool.exe")).toEqual({ error: "apps.custom.exe.folder" });
    expect(customApp("exe", "tool.exe")).toEqual({ app: { exe: "tool.exe" } });
  });
  it("sets exactly one field", () => {
    expect(customApp("path", "C:\\Tools\\a.exe")).toEqual({ app: { path: "C:\\Tools\\a.exe" } });
  });
});

describe("parseAddress", () => {
  it("a bare address becomes a host subnet", () => {
    expect(parseAddress("185.12.40.17", 4)).toEqual({ cidr: "185.12.40.17/32", ip: "185.12.40.17" });
    expect(parseAddress("2001:db8::1", 6)).toEqual({ cidr: "2001:db8::1/128", ip: "2001:db8::1" });
    expect(parseAddress(" 10.0.0.0/24 ", 4)).toEqual({ cidr: "10.0.0.0/24", ip: "10.0.0.0" });
  });
  it("families stay apart", () => {
    expect(parseAddress("2001:db8::1", 4)).toEqual({ error: "allowed.err.wrongfamily.v6" });
    expect(parseAddress("1.2.3.4", 6)).toEqual({ error: "allowed.err.wrongfamily.v4" });
  });
  it("refuses nonsense, a long prefix and a subnet that would let everything through", () => {
    for (const bad of ["", "abc", "1.2.3", "256.1.1.1", "1.2.3.4/33", "1.2.3.4/x", "1.2.3.4/8/8", "01.2.3.4"]) expect(parseAddress(bad, 4), bad).toHaveProperty("error");
    expect(parseAddress("0.0.0.0/0", 4)).toEqual({ error: "allowed.err.broad" });
    expect(parseAddress("::/0", 6)).toEqual({ error: "allowed.err.broad" });
    expect(parseAddress("zz::1", 6)).toHaveProperty("error");
  });
});

describe("texts", () => {
  const g = (apps: GroupConfig["apps"]): GroupConfig => ({ id: "g1", name: "Работа", apps, rule: { tunnelOnly: true, countries: [], cidrs: [] } });
  const cat = [app("claude", "ai", { name: "Claude" })];
  it("a country add says where the programs will run, with the IP when it is the exit in use", () => {
    expect(consequence({ group: g([{ catalog: "claude" }]), catalog: cat, lang: "ru", kind: "country", value: "NL", exit: { country: "NL", ip: "185.12.40.17" }, hideIP: false })).toBe(
      "Claude будет работать из Нидерландов, IP 185.12.40.17",
    );
    expect(consequence({ group: g([{ catalog: "claude" }]), catalog: cat, lang: "ru", kind: "country", value: "DE", exit: { country: "NL", ip: "185.12.40.17" }, hideIP: false })).toBe("Claude будет работать из Германии");
  });
  it("several apps are named by the group; screen-share mode masks the address", () => {
    const two = g([{ catalog: "claude" }, { exe: "a.exe" }]);
    expect(consequence({ group: two, catalog: cat, lang: "ru", kind: "ipv4", value: "1.2.3.4", hideIP: true })).toBe("Программы группы «Работа» будут работать с адреса •••");
    expect(consequence({ group: two, catalog: cat, lang: "ru", kind: "country", value: "NL", exit: { country: "NL", ip: "1.2.3.4" }, hideIP: true })).toContain(", IP •••");
  });
  it("plural forms and the mask", () => {
    expect([1, 2, 5, 11, 21, 24].map((n) => pluralForm(n, "ru"))).toEqual(["one", "few", "many", "many", "one", "few"]);
    expect(pluralForm(1, "en")).toBe("one");
    expect(shown("1.2.3.4", true)).toBe("•••");
    expect(shown("1.2.3.4", false)).toBe("1.2.3.4");
  });
  it("group ids and the catalog by category", () => {
    expect(nextGroupId([{ id: "g1" }, { id: "g3" }])).toBe("g2");
    expect(byCategory([app("a", "browsers"), app("b", "ai"), app("c", "x")]).map((c) => c.category)).toEqual(["ai", "browsers", "x"]);
  });
});

describe("firstRunGroups", () => {
  const nl = { tunnelOnly: false, countries: ["NL"], cidrs: [] };
  it("puts the terminal tools in a group of their own, under the same rule", () => {
    const sel = [app("claude", "ai"), app("claude-code", "ai", { terminal: true }), app("chatgpt", "ai"), app("codex", "ai", { terminal: true })];
    expect(firstRunGroups(sel, TUNNEL_ONLY)).toEqual([
      { id: "ai", name: "ИИ-программы", apps: [{ catalog: "claude" }, { catalog: "chatgpt" }], rule: TUNNEL_ONLY },
      { id: "ai-terminal", name: "ИИ в терминале", apps: [{ catalog: "claude-code" }, { catalog: "codex" }], rule: TUNNEL_ONLY },
    ]);
    setLang("en");
    expect(firstRunGroups(sel, nl).map((g) => [g.id, g.name, g.rule])).toEqual([
      ["ai", "AI programs", nl],
      ["ai-terminal", "AI in the terminal", nl],
    ]);
  });
  it("leaves an empty group out", () => {
    expect(firstRunGroups([app("claude", "ai")], TUNNEL_ONLY).map((g) => g.id)).toEqual(["ai"]);
    expect(firstRunGroups([app("codex", "ai", { terminal: true })], TUNNEL_ONLY).map((g) => g.id)).toEqual(["ai-terminal"]);
    expect(firstRunGroups([], TUNNEL_ONLY)).toEqual([]);
  });
  it("names both first-run ids, so a second run replaces them", () => {
    expect(FIRST_RUN_GROUP_IDS).toEqual(["ai", "ai-terminal"]);
  });
});
