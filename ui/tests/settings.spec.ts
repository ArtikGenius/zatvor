import { expect, test as base, type Page } from "@playwright/test";
import ru from "../src/i18n/ru.json" with { type: "json" };

// As in panel.spec.ts: every test fails on a request off the page's origin and on a page error.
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

async function open(page: Page, scenario: string, section: string) {
  await page.goto(`/panel.html?fake=${scenario}#${section}`);
  await page.locator(".shell main h1").waitFor();
}

const calls = (page: Page) => page.evaluate(() => window.__fakeCalls ?? []);
const sent = async (page: Page, path: string, method?: string) =>
  (await calls(page)).filter((c) => c.method !== "GET" && c.method !== "CMD" && c.path === path && (!method || c.method === method));

const BASE_SETTINGS = {
  version: 2,
  ports: { Mixed: 10808, Probe: 10809, DevTools: 10810, API: 10811 },
  activeProfile: "p1",
  devTools: false,
  logLevel: "info",
  updateOnStart: false,
  localApiPort: 0,
  startAtLogin: false,
  ui: { lang: "", theme: "system" },
  protection: { enabled: false, mode: "tunnel", keepFrozen: false, closeAfterSec: 60, groups: [], trusted: [], failover: { enabled: false, profiles: [] } },
};

test("settings-persist: each switch is one PUT with the full settings from GET", async ({ page }) => {
  await open(page, "connected", "settings");

  await page.locator("#start-at-login").click();
  await expect(page.locator("#start-at-login")).toHaveAttribute("aria-checked", "true");
  let puts = await sent(page, "settings", "PUT");
  expect(puts).toHaveLength(1);
  expect(puts[0].body).toEqual({ ...BASE_SETTINGS, startAtLogin: true });

  await page.locator("#update-on-start").click();
  await expect(page.locator("#update-on-start")).toHaveAttribute("aria-checked", "true");
  puts = await sent(page, "settings", "PUT");
  expect(puts).toHaveLength(2);
  expect(puts[1].body).toEqual({ ...BASE_SETTINGS, startAtLogin: true, updateOnStart: true });

  await page.locator("#log-level").selectOption("debug");
  await expect.poll(async () => (await sent(page, "settings", "PUT")).length).toBe(3);
  puts = await sent(page, "settings", "PUT");
  expect(puts[2].body).toEqual({ ...BASE_SETTINGS, startAtLogin: true, updateOnStart: true, logLevel: "debug" });

  await page.locator("#start-at-login").click();
  await expect(page.locator("#start-at-login")).toHaveAttribute("aria-checked", "false");
  puts = await sent(page, "settings", "PUT");
  expect(puts).toHaveLength(4);
  expect((puts[3].body as { startAtLogin: boolean }).startAtLogin).toBe(false);
});

test("start-at-login: a build with no autostart entry hides the switch and says why", async ({ page }) => {
  await open(page, "portable", "settings");
  await expect(page.locator("#start-at-login")).toHaveCount(0);
  await expect(page.locator("#start-at-login-off")).toHaveText(ru["set.startAtLogin.portable"]);
  await expect(page.locator("#update-on-start")).toBeVisible();
  await open(page, "connected", "settings");
  await expect(page.locator("#start-at-login")).toBeVisible();
  await expect(page.locator("#start-at-login-off")).toHaveCount(0);
});

test("theme-lang: the choice applies at once and survives a reload", async ({ page }) => {
  await open(page, "connected", "settings");
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("Настройки");

  await page.getByRole("radio", { name: "English" }).check();
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("Settings");
  await expect(page.locator("html")).toHaveAttribute("lang", "en");
  await expect(page.getByRole("navigation").getByRole("link").first()).toHaveText("Overview");
  const puts = await sent(page, "settings", "PUT");
  expect(puts).toHaveLength(1);
  expect((puts[0].body as { ui: unknown }).ui).toEqual({ lang: "en", theme: "system" });

  await page.getByRole("radio", { name: "Light" }).check();
  await expect(page.locator("html")).toHaveAttribute("data-theme", "light");

  await page.reload();
  await page.locator(".shell main h1").waitFor();
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("Settings");
  await expect(page.locator("html")).toHaveAttribute("lang", "en");
  await expect(page.locator("html")).toHaveAttribute("data-theme", "light");
  await expect(page.getByRole("radio", { name: "Light" })).toBeChecked();

  await page.getByRole("radio", { name: "Like the system" }).last().check();
  await expect(page.locator("html")).not.toHaveAttribute("data-theme", /.*/);
});

test("diagnostics: the save dialog, then a notice with the path; cancelling says nothing", async ({ page }) => {
  await open(page, "connected", "settings");
  await page.getByRole("button", { name: "Сохранить файл…" }).click();
  await expect(page.locator("#toast")).toContainText("Диагностика сохранена:");
  expect((await calls(page)).filter((c) => c.path === "save_diag")).toHaveLength(1);

  await page.evaluate(() => {
    window.__fakeDiag = null;
  });
  await page.locator("#toast").evaluate((el) => el.remove()).catch(() => undefined);
  await page.getByRole("button", { name: "Сохранить файл…" }).click();
  await expect.poll(async () => (await calls(page)).filter((c) => c.path === "save_diag").length).toBe(2);
});

test("safe mode: the badge and its explanation appear in settings only in safe mode", async ({ page }) => {
  await open(page, "safe", "settings");
  const note = page.locator("#safe-note");
  await expect(note).toContainText("Безопасный режим");
  await expect(note).toContainText("не меняет системные настройки");
  await page.goto("/panel.html?fake=connected#settings");
  await page.locator(".shell main h1").waitFor();
  await expect(page.locator("#safe-note")).toHaveCount(0);
});

test("routing-change: the new source is one PATCH and the page says when it applies", async ({ page }) => {
  await open(page, "connected", "routing");
  const card = page.locator('section[data-sub="s1"]');
  await expect(card.getByRole("radio", { name: "Как прислал провайдер" })).toBeChecked();
  await expect(card.getByRole("radio", { name: "Профиль маршрутизации Happ" })).toBeDisabled();
  await expect(card).not.toContainText("Применится при следующем подключении");

  await card.getByRole("radio", { name: "Всё через туннель, кроме российского" }).check();
  await expect(card).toContainText("Применится при следующем подключении");
  const patches = await sent(page, "subscriptions/s1", "PATCH");
  expect(patches).toHaveLength(1);
  expect(patches[0].body).toEqual({ routing: { kind: "preset", preset: "all-except-ru" } });

  await card.getByRole("button", { name: "Переподключить" }).click();
  await expect(card).not.toContainText("Применится при следующем подключении");
  expect(await sent(page, "disconnect")).toHaveLength(1);
  const connects = await sent(page, "connect");
  expect(connects).toHaveLength(1);
  expect(connects[0].body).toEqual({ profile: "p1" });
});

test("routing: no reconnect button when the tunnel is off; the provider source only when there is one", async ({ page }) => {
  await open(page, "manual", "routing");
  const manual = page.locator('section[data-sub="manual"]');
  await expect(manual.getByRole("radio", { name: "Как прислал провайдер" })).toHaveCount(0);
  await expect(page.locator('section[data-sub="s1"]').getByRole("radio", { name: "Как прислал провайдер" })).toHaveCount(1);

  await page.goto("/panel.html?fake=disconnected#routing");
  await page.locator(".shell main h1").waitFor();
  const card = page.locator('section[data-sub="s1"]');
  await card.getByRole("radio", { name: "Только выбранное" }).check();
  await expect(card).toContainText("Применится при следующем подключении");
  await expect(card.getByRole("button", { name: "Переподключить" })).toHaveCount(0);
});

test("routing: a Happ routing link is one import for that subscription, then it can be chosen", async ({ page }) => {
  await open(page, "connected", "routing");
  const card = page.locator('section[data-sub="s1"]');
  await card.locator("summary").click();
  await card.getByLabel("Ссылка happ:// с правилами или файл").fill("happ://routing/onadd/e30=");
  await card.getByRole("button", { name: "Добавить правила" }).click();
  await expect(card.getByRole("radio", { name: "Профиль маршрутизации Happ" })).toBeEnabled();
  const imports = await sent(page, "import");
  expect(imports).toHaveLength(1);
  expect(imports[0].body).toEqual({ text: "happ://routing/onadd/e30=", subscription: "s1" });
  expect(await page.locator("body").innerText()).not.toContain("happ://routing/onadd");

  await card.getByRole("radio", { name: "Профиль маршрутизации Happ" }).check();
  const patches = await sent(page, "subscriptions/s1", "PATCH");
  expect(patches[0].body).toEqual({ routing: { kind: "happ" } });
});

test("dev tools: the switch is one request, the targets come from the API, the notes are plain", async ({ page }) => {
  await open(page, "disconnected", "routing");
  await expect(page.locator("#devtools-note")).toHaveCount(0);
  await expect(page.locator("#devtools-restricted")).toContainText("Restricted");
  await expect(page.locator("#devtools-codex")).toContainText("respect_system_proxy");

  await page.locator("#devtools-toggle").click();
  await expect(page.locator("#devtools-toggle")).toHaveAttribute("aria-checked", "true");
  const posts = await sent(page, "devtools");
  expect(posts).toHaveLength(1);
  expect(posts[0].body).toEqual({ on: true });
  const list = page.locator("#devtools-targets li");
  await expect(list).toHaveCount(7);
  await expect(list.filter({ hasText: "Claude Code" })).toContainText("включено");
  await expect(list.filter({ hasText: "VS Code" })).toContainText("не найдено");
  await expect(page.locator("#devtools-note")).toContainText("у Claude Code и VS Code нет сети");
  await expect(page.locator("#devtools-codex-found")).toContainText("respect_system_proxy = true");

  await page.locator("#devtools-toggle").click();
  await expect(page.locator("#devtools-targets")).toHaveCount(0);
  expect(await sent(page, "devtools")).toHaveLength(2);
});

test("dev tools already on: the list is read (GET, no POST) when the section opens, no fail-closed note while connected", async ({ page }) => {
  await open(page, "dev-tools-on", "routing");
  await expect(page.locator("#devtools-targets li")).toHaveCount(7);
  await expect(page.locator("#devtools-note")).toHaveCount(0);
  // Opening the panel only reads: nothing is applied.
  expect((await calls(page)).filter((c) => c.path === "devtools" && c.method === "GET")).toHaveLength(1);
  expect(await sent(page, "devtools")).toHaveLength(0);
});

test("about: versions, the network section and the licence list, in the UI language", async ({ page }) => {
  await open(page, "connected", "about");
  const facts = page.locator("#about-facts");
  await expect(facts).toContainText("0.1.0");
  await expect(facts).toContainText("26.11.9");
  await expect(page.locator("#about-net")).toContainText("Телеметрии нет");
  await expect(page.locator("#about-net")).toContainText("x-hwid");
  await page.locator("#about-licence summary").click();
  await expect(page.locator("#about-licence pre")).toContainText("Xray-core (MPL-2.0)");

  await page.evaluate(() => {
    document.documentElement.lang = "en";
  });
  await page.goto("/panel.html?fake=connected#settings");
  await page.locator(".shell main h1").waitFor();
  await page.getByRole("radio", { name: "English" }).check();
  await page.goto("/panel.html?fake=connected#about");
  await page.locator(".shell main h1").waitFor();
  await expect(page.locator("#about-net")).toContainText("There is no telemetry");
  expect(ru["about.net.title"]).toBe("Что Zatvor отправляет в сеть");
});

for (const section of ["routing", "settings", "about"]) {
  test(`no-inline-style: ${section}`, async ({ page }) => {
    await open(page, "dev-tools-on", section);
    await expect(page.locator("[style]")).toHaveCount(0);
  });
}

test("«Когда что-то не так»: three choices saved as onProblem while the service works", async ({ page }) => {
  await open(page, "guarded", "settings");
  const group = page.getByRole("radiogroup", { name: "Когда что-то не так" });
  await expect(group.getByRole("radio")).toHaveCount(3);
  await expect(group.locator("label")).toHaveText(["Отключать сеть", "Отключать сеть и замораживать", "Только замораживать"]);
  await expect(group.getByRole("radio", { name: "Отключать сеть", exact: true })).toBeChecked();
  await expect(page.locator("#onproblem-off")).toHaveCount(0);
  await group.getByRole("radio", { name: "Только замораживать" }).check();
  await expect.poll(async () => ((await sent(page, "protection", "PUT")).at(-1)?.body as { onProblem?: string } | undefined)?.onProblem).toBe("freeze");
  await group.getByRole("radio", { name: "Отключать сеть и замораживать" }).check();
  await expect.poll(async () => ((await sent(page, "protection", "PUT")).at(-1)?.body as { onProblem?: string } | undefined)?.onProblem).toBe("block+freeze");
});

test("«Когда что-то не так» is off, with the reason, when the service is not ok", async ({ page }) => {
  await open(page, "guarded", "settings");
  const group = page.getByRole("radiogroup", { name: "Когда что-то не так" });
  const cases: [string, string, string?][] = [
    ["absent", "Служба не установлена (портативная версия)", "safe_mode"],
    ["absent", "Служба не установлена"],
    ["stopped", "Служба остановлена"],
    ["version", "Служба другой версии — переустановите Затвор"],
    ["error", "Служба не отвечает"],
  ];
  for (const [state, text, reason] of cases) {
    await page.evaluate(([s, r]) => window.__fakeEmit?.("daemon:helper", { state: s, reason: r }), [state, reason] as const);
    await expect(page.locator("#onproblem-off")).toHaveText(text);
    for (const r of await group.getByRole("radio").all()) await expect(r).toBeDisabled();
  }
  await page.evaluate(() => window.__fakeEmit?.("daemon:helper", { state: "ok", version: "0.1.0" }));
  await expect(page.locator("#onproblem-off")).toHaveCount(0);
  for (const r of await group.getByRole("radio").all()) await expect(r).toBeEnabled();
  expect(await sent(page, "protection", "PUT")).toEqual([]);
});

test.describe("screenshots", () => {
  for (const scheme of ["dark", "light"] as const) {
    test(`screenshot settings ${scheme}`, async ({ page }) => {
      await page.emulateMedia({ colorScheme: scheme, reducedMotion: "reduce" });
      await open(page, "safe", "settings");
      await page.evaluate(() => document.fonts.ready);
      await page.waitForTimeout(150);
      await expect(page).toHaveScreenshot(`settings-${scheme}.png`);
    });
  }
});
