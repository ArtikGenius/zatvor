import { expect, test as base, type Page } from "@playwright/test";
import ru from "../src/i18n/ru.json" with { type: "json" };

// Time is fixed and the zone is Moscow: "Туннель упал в 21:41" and the
// countdown read the same on every machine.
const NOW = new Date("2026-12-03T21:41:42+03:00");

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
test.use({ timezoneId: "Europe/Moscow" });

async function open(page: Page, scenario: string) {
  await page.clock.setFixedTime(NOW);
  await page.goto(`/popup.html?fake=${scenario}`);
  await page.locator("#app .popup").waitFor();
}

const calls = (page: Page) => page.evaluate(() => window.__fakeCalls ?? []);
const posted = async (page: Page, path: string) => (await calls(page)).filter((c) => c.method !== "GET" && c.path === path);
const rows = (page: Page) => page.locator(".app-row");
const rowText = async (page: Page) => (await rows(page).allInnerTexts()).map((x) => x.replace(/\s+/g, " ").trim());

test("protected: the rule, one row per app, the checks line and three footer buttons", async ({ page }) => {
  await open(page, "protected");
  await expect(page.locator("#state-line")).toHaveText("Защита включена");
  await expect(page.locator("#protection .under")).toHaveText("Под защитой: только через туннель Zatvor");
  expect(await rowText(page)).toEqual(["Claude работает", "Claude Code работает, 3 процесса", "Codex не запущен", "Cursor не запущен"]);
  await expect(page.locator("#exit-country + .muted")).toHaveText("IPv6 нет, DNS через туннель");
  await expect(page.locator(".footer button")).toHaveText(["Пауза", "Проверить", "Панель"]);
  await expect(page.locator("#user-paused")).toHaveCount(0);
});

test("without protection the footer keeps its two buttons", async ({ page }) => {
  await open(page, "connected");
  await expect(page.locator(".footer button")).toHaveText(["Проверить", "Панель"]);
  await expect(page.locator("#protection")).toHaveCount(0);
});

test("elevated and bypass apps are not protected, in words", async ({ page }) => {
  // The rows come with the protection view, after the popup itself: poll
  // instead of reading once (CI read an empty list).
  await open(page, "elevated");
  await expect.poll(async () => (await rowText(page))[0]).toBe("Claude не защищён: запущен от администратора");
  await open(page, "bypass");
  await expect.poll(() => rowText(page)).toEqual(["Claude работает", "Codex не защищён: идёт мимо прокси"]);
});

test("protection-only: the card, the rule by countries, the route and the help link", async ({ page }) => {
  await open(page, "protection-only");
  await expect(page.locator("#state-line")).toHaveText("Защита включена");
  await expect(page.locator("#exit-ip")).toHaveText("91.64.1.18");
  await expect(page.locator("#exit-country")).toHaveText("Германия");
  await expect(page.locator("#route-line")).toHaveText("Маршрут до claude.ai подтверждён 40 с назад");
  await expect(page.locator("#only-card")).toContainText("Только защита");
  await expect(page.locator("#only-card")).toContainText(ru["protect.only.text"]);
  await expect(page.locator("#protection .under")).toHaveText("Под защитой: Германия, Нидерланды");
  expect(await rowText(page)).toEqual(["Claude работает", "ChatGPT работает", "Codex в терминале не защищён: идёт мимо прокси"]);
  await expect(page.locator("#tunnel-toggle")).toHaveCount(0);
  await page.locator("#only-help").click();
  expect((await calls(page)).filter((c) => c.path === "open_panel")).toHaveLength(1);
});

test("a give-up marker and the warnings are lines, never raw codes", async ({ page }) => {
  await open(page, "giveup");
  const notes = page.locator("#protection .note");
  await expect(notes).toHaveCount(3);
  await expect(notes.nth(0)).toContainText("оставив программы на паузе: 4");
  await expect(page.locator("body")).not.toContainText("adopt_pending");
  await expect(page.locator("body")).not.toContainText("dns_resolver");
});

test("pause: a menu, then the warning, and no request before the confirm", async ({ page }) => {
  await open(page, "pause-confirm");
  await page.locator("#pause").click();
  await expect(page.getByRole("menuitem")).toHaveText(["На 15 минут", "На 1 час"]);
  await page.getByRole("menuitem", { name: "На 15 минут" }).click();
  await expect(page.locator("#pause-warning")).toContainText("Программы будут выходить в сеть без проверки адреса");
  expect(await posted(page, "protection/pause")).toEqual([]);
  await page.locator("#pause-cancel").click();
  await expect(page.locator("#pause-warning")).toHaveCount(0);
  expect(await posted(page, "protection/pause")).toEqual([]);

  await page.locator("#pause").click();
  await page.getByRole("menuitem", { name: "На 15 минут" }).click();
  await page.locator("#pause-confirm").click();
  await expect(page.locator("#user-paused")).toContainText("Защита на паузе до 21:56");
  expect((await posted(page, "protection/pause")).map((c) => c.body)).toEqual([{ minutes: 15 }]);
  // Paused: no second pause, and the rows no longer claim protection.
  await expect(page.locator("#pause")).toBeDisabled();
  expect(await rowText(page)).toEqual(["Claude без защиты", "Claude Code без защиты", "Codex не запущен", "Cursor не запущен"]);
  await expect(page.locator("#state-line")).toHaveText("Защита на паузе");
});

test("an hour's pause asks for 60 minutes", async ({ page }) => {
  await open(page, "pause-confirm");
  await page.locator("#pause").click();
  await page.getByRole("menuitem", { name: "На 1 час" }).click();
  await page.locator("#pause-confirm").click();
  await expect(page.locator("#user-paused")).toContainText("до 22:41");
  expect((await posted(page, "protection/pause")).map((c) => c.body)).toEqual([{ minutes: 60 }]);
});

test("escape closes the pause menu without a request", async ({ page }) => {
  await open(page, "pause-confirm");
  await page.locator("#pause").click();
  await expect(page.locator("#pause-15")).toBeFocused(); // the menu's key handler is attached by then
  await page.keyboard.press("Escape");
  await expect(page.getByRole("menu")).toHaveCount(0);
  expect(await posted(page, "protection/pause")).toEqual([]);
});

test("paused by the user: the warn card and the button that ends it", async ({ page }) => {
  await open(page, "user-paused");
  await expect(page.locator("#user-paused")).toContainText("Защита на паузе до 21:56");
  await page.getByRole("button", { name: "Включить защиту" }).click();
  await expect(page.locator("#user-paused")).toHaveCount(0);
  expect(await posted(page, "protection/resume")).toHaveLength(1);
  await expect(page.locator("#pause")).toBeEnabled();
});

test("frozen apps: the paused popup", async ({ page }) => {
  await open(page, "paused");
  await expect(page.locator("#paused")).toBeVisible();
  await expect(page.locator(".state-line")).toHaveText("Программы на паузе");
  await expect(page.locator("#frozen-reason")).toHaveText("Туннель упал в 21:41");
  await expect(page.locator("#countdown")).toHaveText("42");
  await expect(page.locator(".count-unit")).toHaveText("секунды");
  await expect(page.locator("#paused")).toContainText("Переподключаюсь к Hysteria2-DNS, Амстердам");
  await expect(page.locator("#paused")).toContainText("Если не вернётся, закрою программы, не размораживая их");
  expect(await rowText(page)).toEqual(["Claude на паузе", "Claude Code на паузе, 3 процесса", "Codex не запущен"]);
  await expect(page.locator("#paused")).toContainText("Остальные программы и браузер работают как обычно, напрямую");
  await expect(page.locator("#paused button")).toHaveText(["Переподключить сейчас", "Не закрывать", "Закрыть сейчас"]);
});

test("a cut group: the network is off, no countdown, one polite «Закрыть программы»", async ({ page }) => {
  await open(page, "cut");
  await expect(page.locator("#paused")).toBeVisible();
  await expect(page.locator(".state-line")).toHaveText("Сеть программ отключена");
  await expect(page.locator("#frozen-reason")).toHaveText("Сеть программ отключена — VPN недоступен");
  await expect(page.locator("#cut-reason")).toHaveText("Туннель упал в 21:41");
  await expect(page.locator("#countdown")).toHaveCount(0);
  await expect(page.locator("#paused")).not.toContainText("закрою программы");
  expect(await rowText(page)).toEqual(["Claude сеть отключена", "Claude Code сеть отключена", "Codex не запущен"]);
  await expect(page.locator("#keep")).toHaveCount(0);
  await expect(page.locator("#paused button")).toHaveText(["Переподключить сейчас", "Закрыть программы"]);
  await page.getByRole("button", { name: "Закрыть программы" }).click();
  await expect(page.locator("#paused")).toHaveCount(0);
  const closes = await posted(page, "protection/close");
  expect(closes).toHaveLength(1);
  expect(closes[0].body ?? null).toBeNull();
});

test("the blocks' rows: only through Zatvor, needs routing with a switch, frozen by arguments, close pending", async ({ page }) => {
  await open(page, "protected-blocks");
  await expect.poll(() => rowText(page)).toEqual([
    "Claude только через Затвор",
    "Codex нужна маршрутизация для инструментов Без «Маршрутизации для инструментов» у программы нет сети",
    "Cursor будет заморожена: выбрана по аргументам",
    "Claude Code Не закрылась: ждёт ответа в окне программы",
  ]);
  await page.getByRole("switch", { name: "Включить маршрутизацию для инструментов" }).click();
  expect(await posted(page, "devtools")).toEqual([expect.objectContaining({ body: { on: true } })]);
});

test("safe mode: the paused and the protected popup say nothing is really frozen", async ({ page }) => {
  await open(page, "paused-safe");
  await expect(page.locator("#paused #safe-note")).toHaveText(ru["protect.safe"]);
  await expect(page.locator("#safe-note")).toContainText("безопасном режиме программы не замораживаются");
  await open(page, "protected-safe");
  await expect(page.locator("#protection #safe-note")).toHaveText(ru["protect.safe"]);
  await open(page, "paused");
  await expect(page.locator("#safe-note")).toHaveCount(0);
  await open(page, "protected");
  await expect(page.locator("#safe-note")).toHaveCount(0);
});

test("the countdown moves every second", async ({ browser }) => {
  const ctx = await browser.newContext({ locale: "ru-RU", viewport: { width: 360, height: 560 }, timezoneId: "Europe/Moscow" });
  const page = await ctx.newPage();
  await page.goto("/popup.html?fake=paused");
  await page.locator("#countdown").waitFor();
  const first = Number(await page.locator("#countdown").innerText());
  await expect.poll(async () => Number(await page.locator("#countdown").innerText()), { timeout: 5000 }).toBeLessThan(first);
  await ctx.close();
});

test("Закрыть сейчас sends one close request", async ({ page }) => {
  await open(page, "paused");
  await page.getByRole("button", { name: "Закрыть сейчас" }).click();
  await expect(page.locator("#paused")).toHaveCount(0);
  const closes = await posted(page, "protection/close");
  expect(closes).toHaveLength(1);
  expect(closes[0].body ?? null).toBeNull();
  expect(await rowText(page)).toContain("Claude закрыт");
});

test("Не закрывать keeps this episode: one keep request for the group, no countdown", async ({ page }) => {
  await open(page, "paused");
  await page.getByRole("button", { name: "Не закрывать" }).click();
  expect((await posted(page, "protection/keep")).map((c) => c.body)).toEqual([{ group: "g1" }]);
  await expect(page.locator("#countdown")).toHaveCount(0);
  await expect(page.locator("#paused")).toContainText("Программы остаются на паузе, пока вы не решите");
  await expect(page.locator("#keep")).toBeDisabled();
  expect(await posted(page, "settings")).toEqual([]);
});

test("a kept group shows no countdown from the start", async ({ page }) => {
  await open(page, "paused-kept");
  await expect(page.locator("#countdown")).toHaveCount(0);
  await expect(page.locator("#keep")).toBeDisabled();
});

test("Переподключить сейчас connects the profile again", async ({ page }) => {
  await open(page, "paused");
  await page.getByRole("button", { name: "Переподключить сейчас" }).click();
  expect((await posted(page, "connect")).map((c) => c.body)).toEqual([{ profile: "p1" }]);
});

test("a freeze that arrives while the popup is open switches to the paused view", async ({ page }) => {
  await open(page, "protected");
  await expect(page.locator("#paused")).toHaveCount(0);
  await page.evaluate(() => {
    const frozen = {
      enabled: true, mode: "tunnel", trusted: false, canUndo: false, warnings: [],
      checks: { tunnel: { status: "bad", at: "", gen: 1 }, ipv6: { status: "none", at: "", gen: 1 }, route: [], dns: { status: "", at: "", gen: 0 }, dnsConfig: { status: "ok", at: "", gen: 1 }, timeZone: { status: "", at: "", gen: 0 } },
      groups: [{ id: "g1", name: "Claude", state: "suspect", since: new Date().toISOString(), closeAt: new Date(Date.now() + 60_000).toISOString(), reason: "tunnel_down", apps: [{ id: "claude", name: "Claude", status: "frozen", procs: 1 }] }],
    };
    window.__fakeEmit!("daemon:protection", frozen);
  });
  await expect(page.locator("#paused")).toBeVisible();
  await expect(page.locator("#countdown")).toHaveText("60");
});

test("a notice is a toast in the safe (portable) build and nothing in the live one", async ({ page }) => {
  const notice = { kind: "paused", quiet: false, text: { ru: "Программы на паузе: туннель упал", en: "Apps paused: the tunnel dropped" } };
  await open(page, "safe");
  await page.evaluate((n) => window.__fakeEmit!("daemon:notify", n), notice);
  await expect(page.locator("#toast")).toHaveText("Программы на паузе: туннель упал");
  await open(page, "protected");
  await page.evaluate((n) => window.__fakeEmit!("daemon:notify", n), notice);
  await page.waitForTimeout(150);
  await expect(page.locator("#toast")).toHaveText("");
});

test("a notice without text falls back to its kind's text, never a raw code", async ({ page }) => {
  await open(page, "safe");
  await page.evaluate(() => window.__fakeEmit!("daemon:notify", { kind: "freeze_failed", quiet: true, text: {} }));
  await expect(page.locator("#toast")).toHaveText(ru["notice.freeze_failed"]);
});

for (const scenario of ["protected", "protected-safe", "pause-confirm", "user-paused", "paused", "paused-safe", "paused-kept", "protection-only", "elevated", "bypass", "giveup", "cut", "protected-blocks"]) {
  test(`no-inline-style: ${scenario}`, async ({ page }) => {
    await open(page, scenario);
    await page.waitForTimeout(100);
    await expect(page.locator("[style]")).toHaveCount(0);
  });
}

for (const scheme of ["dark", "light"] as const) {
  for (const scenario of ["protected", "paused", "paused-safe", "cut"]) {
    test(`screenshot protection ${scenario} ${scheme}`, async ({ page }) => {
      await page.emulateMedia({ colorScheme: scheme, reducedMotion: "reduce" });
      await open(page, scenario);
      await expect(page.locator("#protection, #paused").first()).toBeVisible();
      await page.evaluate(() => document.fonts.ready);
      await page.waitForTimeout(150);
      await expect(page).toHaveScreenshot(`${scenario}-${scheme}.png`);
    });
  }
}
