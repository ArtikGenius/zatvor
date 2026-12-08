import { expect, test as base, type Page } from "@playwright/test";
import ru from "../src/i18n/ru.json" with { type: "json" };

// As in popup.spec.ts: every test fails on a request off the page's origin and on a page error.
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

const SCENARIOS = ["connected", "disconnected", "error", "happ-hint", "notices", "manual", "latency-busy"];

async function open(page: Page, scenario: string, section = "overview") {
  await page.goto(`/panel.html?fake=${scenario}#${section}`);
  await page.locator(".shell main h1").waitFor();
}

const calls = (page: Page) => page.evaluate(() => window.__fakeCalls ?? []);
const sent = async (page: Page, path: string, method?: string) =>
  (await calls(page)).filter((c) => c.method !== "GET" && c.method !== "CMD" && c.path === path && (!method || c.method === method));
const group = (page: Page, id: string) => page.locator(`section[data-sub="${id}"]`);

test("the nav has the stage-1 sections and the five protection sections", async ({ page }) => {
  await open(page, "connected");
  const nav = page.getByRole("navigation");
  await expect(nav.getByRole("link")).toHaveText(["Обзор", "Профили и подписки", "Маршрутизация", "Программы", "Разрешённые адреса", "Сети", "Проверка", "Статистика и история", "Настройки", "О программе"]);
  await expect(nav.getByRole("link", { name: "Обзор" })).toHaveAttribute("aria-current", "page");
  // Without a protection view the overview has no health card.
  await expect(page.locator("body")).not.toContainText("Здоровье VPN");
  await nav.getByRole("link", { name: "Профили и подписки" }).click();
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("Профили и подписки");
});

test("overview: state, tunnel facts, subscription usage, last check", async ({ page }) => {
  await page.clock.setFixedTime(new Date("2026-12-03T13:00:00Z"));
  await open(page, "connected");
  await expect(page.locator("#exit-ip")).toHaveText("185.12.40.17");
  await expect(page.locator(".iris-code")).toHaveText("NL");
  await expect(page.locator("#state-line")).toContainText("12 ч 40 мин");
  await expect(page.locator("#exit-country")).toContainText("Нидерланды");
  const facts = page.locator("#tunnel-facts");
  await expect(facts).toContainText("Hysteria2-DNS, Амстердам");
  await expect(facts).toContainText("Системный прокси, порт 10808");
  await expect(facts).toContainText("Как прислал провайдер");
  await expect(facts).toContainText("↓ 3,2 МБ/с, ↑ 410 КБ/с");
  await expect(facts).toContainText("Xray 26.11.9");
  const usage = page.locator("#sub-usage");
  await expect(usage).toContainText("Подписка «Мой VPN»");
  await expect(usage).toContainText("Использовано 38,4 ГБ из 200 ГБ");
  const meter = usage.locator("meter");
  await expect(meter).toHaveAttribute("max", String(200 * 1024 ** 3));
  await expect(meter).toHaveAttribute("value", String(Math.round(8.4 * 1024 ** 3) + 30 * 1024 ** 3));
  await expect(usage).toContainText("Обновлена сегодня в");
  await expect(page.locator("#last-check")).toContainText("185.12.40.17");
});

test("overview: check now is one request; disconnect is one request", async ({ page }) => {
  await open(page, "connected");
  await page.getByRole("button", { name: "Проверить сейчас" }).click();
  await expect(page.locator("#toast")).toContainText("Туннель работает: 185.12.40.17");
  expect(await sent(page, "check")).toHaveLength(1);
  await page.getByRole("button", { name: "Отключить туннель" }).click();
  await expect(page.locator("#state-line")).toHaveText("Отключено");
  expect(await sent(page, "disconnect")).toHaveLength(1);
  await expect(page.getByRole("button", { name: "Проверить сейчас" })).toBeDisabled();
  await page.getByRole("button", { name: "Включить туннель" }).click();
  await expect(page.locator("#state-line")).toContainText("Подключено");
  expect((await sent(page, "connect")).map((c) => c.body)).toEqual([{ profile: "p1" }]);
});

test("overview: the support link goes to the system browser, https only", async ({ page }) => {
  await open(page, "connected");
  await page.getByRole("button", { name: "Поддержка провайдера" }).click();
  expect((await calls(page)).filter((c) => c.path === "open_url").map((c) => c.body)).toEqual([
    { url: "https://support.example.test/chat?from=zatvor" },
  ]);
});

test("overview: update button runs one update and shows what changed", async ({ page }) => {
  await open(page, "connected");
  await page.locator("#sub-usage").getByRole("button", { name: "Обновить" }).click();
  await expect(page.locator("#sub-usage")).toContainText("Новый сервер");
  expect(await sent(page, "subscriptions/s1/update")).toHaveLength(1);
});

test("a panel with no subscription and no servers opens the first run instead of an empty overview", async ({ page }) => {
  await page.goto("/panel.html?fake=empty");
  await expect(page.locator("#first-link")).toBeVisible();
  await expect(page.getByRole("navigation")).toHaveCount(0);
});

test("add-subscription: one import per click, button disabled in flight, field cleared after success", async ({ page }) => {
  await open(page, "connected", "profiles");
  await page.locator("#add-subscription").click();
  const dialog = page.locator("#add-dialog");
  await expect(dialog).toBeVisible();
  await expect(dialog).toContainText("Провайдер увидит, что подключилось новое устройство");
  const submit = page.locator("#import-submit");
  await expect(submit).toBeDisabled();
  await page.locator("#import-text").fill("https://sub.example.net/sub/k2f9abcdef");
  await expect(submit).toBeEnabled();
  // Two clicks in the same tick: only the first may reach the API.
  await submit.evaluate((el: HTMLButtonElement) => {
    el.click();
    el.click();
  });
  await expect(submit).toBeDisabled();
  await expect(dialog).toBeHidden();
  const imports = await sent(page, "import");
  expect(imports.map((c) => c.body)).toEqual([{ text: "https://sub.example.net/sub/k2f9abcdef" }]);
  await expect(group(page, "s2")).toContainText("Новая подписка");
  await expect(group(page, "s2")).toContainText("Новый сервер");
  await page.locator("#add-subscription").click();
  await expect(page.locator("#import-text")).toHaveValue("");
  await expect(page.locator("body")).not.toContainText("k2f9abcdef");
});

test("add-subscription: closing the dialog without sending drops the pasted text", async ({ page }) => {
  await open(page, "connected", "profiles");
  await page.locator("#add-subscription").click();
  await expect(page.locator("#add-dialog")).toHaveJSProperty("open", true); // Escape needs the dialog really open
  await page.locator("#import-text").fill("https://sub.example.net/sub/zz9notsent");
  await page.getByRole("button", { name: ru["add.close"] }).click();
  await expect(page.locator("#add-dialog")).toBeHidden();
  await page.locator("#add-subscription").click();
  await expect(page.locator("#add-dialog")).toHaveJSProperty("open", true); // Escape needs the dialog really open
  await expect(page.locator("#import-text")).toHaveValue("");
  await page.keyboard.press("Escape");
  await expect(page.locator("#add-dialog")).toBeHidden();
  await page.locator("#add-subscription").click();
  await expect(page.locator("#add-dialog")).toHaveJSProperty("open", true); // Escape needs the dialog really open
  await page.locator("#import-text").fill("https://sub.example.net/sub/zz9again");
  await page.keyboard.press("Escape");
  await expect(page.locator("#add-dialog")).toBeHidden();
  await page.locator("#add-subscription").click();
  await expect(page.locator("#add-dialog")).toHaveJSProperty("open", true); // Escape needs the dialog really open
  await expect(page.locator("#import-text")).toHaveValue("");
});

test("add-subscription: a failure stays in the dialog with its hint and keeps the text", async ({ page }) => {
  await open(page, "connected", "profiles");
  await page.locator("#add-subscription").click();
  await page.locator("#import-text").fill("garbage garbage");
  await page.locator("#import-submit").click();
  await expect(page.locator("#import-error")).toContainText(ru["error.unrecognized"]);
  await expect(page.locator("#import-error")).toContainText(ru["error.unrecognized.hint"]);
  await expect(page.locator("#import-text")).toHaveValue("garbage garbage");
  await expect(page.locator("#import-submit")).toBeEnabled();
});

test("add-subscription: a picked or dropped file fills the field, nothing is sent until Add", async ({ page }) => {
  await open(page, "connected", "profiles");
  await page.evaluate(() => (window.__fakePick = "vless://picked@host:443#pick"));
  await page.locator("#add-subscription").click();
  await page.getByRole("button", { name: "Открыть файл" }).click();
  await expect(page.locator("#import-text")).toHaveValue("vless://picked@host:443#pick");
  expect(await sent(page, "import")).toHaveLength(0);

  await page.locator("#import-text").fill("");
  await page.locator("#add-dialog").evaluate((el) => {
    const dt = new DataTransfer();
    dt.items.add(new File(["vless://dropped@host:443#drop"], "a.txt", { type: "text/plain" }));
    el.dispatchEvent(new DragEvent("drop", { dataTransfer: dt, bubbles: true, cancelable: true }));
  });
  await expect(page.locator("#import-text")).toHaveValue("vless://dropped@host:443#drop");
  expect(await sent(page, "import")).toHaveLength(0);
});

test("update-diff: added, removed, changed names and warnings in words", async ({ page }) => {
  await open(page, "connected", "profiles");
  await group(page, "s1").getByRole("button", { name: "Обновить" }).click();
  const diff = group(page, "s1").locator(".diff");
  await expect(diff).toContainText("Добавлено");
  await expect(diff).toContainText("Новый сервер");
  await expect(diff).toContainText("Убрано");
  await expect(diff).toContainText("Старый сервер");
  await expect(diff).toContainText("Изменено");
  await expect(diff).toContainText("Hysteria2-DNS, Амстердам");
  await expect(diff).toContainText("Подписка загружена по http");
  await expect(diff).toContainText("Сервер «VLESS Reality, Франкфурт» не обновился");
  await expect(diff).not.toContainText("plain_http");
  expect(await sent(page, "subscriptions/s1/update")).toHaveLength(1);
  await diff.getByRole("button", { name: "Закрыть" }).click();
  await expect(diff).toHaveCount(0);
});

test("happ-hint: one PATCH then one update; closing hides it for this subscription", async ({ page }) => {
  await open(page, "happ-hint", "profiles");
  const hint = group(page, "s1").locator("#happ-hint-s1");
  await expect(hint).toBeVisible();
  expect(await sent(page, "subscriptions/s1")).toHaveLength(0);
  expect(await sent(page, "subscriptions/s1/update")).toHaveLength(0);
  await hint.getByRole("button", { name: "Получить как Happ" }).click();
  await expect(hint).toHaveCount(0);
  const order = (await calls(page)).filter((c) => c.method !== "GET" && c.method !== "CMD").map((c) => `${c.method} ${c.path}`);
  expect(order).toEqual(["PATCH subscriptions/s1", "POST subscriptions/s1/update"]);
  expect((await sent(page, "subscriptions/s1", "PATCH"))[0].body).toEqual({ ua: "Zatvor/0.1.0 (windows; happ-compatible)" });

  await page.reload();
  await page.locator(".shell main h1").waitFor();
  await group(page, "s1").locator("#happ-hint-s1").getByRole("button", { name: "Не сейчас" }).click();
  await expect(page.locator("#happ-hint-s1")).toHaveCount(0);
  expect((await calls(page)).filter((c) => c.method !== "GET" && c.method !== "CMD")).toEqual([]);
  await page.reload();
  await page.locator(".shell main h1").waitFor();
  await expect(page.locator("#happ-hint-s1")).toHaveCount(0);
});

test("notices: the device limit and the provider's announcement are cards", async ({ page }) => {
  await open(page, "notices", "profiles");
  await expect(group(page, "s1").locator("#limit-s1")).toContainText(ru["error.device_limit"]);
  await expect(group(page, "s1").locator("#limit-s1")).toContainText(ru["error.device_limit.hint"]);
  await expect(group(page, "s1").locator("#announce-s1")).toContainText("Профилактика сервера в ночь на пятницу.");
});

test("remove-confirm: the dialog names the subscription; cancel sends nothing; confirm sends one DELETE", async ({ page }) => {
  await open(page, "connected", "profiles");
  await group(page, "s1").getByRole("button", { name: "Удалить" }).click();
  const dialog = page.locator("#remove-dialog");
  await expect(dialog).toContainText("Удалить подписку «Мой VPN»?");
  await dialog.getByRole("button", { name: "Отмена" }).click();
  await expect(dialog).toBeHidden();
  expect(await sent(page, "subscriptions/s1", "DELETE")).toHaveLength(0);

  await group(page, "s1").getByRole("button", { name: "Удалить" }).click();
  await dialog.getByRole("button", { name: "Удалить" }).click();
  await expect(group(page, "s1")).toHaveCount(0);
  expect(await sent(page, "subscriptions/s1", "DELETE")).toHaveLength(1);
});

test("profiles: grouped by subscription, protocol badge, connect on click", async ({ page }) => {
  await open(page, "manual", "profiles");
  await expect(group(page, "s1").getByRole("heading")).toHaveText("Мой VPN");
  await expect(group(page, "manual").getByRole("heading")).toHaveText("Мои серверы");
  const p2 = page.locator('[data-profile="p2"]');
  await expect(p2.locator(".badge-proto")).toHaveText("vless");
  await expect(page.locator('[data-profile="p1"]')).toContainText("Подключён");
  await p2.getByRole("button", { name: /VLESS Reality, Франкфурт/ }).click();
  expect((await sent(page, "connect")).map((c) => c.body)).toEqual([{ profile: "p2" }]);
  await expect(p2).toContainText("Подключён");
});

test("manual subscription: no update button, no User-Agent settings", async ({ page }) => {
  await open(page, "manual", "profiles");
  const manual = group(page, "manual");
  await expect(manual.getByRole("button", { name: "Обновить" })).toHaveCount(0);
  await expect(manual.getByRole("button", { name: "Настройки" })).toHaveCount(0);
  await expect(manual.getByRole("button", { name: "Удалить" })).toBeVisible();
});

test("latency: results in ms, a failed server says why, busy is a message", async ({ page }) => {
  await open(page, "connected", "profiles");
  await page.getByRole("button", { name: "Проверить задержку" }).click();
  await expect(page.locator('[data-profile="p1"] .latency')).toHaveText("84 мс");
  await expect(page.locator('[data-profile="p2"] .latency')).toHaveText(ru["error.latency_timeout"]);
  const reqs = await sent(page, "latency");
  expect(reqs).toHaveLength(1);

  await open(page, "latency-busy", "profiles");
  await page.getByRole("button", { name: "Проверить задержку" }).click();
  await expect(page.locator("#toast")).toContainText(ru["error.busy"]);
  await expect(page.getByRole("button", { name: "Проверить задержку" })).toBeEnabled();
  await expect(page.locator(".latency")).toHaveCount(0);
});

test("ua presets: Zatvor sends the empty UA; custom sends the text; Happ shows a warning", async ({ page }) => {
  await open(page, "connected", "profiles");
  await group(page, "s1").getByRole("button", { name: "Настройки" }).click();
  const settings = group(page, "s1").locator(".sub-settings");
  await expect(settings.getByRole("radio", { name: "Zatvor", exact: true })).toBeChecked();
  await settings.getByRole("radio", { name: "Zatvor (happ-compatible)" }).check();
  await settings.getByRole("radio", { name: "Happ", exact: true }).check();
  await expect(settings).toContainText("выдаёт Zatvor за другой клиент");
  await settings.getByRole("radio", { name: "Zatvor", exact: true }).check();
  await settings.getByRole("radio", { name: "Своя" }).check();
  await settings.getByRole("textbox", { name: "Своя подпись" }).fill("MyClient/1");
  await settings.getByRole("button", { name: "Применить" }).click();
  expect((await sent(page, "subscriptions/s1", "PATCH")).map((c) => c.body)).toEqual([
    { ua: "Zatvor/0.1.0 (windows; happ-compatible)" },
    { ua: "Happ/4.7.2/Windows/zatvor" },
    { ua: "" },
    { ua: "MyClient/1" },
  ]);
});

test("send-device-off sends exactly {sendDevice:false}", async ({ page }) => {
  await open(page, "connected", "profiles");
  await group(page, "s1").getByRole("button", { name: "Настройки" }).click();
  const sw = group(page, "s1").getByRole("switch", { name: "Отправлять данные устройства" });
  await expect(sw).toHaveAttribute("aria-checked", "true");
  await expect(group(page, "s1").locator(".sub-settings")).toContainText("x-hwid");
  await sw.click();
  await expect(sw).toHaveAttribute("aria-checked", "false");
  expect((await sent(page, "subscriptions/s1", "PATCH")).map((c) => c.body)).toEqual([{ sendDevice: false }]);
});

// Every control is reachable with Tab, in an order that follows the page, with a visible focus ring.
for (const [scenario, section] of [
  ["happ-hint", "profiles"],
  ["connected", "overview"],
] as const) {
  test(`keyboard: every control is reachable with Tab and shows focus (${section})`, async ({ page }) => {
    await open(page, scenario, section);
    if (section === "profiles") await group(page, "s1").getByRole("button", { name: "Настройки" }).click();
    // A radio group is one Tab stop (the arrow keys move inside it).
    const expected = await page
      .locator("a[href], button:not([disabled]), input:not([disabled]), textarea:not([disabled])")
      .evaluateAll((els) => {
        const shown = els.filter((e) => (e as HTMLElement).offsetParent !== null) as HTMLInputElement[];
        const groups = new Set(shown.filter((e) => e.type === "radio").map((e) => e.name));
        return shown.filter((e) => e.type !== "radio").length + groups.size;
      });
    // Start at the first control (the section list), then Tab through the rest.
    await page.locator("nav a").first().focus();
    const seen = new Set<string>();
    for (let i = 0; i < expected; i++) {
      if (i > 0) await page.keyboard.press("Tab");
      const info = await page.evaluate(() => {
        const el = document.activeElement as HTMLElement;
        const cs = getComputedStyle(el);
        const all = [...document.querySelectorAll("*")];
        return { id: all.indexOf(el), ring: cs.outlineStyle !== "none" && parseFloat(cs.outlineWidth) >= 2, tag: el.tagName, name: el.textContent?.slice(0, 20) ?? "" };
      });
      // (The first control got its focus from the script, which :focus-visible ignores after a mouse click.)
      if (i > 0 || section === "overview") expect(info.ring, `${info.tag} "${info.name}" has no visible focus ring`).toBe(true);
      seen.add(String(info.id));
    }
    expect(seen.size).toBe(expected);
  });
}

for (const scenario of SCENARIOS) {
  test(`no-inline-style: ${scenario}`, async ({ page }) => {
    await open(page, scenario, "profiles");
    await page.waitForTimeout(100);
    await expect(page.locator("[style]")).toHaveCount(0);
  });
}

test.describe("screenshots", () => {
  for (const scheme of ["dark", "light"] as const) {
    for (const section of ["overview", "profiles"]) {
      test(`screenshot ${section} ${scheme}`, async ({ page }) => {
        await page.clock.setFixedTime(new Date("2026-12-03T13:00:00Z"));
        await page.emulateMedia({ colorScheme: scheme, reducedMotion: "reduce" });
        await open(page, section === "profiles" ? "happ-hint" : "connected", section);
        if (section === "profiles") await group(page, "s1").getByRole("button", { name: "Настройки" }).click();
        await page.evaluate(() => document.fonts.ready);
        await page.waitForTimeout(150);
        await expect(page).toHaveScreenshot(`${section}-${scheme}.png`);
      });
    }
  }
});

// Stage 2 acceptance: a fresh daemon sends its empty lists as null (Go nil
// slices). Every section must still open, and keep opening after another.
test("every section opens with a fresh daemon's null lists", async ({ page }) => {
  const consoleErrors: string[] = [];
  page.on("console", (m) => {
    if (m.type() === "error" && !m.text().startsWith("Failed to load resource")) consoleErrors.push(m.text());
  });
  await open(page, "go-nulls");
  const sections = ["overview", "profiles", "routing", "apps", "allowed", "networks", "checks", "stats", "settings", "about"];
  for (const s of [...sections, ...sections]) {
    await page.locator(`nav a[href="#${s}"]`).click();
    await expect(page.locator(`nav a[href="#${s}"]`), s).toHaveAttribute("aria-current", "page");
    await expect(page.locator(".shell main h1"), s).toBeVisible();
    await expect(page.locator("#section-error"), s).toHaveCount(0);
  }
  expect(consoleErrors).toEqual([]);
});
