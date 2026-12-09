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

test.use({ viewport: { width: 1040, height: 760 }, timezoneId: "Europe/Moscow" });

const calls = (page: Page) => page.evaluate(() => window.__fakeCalls ?? []);
const puts = async (page: Page) => (await calls(page)).filter((c) => c.method === "PUT" && c.path === "protection");

async function panel(page: Page, scenario: string, section: string) {
  await page.goto(`/panel.html?fake=${scenario}#${section}`);
  await page.locator(".shell main h1").waitFor();
}

const rgb = (page: Page, selector: string) => page.locator(selector).evaluate((el) => getComputedStyle(el).color);

test("overview: the checks card and the weekly health card (the mockup's numbers)", async ({ page }) => {
  await panel(page, "health", "overview");
  await expect(page.locator("#state-line")).toContainText("Защита включена, туннель работает 12 ч 40 мин");
  await expect(page.locator("#exit-country")).toContainText("Так вас видят Claude, ChatGPT и проверочные сервисы.");
  const card = page.locator("#checks-card");
  await expect(card.locator("h2")).toHaveText("Проверки");
  await expect(card.locator("#check-route")).toContainText("Маршрут до Claude и ChatGPT");
  await expect(card.locator("#check-route")).toContainText("Сервисы видят 185.12.40.17, Нидерланды");
  await expect(card.locator("#check-ipv4")).toContainText("3 из 3 сервисов совпали");
  await expect(card.locator("#check-ipv6")).toContainText("На этом компьютере IPv6 нет, утечь нечему");
  await expect(card.locator("#check-tz")).toContainText("Москва при IP из Нидерландов: сайты это видят");
  await expect(card.locator("#check-tz")).toHaveAttribute("data-tone", "warn");
  await expect(card.locator("#check-dns")).toContainText("Домены ИИ-сервисов разрешаются через туннель");
  for (const id of ["route", "ipv4", "ipv6", "dns"]) await expect(card.locator(`#check-${id}`)).toHaveAttribute("data-tone", "ok");

  const health = page.locator("#health");
  await expect(health.locator("h2")).toHaveText("Здоровье VPN за неделю");
  await expect(health.locator("#health-drops")).toHaveText("4");
  await expect(health).toContainText("падения, неделей раньше 9");
  await expect(health.locator("#health-pause")).toHaveText("6 с");
  await expect(health.locator("#health-closed")).toHaveText("0");
  await expect(health).toContainText("раз закрывал программы");
  await expect(health.locator("meter")).toHaveCount(24);
  await expect(health.locator("#health-sentence")).toHaveText(
    "Чаще всего туннель падает с 8 до 10 утра. Если так продолжится, Zatvor предложит запасной профиль.",
  );
  // The busiest hour is the tallest bar.
  const values = await health.locator("meter").evaluateAll((ms) => ms.map((m) => (m as HTMLMeterElement).value));
  expect(values[8]).toBe(Math.max(...values));
});

test("overview: no stats and no protection view show nothing of the health card", async ({ page }) => {
  await panel(page, "connected", "overview");
  await expect(page.locator("#health")).toHaveCount(0);
  await expect(page.locator("#checks-card")).toHaveCount(0);
  await expect(page.locator("#last-check")).toBeVisible();
});

test("checks-unknown-grey: a check that could not run is grey with 'не удалось проверить', never green", async ({ page }) => {
  await panel(page, "checks-unknown", "checks");
  // The service row is not an address check: it reports on the service, not "unknown".
  const rows = page.locator(".check:not(#check-helper)");
  await expect(rows).toHaveCount(5);
  for (const r of await rows.all()) {
    await expect(r).toHaveAttribute("data-tone", "unknown");
    await expect(r).toContainText(ru["chk.unknown"]);
    await expect(r.locator("svg")).toHaveAttribute("aria-label", ru["chk.status.unknown"]);
  }
  await expect(page.locator("[data-tone=ok]:not(#check-helper)")).toHaveCount(0);
  // The overview card says the same.
  await page.goto("/panel.html?fake=checks-unknown#overview");
  await page.locator("#checks-card").waitFor();
  await expect(page.locator("#checks-card [data-tone=ok]")).toHaveCount(0);
  await expect(page.locator("#checks-card .check", { hasText: ru["chk.unknown"] })).toHaveCount(5);
});

test("checks: unknown is the muted grey, different from the green of a passed check", async ({ page }) => {
  await panel(page, "checks-mixed", "checks");
  await expect(page.locator("#check-route")).toHaveAttribute("data-tone", "bad");
  await expect(page.locator("#check-ipv6")).toHaveAttribute("data-tone", "unknown");
  await expect(page.locator("#check-ipv6")).toContainText("не удалось проверить");
  await expect(page.locator("#check-ipv4")).toHaveAttribute("data-tone", "ok");
  await expect(page.locator("#check-dns")).toHaveAttribute("data-tone", "warn");
  await expect(page.locator("#check-dns")).toContainText("DNS-сервер не в стране выхода, 8.8.8.8");
  const grey = await rgb(page, "#check-ipv6 svg");
  expect(grey).toBe(await rgb(page, "#check-ipv6 .check-text"));
  expect(grey).not.toBe(await rgb(page, "#check-ipv4 svg"));
  // Each check has its time; the route lists its services.
  await expect(page.locator("#check-ipv4 .check-at")).toContainText("Проверено");
  await expect(page.locator("#check-route .check-rows li")).toHaveCount(2);
  await expect(page.locator("#check-route .check-rows")).toContainText("claude.ai: 91.64.1.18, Германия, через прокси");
});

test("checks: 'Проверить сейчас' asks the daemon once", async ({ page }) => {
  await panel(page, "health", "checks");
  await page.locator("#check-now").click();
  await expect.poll(async () => (await calls(page)).filter((c) => c.method === "POST" && c.path === "check").length).toBe(1);
});

test("history-empty: the empty state says what will appear", async ({ page }) => {
  await panel(page, "health-empty", "stats");
  await expect(page.locator("#history-empty")).toHaveText(ru["hist.empty"]);
  await expect(page.locator("#history-list")).toHaveCount(0);
  await expect(page.locator("#health-drops")).toHaveText("0");
  await expect(page.locator("#health")).toContainText(ru["ov.health.none"]);
});

test("history: newest first with time and duration; a filter shows one kind", async ({ page }) => {
  await panel(page, "health", "stats");
  const items = page.locator("#history-list .event");
  await expect(items).toHaveCount(9);
  const kinds = await items.evaluateAll((l) => l.map((e) => e.getAttribute("data-kind")));
  expect(kinds[0]).toBe("failover");
  expect(kinds.at(-1)).toBe("tunnel_down");
  const times = await items.locator("time").evaluateAll((l) => l.map((e) => Date.parse(e.getAttribute("datetime")!)));
  expect(times).toEqual([...times].sort((a, b) => b - a));
  await expect(page.locator(".event[data-kind=tunnel_up]")).toContainText("Туннель вернулся");
  await expect(page.locator(".event[data-kind=tunnel_up]")).toContainText("длилось 6 с");
  await expect(page.locator(".event[data-kind=closed]")).toContainText("Claude");
  await expect(page.locator(".event[data-kind=leak]")).toContainText("Программа идёт мимо прокси");
  // The newest event is two hours old: "today" only when that is still today on the page's clock.
  const today = await page.evaluate(() => new Date(Date.now() - 2 * 3600_000).toDateString() === new Date().toDateString());
  if (today) await expect(page.locator(".event time").first()).toContainText("сегодня в");
  else await expect(page.locator(".event time").first()).not.toContainText("сегодня");

  await page.locator("#filter-drops").click();
  await expect(page.locator("#filter-drops")).toHaveAttribute("aria-pressed", "true");
  expect(await page.locator("#history-list .event").evaluateAll((l) => l.map((e) => e.getAttribute("data-kind")))).toEqual(["tunnel_down", "tunnel_up", "tunnel_down"]);
  await page.locator("#filter-closed").click();
  await expect(page.locator("#history-list .event")).toHaveCount(1);
  await page.locator("#filter-all").click();
  await expect(page.locator("#history-list .event")).toHaveCount(9);
});

test("history-safe: the safe build's app actions say they were only recorded", async ({ page }) => {
  await panel(page, "health-safe", "stats");
  await expect(page.locator(".event[data-kind=closed]")).toContainText(ru["hist.safe"]);
  await expect(page.locator(".event[data-kind=frozen]").first()).toContainText(ru["hist.safe"]);
  await expect(page.locator(".event[data-kind=tunnel_up] .event-safe")).toHaveCount(0);
});

test("history: real app actions carry no safe-build note", async ({ page }) => {
  await panel(page, "health", "stats");
  await expect(page.locator("#history-list .event-safe")).toHaveCount(0);
});

test("hide-ip: no IP or MAC text anywhere in the popup and the panel when screen-share mode is on", async ({ page }) => {
  const ip4 = /\b\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}\b/;
  const mac = /\b[0-9a-f]{2}(:[0-9a-f]{2}){5}\b/i;
  const ip6 = /\b[0-9a-f]{1,4}(:[0-9a-f]{0,4}){3,}\b/i;
  const scan = async (label: string) => {
    // Texts and attributes (aria-labels, titles) of the whole body, not only what is visible.
    // The documentation examples in the input hints (203.0.113.x, 2001:db8) are not anyone's address.
    const doc = /203\.0\.113\.\d+|2001:db8[0-9a-f:]*/gi;
    const html = (await page.locator("body").evaluate((b) => b.outerHTML)).replace(doc, "");
    const text = (await page.locator("body").innerText()).replace(doc, "");
    for (const [what, re] of [["IPv4", ip4], ["MAC", mac], ["IPv6", ip6]] as const) {
      expect(html, `${label}: ${what} in the markup`).not.toMatch(re);
      expect(text, `${label}: ${what} in the text`).not.toMatch(re);
    }
  };
  for (const scenario of ["health-hide", "guarded-hide"]) {
    await page.goto(`/popup.html?fake=${scenario}`);
    await page.locator("#state-line").waitFor();
    await expect(page.locator("#exit-ip")).toHaveText("•••");
    await scan(`popup ${scenario}`);
  }
  // The protection-only popup, with the mode's own address line.
  await page.goto("/popup.html?fake=protection-only");
  await page.locator("#exit-ip").waitFor();
  await expect(page.locator("#exit-ip")).toHaveText("91.64.1.18");
  await page.goto("/panel.html?fake=protection-only#settings");
  await page.locator("#hide-ip").click();
  await expect(page.locator("#hide-ip")).toHaveAttribute("aria-checked", "true");
  await page.goto("/popup.html?fake=protection-only");
  await page.locator("#exit-ip").waitFor();
  await expect(page.locator("#exit-ip")).toHaveText("•••");
  await scan("popup protection-only");
  for (const section of ["overview", "profiles", "routing", "apps", "allowed", "networks", "checks", "stats", "settings"]) {
    await panel(page, "health-hide", section);
    await page.waitForTimeout(100);
    await scan(`panel ${section}`);
  }
  await panel(page, "health-hide", "overview");
  await expect(page.locator("#exit-ip")).toHaveText("•••");
  await expect(page.locator("#check-route")).toContainText("Сервисы видят •••, Нидерланды");
  await page.locator("#check-now, .panel-hero-actions button").first().click();
  await expect(page.locator(".toast")).toBeVisible();
  await scan("panel overview after a check");
});

test("hide-ip: the switch saves ui.hideIP and the addresses are masked at once; off shows them again", async ({ page }) => {
  await panel(page, "health", "overview");
  await expect(page.locator("#exit-ip")).toHaveText("185.12.40.17");
  await page.goto("/panel.html?fake=health#settings");
  await page.locator("#hide-ip").click();
  await expect(page.locator("#hide-ip")).toHaveAttribute("aria-checked", "true");
  const put = (await calls(page)).filter((c) => c.method === "PUT" && c.path === "settings").at(-1)!;
  expect((put.body as { ui: { hideIP: boolean } }).ui.hideIP).toBe(true);
  await page.locator('a[href="#overview"]').click();
  await expect(page.locator("#exit-ip")).toHaveText("•••");
  await expect(page.locator("#check-ipv4")).not.toContainText("185.12.40.17");
  await page.goto("/panel.html?fake=health#settings");
  await page.locator("#hide-ip").click();
  await page.locator('a[href="#overview"]').click();
  await expect(page.locator("#exit-ip")).toHaveText("185.12.40.17");
});

test("settings-keepfrozen: 'Не закрывать программы' is saved, the timer option reads the seconds", async ({ page }) => {
  await panel(page, "guarded", "settings");
  const close = page.getByRole("radiogroup", { name: ru["set.close"] });
  await expect(close.getByRole("radio", { name: "Закрывать программы через 60 с", exact: true })).toBeChecked();
  await close.getByRole("radio", { name: "Не закрывать программы", exact: true }).check();
  await expect.poll(async () => (await puts(page)).length).toBe(1);
  const body = (await puts(page))[0].body as { keepFrozen: boolean; closeAfterSec: number; groups: unknown[] };
  expect(body.keepFrozen).toBe(true);
  expect(body.closeAfterSec).toBe(60);
  expect(body.groups).toHaveLength(2);
  await page.reload();
  await page.locator(".shell main h1").waitFor();
  await expect(page.getByRole("radiogroup", { name: ru["set.close"] }).getByRole("radio", { name: "Не закрывать программы", exact: true })).toBeChecked();
  // The quit option follows the setting it is "by".
  await expect(page.locator("#onquit")).toContainText("по настройке «Не закрывать программы»");
  await page.getByRole("radiogroup", { name: ru["set.close"] }).getByRole("radio", { name: "Закрывать программы через 60 с", exact: true }).check();
  // The reload started a new page, so its record of requests starts again.
  await expect.poll(async () => (await puts(page)).length).toBe(1);
  expect(((await puts(page))[0].body as { keepFrozen: boolean }).keepFrozen).toBe(false);
});

test("settings-protection: mode and failover are saved; failover is off by default", async ({ page }) => {
  await panel(page, "guarded", "settings");
  const mode = page.getByRole("radiogroup", { name: ru["set.mode"] });
  await expect(mode.getByRole("radio", { name: "Туннель Zatvor" })).toBeChecked();
  await mode.getByRole("radio", { name: "Только защита" }).click();
  // Both groups allow only the Zatvor tunnel: the switch asks first (final review I7).
  await page.locator("#mode-confirm").click();
  await expect.poll(async () => (await puts(page)).length).toBe(1);
  expect(((await puts(page))[0].body as { mode: string }).mode).toBe("protection-only");

  await expect(page.locator("#failover-on")).toHaveAttribute("aria-checked", "false");
  await expect(page.locator("#failover-list")).toHaveCount(0);
  await page.locator("#failover-on").click();
  await expect(page.locator("#failover-list")).toBeVisible();
  await page.locator("#failover-list").getByLabel("VLESS Reality, Франкфурт").check();
  await expect.poll(async () => (await puts(page)).length).toBe(3);
  const last = (await puts(page)).at(-1)!.body as { failover: { enabled: boolean; profiles: string[] } };
  expect(last.failover).toEqual({ enabled: true, profiles: ["p2"] });
});

test("settings-mode: switching to protection-only names the tunnel-only groups and saves only on confirm", async ({ page }) => {
  await panel(page, "guarded", "settings");
  const mode = page.getByRole("radiogroup", { name: ru["set.mode"] });
  await mode.getByRole("radio", { name: "Только защита" }).click();
  const dialog = page.locator("#mode-dialog");
  await expect(dialog.locator("h2")).toHaveText("Переключить на «Только защита»?");
  await expect(page.locator("#mode-warning")).toHaveText(
    "В этом режиме туннеля Zatvor нет. Программы групп с правилом «только через туннель Zatvor» встанут на паузу и через 60 с закроются: Claude, Браузер для работы.",
  );
  await expect(page.locator("#mode-hint")).toHaveText(ru["set.mode.only.hint"]);
  expect(await puts(page)).toHaveLength(0);
  await page.locator("#mode-cancel").click();
  await expect(dialog).toBeHidden();
  await expect(mode.getByRole("radio", { name: "Туннель Zatvor" })).toBeChecked();
  expect(await puts(page)).toHaveLength(0);
  // "Указать страну" goes to the allowed addresses and saves nothing.
  await mode.getByRole("radio", { name: "Только защита" }).click();
  await page.locator("#mode-allowed").click();
  await expect(page.locator(".shell main h1")).toHaveText(ru["nav.allowed"]);
  expect(await puts(page)).toHaveLength(0);
});

test("settings-mode: without tunnel-only groups the switch saves at once", async ({ page }) => {
  await page.goto("/panel.html?fake=guarded#settings");
  const protection = {
    enabled: true, mode: "tunnel", keepFrozen: false, closeAfterSec: 60, trusted: [], failover: { enabled: false, profiles: [] },
    groups: [{ id: "g1", name: "Claude", apps: [{ catalog: "claude" }], rule: { tunnelOnly: false, countries: ["NL"], cidrs: [] } }],
  };
  await page.evaluate((p) => sessionStorage.setItem("zatvor.fake.settings", JSON.stringify({ protection: p })), protection);
  await page.reload();
  await page.locator(".shell main h1").waitFor();
  await page.getByRole("radiogroup", { name: ru["set.mode"] }).getByRole("radio", { name: "Только защита" }).click();
  await expect.poll(async () => (await puts(page)).length).toBe(1);
  await expect(page.locator("#mode-dialog")).toBeHidden();
  expect(((await puts(page))[0].body as { mode: string }).mode).toBe("protection-only");
});

test("settings-onquit: the default keeps the failure policy; 'resume' asks first and saves only on confirm", async ({ page }) => {
  await panel(page, "guarded", "settings");
  const group = page.getByRole("radiogroup", { name: ru["set.onquit"] });
  await expect(page.locator("#onquit-title")).toHaveText("Если выйти из Zatvor, пока программы на паузе:");
  await expect(group.getByRole("radio")).toHaveCount(3);
  await expect(group.getByRole("radio").nth(0)).toBeChecked();
  await expect(group.locator("label").nth(0)).toHaveText("Закрыть их, как при сбое (по настройке «Закрывать программы через 60 с»)");
  await expect(group.locator("label").nth(1)).toHaveText("Оставить на паузе до следующего запуска");
  await expect(group.locator("label").nth(2)).toHaveText("Снять с паузы — программы пойдут в сеть без проверки адреса");

  await group.getByRole("radio").nth(2).click();
  await expect(page.locator("#onquit-dialog")).toBeVisible();
  await expect(page.locator("#onquit-warning")).toHaveText("Программы будут выходить в сеть без проверки адреса");
  expect(await puts(page)).toHaveLength(0);
  await page.locator("#onquit-cancel").click();
  await expect(page.locator("#onquit-dialog")).not.toBeVisible();
  expect(await puts(page)).toHaveLength(0);
  await expect(group.getByRole("radio").nth(0)).toBeChecked();

  await group.getByRole("radio").nth(2).click();
  await page.locator("#onquit-confirm").click();
  await expect(page.locator("#onquit-dialog")).not.toBeVisible();
  await expect(group.getByRole("radio").nth(2)).toBeChecked();
  const sent = await puts(page);
  expect(sent).toHaveLength(1);
  expect((sent[0].body as { onQuit: string; groups: unknown[] }).onQuit).toBe("resume");
  expect((sent[0].body as { groups: unknown[] }).groups).toHaveLength(2);

  // Leaving it on keep needs no confirm; the saved value survives a reload.
  await group.getByRole("radio").nth(1).click();
  await expect.poll(async () => (await puts(page)).length).toBe(2);
  expect(((await puts(page))[1].body as { onQuit: string }).onQuit).toBe("keep");
  await expect(page.locator("#onquit-dialog")).not.toBeVisible();
  await page.reload();
  await page.locator(".shell main h1").waitFor();
  await expect(page.getByRole("radiogroup", { name: ru["set.onquit"] }).getByRole("radio").nth(1)).toBeChecked();
});

test("nav: Проверка and Статистика и история are in the section list", async ({ page }) => {
  await panel(page, "health", "overview");
  const links = await page.locator(".shell nav a").allInnerTexts();
  expect(links).toEqual(["Обзор", "Профили и подписки", "Маршрутизация", "Программы", "Разрешённые адреса", "Сети", "Проверка", "Статистика и история", "Настройки", "О программе"]);
});

for (const section of ["overview", "checks", "stats", "settings"]) {
  test(`no-inline-style: ${section}`, async ({ page }) => {
    await panel(page, "health", section);
    await page.waitForTimeout(100);
    await expect(page.locator("[style]")).toHaveCount(0);
  });
}

test.describe("screenshots", () => {
  for (const scheme of ["dark", "light"] as const) {
    for (const [name, scenario, section, ready] of [
      ["overview-health", "health", "overview", "#health"],
      ["checks", "checks-mixed", "checks", "#check-dns"],
      ["stats", "health", "stats", "#history-list"],
      ["settings-protection", "guarded", "settings", "#onquit"],
    ] as const) {
      test(`screenshot ${name} ${scheme}`, async ({ page }) => {
        await page.clock.setFixedTime(new Date("2026-12-03T13:00:00Z"));
        await page.setViewportSize({ width: 1040, height: 1100 });
        await page.emulateMedia({ colorScheme: scheme, reducedMotion: "reduce" });
        await panel(page, scenario, section);
        await page.locator(ready).waitFor();
        await page.evaluate(() => document.fonts.ready);
        await page.waitForTimeout(150);
        await expect(page).toHaveScreenshot(`${name}-${scheme}.png`);
      });
    }
  }
});

test("Проверка: the service row follows the helper status", async ({ page }) => {
  await panel(page, "checks-mixed", "checks");
  const row = page.locator("#check-helper");
  await expect(row.locator(".check-title")).toHaveText("Служба Затвора");
  await expect(row).toContainText("Работает, версия 0.1.0");
  const cases: [string, string, string, string?][] = [
    ["absent", "Не установлена (портативная версия)", "info", "safe_mode"],
    ["absent", "Не установлена", "info"],
    ["stopped", "Остановлена", "warn"],
    ["version", "Другой версии — переустановите Затвор", "warn"],
    ["error", "Не отвечает", "warn"],
  ];
  for (const [state, text, tone, reason] of cases) {
    await page.evaluate(([s, r]) => window.__fakeEmit?.("daemon:helper", { state: s, reason: r }), [state, reason] as const);
    await expect(row).toContainText(text);
    if (!reason) await expect(row).not.toContainText("портативная");
    await expect(row).toHaveAttribute("data-tone", tone);
  }
});

test("protection-only, nothing running: no endless connecting, and Проверить fills the address", async ({ page }) => {
  await page.goto("/popup.html?fake=protection-only-idle");
  await page.locator("#state-line").waitFor();
  await expect(page.locator("#state-line")).toHaveText("Защита включена");
  await expect(page.locator("#only-note")).toContainText("пока работает защищаемая программа");
  const check = page.locator("#check");
  await expect(check).toBeEnabled();
  await check.click();
  await expect(page.locator("#exit-ip")).toHaveText("185.12.40.17");
  await expect(page.locator("#only-note")).toHaveCount(0);
  // Not "Туннель работает": the tunnel here is another client's.
  await expect(page.getByText("Адрес выхода: 185.12.40.17")).toBeVisible();
  await expect(page.getByText(/Туннель работает/)).toHaveCount(0);
  // The panel's Проверка screen checks too, with our tunnel off.
  await page.goto("/panel.html?fake=protection-only-idle#checks");
  await expect(page.locator("#check-now")).toBeEnabled();
});
