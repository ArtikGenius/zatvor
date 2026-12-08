import { expect, test as base, type Page } from "@playwright/test";
import ru from "../src/i18n/ru.json" with { type: "json" };

const test = base.extend<{ guard: void }>({
  guard: [
    async ({ page, baseURL }, use) => {
      const origin = new URL(baseURL!).origin;
      const stray: string[] = [];
      page.on("request", (r) => {
        const u = r.url();
        if (!u.startsWith("data:") && !u.startsWith("blob:") && new URL(u).origin !== origin) stray.push(u);
      });
      const errors: string[] = [];
      page.on("pageerror", (e) => errors.push(e.message));
      await use();
      expect(stray, "requests outside the page's origin").toEqual([]);
      expect(errors).toEqual([]);
    },
    { auto: true },
  ],
});

test.use({ viewport: { width: 1040, height: 720 }, timezoneId: "Europe/Moscow" });

const LINK = "https://sub.example.test/sub/FAKE-TOKEN-0000";

const calls = (page: Page) => page.evaluate(() => window.__fakeCalls ?? []);
const puts = async (page: Page) => (await calls(page)).filter((c) => c.method === "PUT" && c.path === "protection");
const posted = async (page: Page, path: string) => (await calls(page)).filter((c) => c.method === "POST" && c.path === path);

async function panel(page: Page, scenario: string, section: string) {
  await page.goto(`/panel.html?fake=${scenario}#${section}`);
  await page.locator(".shell main h1").waitFor();
}

async function toApps(page: Page, scenario = "empty") {
  await page.goto(`/panel.html?fake=${scenario}`);
  await page.locator("#first-link").fill(LINK);
  await page.getByRole("button", { name: "Добавить и подключиться" }).click();
  await page.locator("#first-apps").waitFor();
}

test("firstrun-apps: what is on this computer is preselected; one PUT, terminal tools in a group of their own, only the tunnel", async ({ page }) => {
  await toApps(page);
  await expect(page.getByRole("heading", { level: 1 })).toHaveText(ru["first.apps.title"]);
  const rows = page.locator(".first-app");
  expect((await rows.allInnerTexts()).map((x) => x.replace(/\s+/g, " ").trim())).toEqual([
    "Claude запущен",
    "Claude Code запущен в терминале",
    "Codex установлен",
    "Cursor установлен",
  ]);
  for (const r of await rows.all()) await expect(r.locator("input")).toBeChecked();
  await expect(page.locator("#first-rule")).toContainText("Правило: только через туннель Zatvor");
  await expect(page.locator("#first-rule")).toContainText(ru["first.apps.rule.text"]);
  await expect(page.locator(".first-rail")).toContainText("Подключено: NL, 185.12.40.17");
  await expect(page.locator("#first-more")).toHaveText("Ещё программы, браузеры и своя программа");
  await expect(page.locator("#first-protect")).toHaveText("Защищать 4 программы");
  expect(await puts(page)).toHaveLength(0);

  await rows.filter({ hasText: "Cursor" }).locator("input").uncheck();
  await expect(page.locator("#first-protect")).toHaveText("Защищать 3 программы");
  await page.locator("#first-protect").dblclick();
  await expect(page.locator("#first-ip")).toBeVisible();

  const sent = await puts(page);
  expect(sent).toHaveLength(1);
  expect(sent[0].body).toEqual({
    enabled: true,
    mode: "tunnel",
    keepFrozen: false,
    closeAfterSec: 60,
    // A leak of a terminal tool (direct unless dev-tools routing is on)
    // pauses only its own group, never Claude.
    groups: [
      { id: "ai", name: "ИИ-программы", apps: [{ catalog: "claude" }], rule: { tunnelOnly: true, countries: [], cidrs: [] } },
      { id: "ai-terminal", name: "ИИ в терминале", apps: [{ catalog: "claude-code" }, { catalog: "codex" }], rule: { tunnelOnly: true, countries: [], cidrs: [] } },
    ],
    trusted: [],
    failover: { enabled: false, profiles: [] },
  });
});

test("firstrun-apps: with nothing chosen the button is off; Назад returns to the link; the more-link opens Программы", async ({ page }) => {
  await toApps(page);
  for (const c of await page.locator(".first-app input").all()) await c.uncheck();
  await expect(page.locator("#first-protect")).toBeDisabled();
  await expect(page.locator("#first-protect")).toHaveText("Защищать 0 программ");
  expect(await puts(page)).toHaveLength(0);
  await page.locator("#first-back").click();
  await expect(page.locator("#first-link")).toBeVisible();

  await toApps(page);
  await page.locator("#first-more").click();
  await expect(page.getByRole("navigation").getByRole("link", { name: "Программы" })).toHaveAttribute("aria-current", "page");
  expect(await puts(page)).toHaveLength(0);
});

test("firstrun-apps: in protection-only mode the step asks for a country or an address", async ({ page }) => {
  await page.goto("/panel.html?fake=empty");
  await page.evaluate(() => sessionStorage.setItem("zatvor.fake.settings", JSON.stringify({ protection: { enabled: false, mode: "protection-only", keepFrozen: false, closeAfterSec: 60, groups: [], trusted: [], failover: { enabled: false, profiles: [] } } })));
  await toApps(page);
  await expect(page.locator("#first-rule")).toHaveCount(0);
  await expect(page.locator("#first-rule-only")).toContainText(ru["first.apps.only.title"]);
  await expect(page.locator("#first-protect")).toBeDisabled();
  await page.locator("#first-addr").fill("not an address");
  await page.locator("#first-protect").click();
  await expect(page.locator("#first-rule-error")).toHaveText(ru["allowed.err.addr"]);
  expect(await puts(page)).toHaveLength(0);
  await page.locator("#first-country").selectOption("DE");
  await page.locator("#first-protect").click();
  await expect(page.locator("#first-ip")).toBeVisible();
  const sent = await puts(page);
  expect(sent).toHaveLength(1);
  expect((sent[0].body as { mode: string; groups: { rule: unknown }[] }).mode).toBe("protection-only");
  const groups = (sent[0].body as { groups: { id: string; rule: unknown }[] }).groups;
  expect(groups.map((g) => g.id)).toEqual(["ai", "ai-terminal"]);
  for (const g of groups) expect(g.rule).toEqual({ tunnelOnly: false, countries: ["DE"], cidrs: [] });
});

test("apps-custom: an empty entry is refused, a short command line too; nothing is sent", async ({ page }) => {
  await panel(page, "guarded", "apps");
  await page.getByLabel("Часть командной строки").check();
  await page.locator("#custom-add").click();
  await expect(page.locator("#custom-error")).toHaveText(ru["apps.custom.empty"]);
  await page.locator("#custom-value").fill("ab");
  await page.locator("#custom-add").click();
  await expect(page.locator("#custom-error")).toHaveText(ru["apps.custom.args.short"]);
  await page.getByLabel("Имя exe-файла").check();
  await page.locator("#custom-value").fill("C:\\x\\tool.exe");
  await page.locator("#custom-add").click();
  await expect(page.locator("#custom-error")).toHaveText(ru["apps.custom.exe.folder"]);
  expect(await puts(page)).toHaveLength(0);
});

test("apps-custom: a command line, an exe name and a picked file are added to the chosen group", async ({ page }) => {
  await panel(page, "guarded", "apps");
  await page.locator("#add-target").selectOption("g2");
  await page.getByLabel("Часть командной строки").check();
  await page.locator("#custom-value").fill("--profile work");
  await page.locator("#custom-add").click();
  await expect(page.locator("#group-g2")).toContainText("Командная строка: --profile work");
  await page.getByLabel("Файл программы").check();
  await page.evaluate(() => {
    window.__fakePath = "C:\\Tools\\tool.exe";
  });
  await page.locator("#custom-pick").click();
  await expect(page.locator("#custom-value")).toHaveValue("C:\\Tools\\tool.exe");
  await page.locator("#custom-add").click();
  await expect(page.locator("#group-g2")).toContainText("Файл: C:\\Tools\\tool.exe");
  const sent = await puts(page);
  expect(sent).toHaveLength(2);
  const last = sent[1].body as { groups: { id: string; apps: unknown[] }[] };
  expect(last.groups.find((g) => g.id === "g2")!.apps).toEqual([{ catalog: "chrome" }, { args: "--profile work" }, { path: "C:\\Tools\\tool.exe" }]);
  expect(last.groups.find((g) => g.id === "g1")!.apps).toHaveLength(3);
});

test("apps: a catalog app is added by category; the 422 text is the code's own", async ({ page }) => {
  await panel(page, "guarded", "apps");
  await expect(page.locator(".catalog-cat h3")).toHaveText(["ИИ", "Работа", "Мессенджеры", "Браузеры"]);
  await page.evaluate(() => {
    window.__fakeReject = { code: "bad_app", message: "no such catalog app" };
  });
  await page.getByRole("button", { name: "Добавить Cursor" }).click();
  await expect(page.locator("#apps-error")).toContainText(ru["error.bad_app"]);
  await expect(page.locator("#apps-error")).toContainText(ru["error.bad_app.hint"]);
  await page.getByRole("button", { name: "Добавить Cursor" }).click();
  await expect(page.locator("#apps-error")).toHaveCount(0);
  await expect(page.locator("#group-g1")).toContainText("Cursor");
  await expect(page.locator(".catalog-cat").filter({ hasText: "Cursor" })).toContainText("уже в защите");
});

test("apps: an app moves between groups; the rule of each group is summed up", async ({ page }) => {
  await panel(page, "guarded", "apps");
  await expect(page.locator("#group-g1")).toContainText("Правило: только через туннель Zatvor, Нидерланды, свои адреса");
  await expect(page.locator("#group-g2")).toContainText("Правило: только через туннель Zatvor");
  await page.getByLabel("Группа для Google Chrome").selectOption("g1");
  await expect(page.locator("#group-g1")).toContainText("Google Chrome");
  await expect(page.locator("#group-g2 .app-item")).toHaveCount(0);
  const sent = await puts(page);
  expect(sent).toHaveLength(1);
  expect((sent[0].body as { groups: { apps: unknown[] }[] }).groups[1].apps).toEqual([]);
});

test("apps: deleting a group asks first and says paused apps resume; Отмена sends nothing", async ({ page }) => {
  await panel(page, "guarded", "apps");
  await page.getByLabel("Группа для Google Chrome").selectOption("g1"); // g2 is now empty: it can be deleted
  await expect.poll(async () => (await puts(page)).length).toBe(1);
  await page.locator("#group-g2").getByRole("button", { name: "Удалить группу" }).click();
  const dialog = page.locator("#group-remove-dialog");
  await expect(dialog.locator("h2")).toHaveText("Удалить группу «Браузер для работы»?");
  await expect(page.locator("#group-remove-text")).toHaveText(
    "Если программы этой группы сейчас на паузе, они сразу продолжат работу и выйдут в сеть без проверки адреса.",
  );
  await dialog.getByRole("button", { name: "Отмена" }).click();
  await expect(dialog).toBeHidden();
  expect(await puts(page)).toHaveLength(1);
  await expect(page.locator("#group-g2")).toBeVisible();
  await page.locator("#group-g2").getByRole("button", { name: "Удалить группу" }).click();
  await page.locator("#group-remove-confirm").click();
  await expect(page.locator("#group-g2")).toHaveCount(0);
  const sent = await puts(page);
  expect(sent).toHaveLength(2);
  expect((sent[1].body as { groups: { id: string }[] }).groups.map((g) => g.id)).toEqual(["g1"]);
});

test("apps: turning protection off asks first; Оставить включённой sends nothing", async ({ page }) => {
  await panel(page, "guarded", "apps");
  const sw = page.locator("#protection-master");
  await expect(sw).toHaveAttribute("aria-checked", "true");
  await sw.click();
  await expect(page.locator("#off-dialog")).toContainText(ru["apps.off.text"]);
  expect(await puts(page)).toHaveLength(0);
  await page.getByRole("button", { name: "Оставить включённой" }).click();
  expect(await puts(page)).toHaveLength(0);
  await sw.click();
  await page.locator("#off-confirm").click();
  await expect(sw).toHaveAttribute("aria-checked", "false");
  const sent = await puts(page);
  expect(sent).toHaveLength(1);
  expect((sent[0].body as { enabled: boolean }).enabled).toBe(false);
  await sw.click();
  await expect(sw).toHaveAttribute("aria-checked", "true");
  expect(await puts(page)).toHaveLength(2);
});

test("allowed-ipv6-separate: a country adds only the country; IPv6 has its own list and its own confirm", async ({ page }) => {
  await panel(page, "guarded", "allowed");
  const g1 = page.locator("#allowed-g1");
  await g1.locator("#country-g1").selectOption("DE");
  await g1.locator("#country-add-g1").click();
  await expect(g1.locator(".confirm")).toContainText("Программы группы «Claude» будут работать из Германии");
  expect(await puts(page)).toHaveLength(0);
  await g1.getByRole("button", { name: "Да, добавить" }).click();
  await expect(g1.locator("[data-part=countries] .chip")).toHaveText([/Нидерланды/, /Германия/]);
  let sent = await puts(page);
  expect(sent).toHaveLength(1);
  expect((sent[0].body as { groups: { rule: unknown }[] }).groups[0].rule).toEqual({ tunnelOnly: true, countries: ["NL", "DE"], cidrs: ["185.12.40.17/32"] });
  await expect(g1.locator("[data-part=ipv6] .chip")).toHaveCount(0);

  // An IPv6 address does not go into the IPv4 field.
  await g1.locator("#addr-g1").fill("2001:db8::1");
  await g1.locator("#addr-g1-add").click();
  await expect(g1.locator("#addr-g1-error")).toHaveText(ru["allowed.err.wrongfamily.v6"]);
  await expect(g1.locator(".confirm")).toHaveCount(0);

  await g1.locator("#addr6-g1").fill("2001:db8::1");
  await g1.locator("#addr6-g1-add").click();
  await expect(g1.locator(".confirm")).toContainText(ru["allowed.ipv6.sure"]);
  expect(await puts(page)).toHaveLength(1);
  await g1.getByRole("button", { name: "Да, разрешить IPv6" }).click();
  await expect(g1.locator("[data-part=ipv6] .chip")).toHaveText(/2001:db8::1\/128/);
  sent = await puts(page);
  expect(sent).toHaveLength(2);
  expect((sent[1].body as { groups: { rule: { countries: string[]; cidrs: string[] } }[] }).groups[0].rule).toEqual({ tunnelOnly: true, countries: ["NL", "DE"], cidrs: ["185.12.40.17/32", "2001:db8::1/128"] });
});

test("allowed: the consequence names the exit IP when the country is the one in use; cancel saves nothing", async ({ page }) => {
  await panel(page, "guarded", "allowed");
  const g2 = page.locator("#allowed-g2");
  await g2.locator("#country-g2").selectOption("NL");
  await g2.locator("#country-add-g2").click();
  await expect(g2.locator(".consequence")).toHaveText("Google Chrome будет работать из Нидерландов, IP 185.12.40.17");
  await g2.getByRole("button", { name: "Отмена" }).click();
  await expect(g2.locator(".confirm")).toHaveCount(0);
  await g2.locator("#addr-g2").fill("185.12.40.0/24");
  await g2.locator("#addr-g2-add").click();
  await expect(g2.locator(".consequence")).toHaveText("Google Chrome будет работать с адреса 185.12.40.0");
  await g2.getByRole("button", { name: "Отмена" }).click();
  await g2.locator("#addr-g2").fill("0.0.0.0/0");
  await g2.locator("#addr-g2-add").click();
  await expect(g2.locator("#addr-g2-error")).toHaveText(ru["allowed.err.broad"]);
  expect(await puts(page)).toHaveLength(0);
});

test("allowed: suggestions are cards, none chosen in advance; IPv6 only through its own confirm", async ({ page }) => {
  await panel(page, "guarded", "allowed");
  const g1 = page.locator("#allowed-g1");
  const cards = g1.locator(".suggestion");
  await expect(cards).toHaveCount(3);
  await expect(g1.locator(".suggestion input")).toHaveCount(0);
  await expect(cards.nth(0)).toContainText("Страна выхода: Германия");
  await expect(cards.nth(1)).toContainText("Адрес выхода: 91.64.1.18");
  await expect(cards.nth(2)).toContainText("Адрес выхода IPv6: 2a01:4f8:c17:8::1");
  expect(await puts(page)).toHaveLength(0);
  await cards.nth(2).getByRole("button").click();
  await expect(g1.locator(".confirm[data-kind=ipv6]")).toContainText(ru["allowed.ipv6.sure"]);
  await g1.getByRole("button", { name: "Да, разрешить IPv6" }).click();
  const sent = await puts(page);
  expect(sent).toHaveLength(1);
  expect((sent[0].body as { groups: { rule: { countries: string[]; cidrs: string[] } }[] }).groups[0].rule.countries).toEqual(["NL"]);
  expect((sent[0].body as { groups: { rule: { cidrs: string[] } }[] }).groups[0].rule.cidrs).toEqual(["185.12.40.17/32", "2a01:4f8:c17:8::1/128"]);
  await expect(g1.locator(".suggestion")).toHaveCount(2);
});

test("allowed-undo: one request restores the earlier rule", async ({ page }) => {
  await panel(page, "guarded", "allowed");
  await expect(page.locator("#undo")).toHaveCount(0);
  const g1 = page.locator("#allowed-g1");
  await g1.locator("#country-g1").selectOption("DE");
  await g1.locator("#country-add-g1").click();
  await g1.getByRole("button", { name: "Да, добавить" }).click();
  await expect(g1.locator("[data-part=countries] .chip")).toHaveText([/Нидерланды/, /Германия/]);
  await expect(page.locator("#undo")).toHaveText("Отменить последнее изменение");
  await page.locator("#undo").click();
  await expect(g1.locator("[data-part=countries] .chip")).toHaveText([/Нидерланды/]);
  expect(await posted(page, "protection/undo")).toHaveLength(1);
  await expect(page.locator("#undo")).toHaveCount(0);
});

test("allowed: removing a country and turning the tunnel switch off are saved as they are", async ({ page }) => {
  await panel(page, "guarded", "allowed");
  const g1 = page.locator("#allowed-g1");
  await g1.getByRole("button", { name: "Убрать Нидерланды" }).click();
  await expect(g1.locator("[data-part=countries]")).toContainText("Страны не выбраны");
  await g1.locator("#tunnel-g1").click();
  await expect(g1.locator("#tunnel-g1")).toHaveAttribute("aria-checked", "false");
  const sent = await puts(page);
  expect((sent.at(-1)!.body as { groups: { rule: unknown }[] }).groups[0].rule).toEqual({ tunnelOnly: false, countries: [], cidrs: ["185.12.40.17/32"] });
});

test("screen-share mode: every IP and MAC reads •••", async ({ page }) => {
  await panel(page, "guarded-hide", "allowed");
  const g2 = page.locator("#allowed-g2");
  await page.locator("#allowed-g1 [data-part=ipv4]").getByText("•••").first().waitFor();
  await g2.locator("#country-g2").selectOption("NL");
  await g2.locator("#country-add-g2").click();
  await expect(g2.locator(".consequence")).toHaveText("Google Chrome будет работать из Нидерландов, IP •••");
  const body = await page.locator("body").innerText();
  for (const secret of ["185.12.40.17", "91.64.1.18", "2a01:4f8"]) expect(body).not.toContain(secret);
  await expect(page.locator("#allowed-g1 .suggestion")).toHaveCount(3);
  await expect(page.locator("#allowed-g1 .suggestion").nth(1)).toContainText("Адрес выхода: •••");

  await page.goto("/panel.html?fake=guarded-hide#networks");
  await expect(page.locator("#net-mac")).toHaveText("•••");
  const nets = await page.locator("body").innerText();
  expect(nets).not.toMatch(/[0-9a-f]{2}:[0-9a-f]{2}:[0-9a-f]{2}/);
});

test("networks-confirm: trusting says that protection stops; only the confirm saves", async ({ page }) => {
  await panel(page, "guarded", "networks");
  await expect(page.locator("#net-mac")).toHaveText("3c:84:6a:5e:10:f2");
  await expect(page.locator("#net-status")).toHaveText(ru["networks.untrusted.now"]);
  await expect(page.locator("#proxy-warning")).toHaveCount(0);
  await expect(page.locator("body")).toContainText("Работа");
  await page.locator("#trust-this").click();
  await expect(page.locator("#trust-dialog")).toContainText("В этой сети защита перестанет работать");
  await page.getByRole("button", { name: "Отмена" }).click();
  expect(await puts(page)).toHaveLength(0);

  await page.locator("#trust-this").click();
  await page.locator("#trust-name").fill("Дом");
  await page.locator("#trust-confirm").click();
  await expect(page.locator("#net-status")).toHaveText(ru["networks.trusted.now"]);
  const sent = await puts(page);
  expect(sent).toHaveLength(1);
  expect((sent[0].body as { trusted: unknown[] }).trusted).toEqual([
    { mac: "a4:2b:b0:11:22:33", name: "Работа" },
    { mac: "3c:84:6a:5e:10:f2", name: "Дом" },
  ]);
  await expect(page.locator("#trust-this")).toHaveCount(0);
});

test("networks: a trusted network with Zatvor's proxy on shows the warning", async ({ page }) => {
  await panel(page, "guarded-trusted", "networks");
  await expect(page.locator("#proxy-warning")).toContainText(ru["protect.warning.trusted_proxy_mode"]);
  await expect(page.locator("#net-status")).toHaveText(ru["networks.trusted.now"]);
  await expect(page.locator("#trust-this")).toHaveCount(0);
  await page.getByRole("button", { name: "Убрать сеть Домашняя сеть" }).click();
  const sent = await puts(page);
  expect((sent[0].body as { trusted: unknown[] }).trusted).toEqual([]);
});

test("nav: Программы, Разрешённые адреса, Сети, Проверка and Статистика follow Маршрутизация", async ({ page }) => {
  await panel(page, "guarded", "apps");
  await expect(page.locator("nav a")).toHaveText(["Обзор", "Профили и подписки", "Маршрутизация", "Программы", "Разрешённые адреса", "Сети", "Проверка", "Статистика и история", "Настройки", "О программе"]);
});

test("no-inline-style: the new screens", async ({ page }) => {
  for (const s of ["apps", "allowed", "networks"]) {
    await panel(page, "guarded", s);
    await expect(page.locator("[style]")).toHaveCount(0);
  }
  await toApps(page);
  await expect(page.locator("[style]")).toHaveCount(0);
});

test.describe("screenshots", () => {
  for (const scheme of ["dark", "light"] as const) {
    for (const [name, section] of [["apps", "apps"], ["allowed", "allowed"], ["networks", "networks"]] as const) {
      test(`screenshot ${name} ${scheme}`, async ({ page }) => {
        await page.emulateMedia({ colorScheme: scheme, reducedMotion: "reduce" });
        await panel(page, "guarded", section);
        await page.locator(section === "apps" ? "#group-g1" : section === "allowed" ? "#allowed-g1" : "#net-mac").waitFor();
        await page.evaluate(() => document.fonts.ready);
        await page.waitForTimeout(150);
        await expect(page).toHaveScreenshot(`${name}-${scheme}.png`);
      });
    }
    test(`screenshot firstrun-apps ${scheme}`, async ({ page }) => {
      await page.emulateMedia({ colorScheme: scheme, reducedMotion: "reduce" });
      await toApps(page);
      await page.evaluate(() => document.fonts.ready);
      await page.waitForTimeout(150);
      await expect(page).toHaveScreenshot(`firstrun-apps-${scheme}.png`);
    });
  }
});
