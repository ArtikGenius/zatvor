import { expect, test as base, type Page } from "@playwright/test";
import en from "../src/i18n/en.json" with { type: "json" };
import ru from "../src/i18n/ru.json" with { type: "json" };

// Every test also fails on any request that leaves the dev server's origin
// (the page makes no network request) and on a console error.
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

const SCENARIOS = ["connected", "connecting", "disconnected", "error", "conflict", "daemon-down", "dev-tools-down", "safe"];

async function open(page: Page, scenario: string) {
  await page.goto(`/popup.html?fake=${scenario}`);
  await page.locator("#app .popup").waitFor();
}

const calls = (page: Page) => page.evaluate(() => window.__fakeCalls ?? []);
const posted = async (page: Page, path: string) => (await calls(page)).filter((c) => c.method !== "GET" && c.path === path);

test("connected shows the exit address, country, time and speed", async ({ page }) => {
  await open(page, "connected");
  await expect(page.locator("#state-line")).toHaveText("Подключено");
  await expect(page.locator("#exit-ip")).toHaveText("185.12.40.17");
  await expect(page.locator(".iris-code")).toHaveText("NL");
  await expect(page.locator("#exit-country")).toHaveText("Нидерланды");
  await expect(page.locator("#profile-sub")).toHaveText("12 ч 40 мин, ↓ 3,2 МБ/с, ↑ 410 КБ/с");
  await expect(page.locator("#tunnel-toggle")).toHaveAttribute("aria-checked", "true");
});

test("a dropped tunnel is named like the tray names it, not as an error", async ({ page }) => {
  await open(page, "degraded");
  await expect(page.locator("#state-line")).toHaveText("Нет связи");
  await expect(page.locator("body")).toContainText(ru["state.degraded.text"]);
});

test("English system language", async ({ browser }) => {
  const ctx = await browser.newContext({ locale: "en-US", viewport: { width: 360, height: 560 } });
  const page = await ctx.newPage();
  await open(page, "connected");
  await expect(page.locator("#state-line")).toHaveText("Connected");
  await expect(page.locator("#exit-country")).toHaveText("Netherlands");
  await expect(page.locator("#profile-sub")).toHaveText("12 h 40 min, ↓ 3.2 MB/s, ↑ 410 KB/s");
  await ctx.close();
});

test("connecting", async ({ page }) => {
  await open(page, "connecting");
  await expect(page.locator("#state-line")).toHaveText("Подключаюсь…");
  await expect(page.locator("#tunnel-toggle")).toHaveAttribute("aria-checked", "true");
  await expect(page.locator("#check")).toBeDisabled();
});

test("disconnected connects with the active profile", async ({ page }) => {
  await open(page, "disconnected");
  await expect(page.locator("#state-line")).toHaveText("Отключено");
  await expect(page.locator("#profile-sub")).toHaveText("Не подключён");
  await page.locator("#tunnel-toggle").click();
  await expect(page.locator("#state-line")).toHaveText("Подключено");
  expect((await posted(page, "connect")).map((c) => c.body)).toEqual([{ profile: "p1" }]);
});

test("toggling a connected tunnel disconnects", async ({ page }) => {
  await open(page, "connected");
  await page.locator("#tunnel-toggle").click();
  await expect(page.locator("#state-line")).toHaveText("Отключено");
  expect(await posted(page, "disconnect")).toHaveLength(1);
});

test("picking another server while connected connects to it", async ({ page }) => {
  await open(page, "connected");
  await page.locator("#profile-pick").click();
  await page.getByRole("option", { name: "VLESS Reality, Франкфурт" }).click();
  await expect(page.locator(".profile-name")).toHaveText("VLESS Reality, Франкфурт");
  expect((await posted(page, "connect")).map((c) => c.body)).toEqual([{ profile: "p2" }]);
});

test("error shows the catalog text and the hint, never the code", async ({ page }) => {
  await open(page, "error");
  await expect(page.locator("#state-line")).toHaveText("Ошибка");
  await expect(page.locator("#error-text")).toHaveText(ru["error.device_limit"]);
  await expect(page.locator("#error-hint")).toHaveText(ru["error.device_limit.hint"]);
  await expect(page.locator("body")).not.toContainText("device_limit");
});

test("conflict: both buttons, force only on the second", async ({ page }) => {
  await open(page, "conflict");
  const keep = page.getByRole("button", { name: "Оставить как есть" });
  const force = page.getByRole("button", { name: "Включить Zatvor" });
  await expect(keep).toBeVisible();
  await expect(force).toBeVisible();
  expect(await posted(page, "proxy/resolve-conflict")).toEqual([]);

  await keep.click();
  await expect(page.locator("#state-line")).toHaveText("Подключено");
  expect((await posted(page, "proxy/resolve-conflict")).map((c) => c.body)).toEqual([{ force: false }]);

  await open(page, "conflict");
  await page.getByRole("button", { name: "Включить Zatvor" }).click();
  await expect(page.locator("#state-line")).toHaveText("Подключено");
  expect((await posted(page, "proxy/resolve-conflict")).map((c) => c.body)).toEqual([{ force: true }]);
  await expect(page.locator("#conflict")).toHaveCount(0);
});

test("daemon down offers to start it", async ({ page }) => {
  await open(page, "daemon-down");
  await expect(page.getByRole("heading", { name: "Zatvor не запущен" })).toBeVisible();
  await page.getByRole("button", { name: "Запустить" }).click();
  await expect(page.locator("#state-line")).toHaveText("Отключено");
  expect((await calls(page)).filter((c) => c.path === "start_daemon")).toHaveLength(1);
});

test("dev tools on and disconnected warns that Claude Code and VS Code lose the network", async ({ page }) => {
  await open(page, "dev-tools-down");
  await expect(page.locator("#devtools-toggle")).toHaveAttribute("aria-checked", "true");
  await expect(page.locator("#devtools-note")).toHaveText(ru["devtools.failClosed"]);
  await page.locator("#devtools-toggle").click();
  expect((await posted(page, "devtools")).map((c) => c.body)).toEqual([{ on: false }]);
  await expect(page.locator("#devtools-note")).toHaveCount(0);
});

test("safe mode shows the badge", async ({ page }) => {
  await open(page, "safe");
  await expect(page.locator("#safe-badge")).toHaveText("Безопасный режим");
  await open(page, "connected");
  await expect(page.locator("#safe-badge")).toHaveCount(0);
});

test("check posts one request and shows the result", async ({ page }) => {
  await open(page, "connected");
  await page.locator("#check").click();
  await expect(page.locator("#toast")).toHaveText("Туннель работает: 185.12.40.17");
  expect(await posted(page, "check")).toHaveLength(1);
});

test("menu: language and theme are saved as one settings write each; quit is a command", async ({ page }) => {
  await open(page, "connected");
  await page.locator("#open-menu").click();
  await page.getByRole("menuitemradio", { name: "English" }).click();
  expect((await posted(page, "settings")).map((c) => (c.body as { ui: unknown }).ui)).toEqual([{ lang: "en", theme: "system" }]);
  await expect(page.locator("#state-line")).toHaveText("Connected");
  await page.getByRole("menuitemradio", { name: "Dark" }).click();
  await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
  await page.getByRole("menuitem", { name: en["menu.quit"] }).click();
  expect((await calls(page)).filter((c) => c.path === "quit")).toHaveLength(1);
});

test("panel buttons open the panel", async ({ page }) => {
  await open(page, "connected");
  await page.locator("#panel").click();
  await page.locator("#open-panel").click();
  expect((await calls(page)).filter((c) => c.path === "open_panel")).toHaveLength(2);
});

for (const scenario of SCENARIOS) {
  test(`no-inline-style: ${scenario}`, async ({ page }) => {
    await open(page, scenario);
    await page.waitForTimeout(100);
    await expect(page.locator("[style]")).toHaveCount(0);
  });
}

for (const scheme of ["dark", "light"] as const) {
  for (const scenario of ["connected", "error", "conflict", "daemon-down"]) {
    test(`screenshot ${scenario} ${scheme}`, async ({ page }) => {
      await page.emulateMedia({ colorScheme: scheme, reducedMotion: "reduce" });
      await open(page, scenario);
      await expect(page.locator("#exit-ip, #error-text, #conflict, #start-daemon").first()).toBeVisible();
      await page.evaluate(() => document.fonts.ready);
      await page.waitForTimeout(150);
      await expect(page).toHaveScreenshot(`${scenario}-${scheme}.png`);
    });
  }
}
