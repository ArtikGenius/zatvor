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

// A made-up address: nothing real, no token.
const LINK = "https://sub.example.test/sub/FAKE-TOKEN-0000";

async function open(page: Page, scenario = "empty") {
  await page.goto(`/panel.html?fake=${scenario}`);
  await page.locator("#first-link").waitFor();
}

const calls = (page: Page) => page.evaluate(() => window.__fakeCalls ?? []);
const sent = async (page: Page, path: string) => (await calls(page)).filter((c) => c.method !== "GET" && c.method !== "CMD" && c.path === path);

test("firstrun-happy: the warning comes before the request; one import; connect; done", async ({ page }) => {
  await open(page);
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("Вставьте ссылку от вашего VPN");
  await expect(page.locator("#first-device")).toContainText("Провайдер увидит, что подключилось новое устройство: Windows, этот компьютер.");
  await expect(page.locator("#first-device")).toContainText("Если у подписки лимит устройств, займётся одно место.");
  expect(await sent(page, "import")).toHaveLength(0);
  // Nothing the mockup leaves out is on the screen.
  await expect(page.locator(".first-rail")).toContainText("Что защищать");
  expect(await sent(page, "protection")).toHaveLength(0);
  await expect(page.locator("body")).not.toContainText("Считать QR");
  await expect(page.getByRole("button", { name: "Добавить и подключиться" })).toBeDisabled();

  await page.locator("#first-link").fill(LINK);
  await page.getByRole("button", { name: "Добавить и подключиться" }).dblclick();
  // Step 3 comes before the end: what to protect (its own spec is apps.spec.ts).
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("Какие программы не должны выходить в сеть без VPN?");
  await page.getByRole("button", { name: "Защищать 4 программы" }).click();
  await expect(page.locator("#first-ip")).toContainText("185.12.40.17");

  const imports = await sent(page, "import");
  expect(imports).toHaveLength(1);
  expect(imports[0].body).toEqual({ text: LINK });
  const connects = await sent(page, "connect");
  expect(connects).toHaveLength(1);
  expect((connects[0].body as { profile: string }).profile).toMatch(/^ns/);
  expect(await page.locator("body").innerText()).not.toContain("FAKE-TOKEN");

  await expect(page.locator("#first-tray")).toContainText("Параметры → Персонализация → Панель задач → Другие значки в трее");
  await page.locator("#first-devtools").click();
  await expect(page.locator("#first-devtools")).toHaveAttribute("aria-checked", "true");
  expect(await sent(page, "devtools")).toHaveLength(1);

  await page.getByRole("button", { name: "Готово" }).click();
  await expect(page.getByRole("navigation").getByRole("link", { name: "Обзор" })).toHaveAttribute("aria-current", "page");
  await expect(page.locator("#exit-ip")).toHaveText("185.12.40.17");
});

test("firstrun-device-limit: the provider's limit is said in words and nothing is retried", async ({ page }) => {
  await open(page);
  await page.locator("#first-link").fill(`${LINK}/devicelimit`);
  await page.getByRole("button", { name: "Добавить и подключиться" }).click();
  const box = page.locator("#first-error");
  await expect(box).toContainText(ru["error.device_limit"]);
  await expect(box).toContainText(ru["error.device_limit.hint"]);
  await page.waitForTimeout(600);
  expect(await sent(page, "import")).toHaveLength(1);
  expect(await sent(page, "connect")).toHaveLength(0);
  await expect(page.getByRole("button", { name: "Попробовать снова" })).toHaveCount(0);
  await expect(page.locator("#first-link")).toBeVisible();
});

test("firstrun-encrypted: an encrypted link is said so, with what to do", async ({ page }) => {
  await open(page);
  await page.locator("#first-link").fill("happ://crypt5/encrypted-body");
  await page.getByRole("button", { name: "Добавить и подключиться" }).click();
  const box = page.locator("#first-error");
  await expect(box).toContainText(ru["error.encrypted_not_supported"]);
  await expect(box).toContainText(ru["error.encrypted_not_supported.hint"]);
  expect(await sent(page, "import")).toHaveLength(1);
  expect(await sent(page, "connect")).toHaveLength(0);
});

test("firstrun-connect-failed: the failure is in words and Try again is one more connect", async ({ page }) => {
  await open(page);
  await page.locator("#first-link").fill(`${LINK}/connectfail`);
  await page.getByRole("button", { name: "Добавить и подключиться" }).click();
  await expect(page.locator("#first-error")).toContainText(ru["error.xray_start_failed"]);
  expect(await sent(page, "connect")).toHaveLength(1);
  await page.getByRole("button", { name: "Попробовать снова" }).click();
  await expect(page.locator("#first-error")).toContainText(ru["error.xray_start_failed"]);
  expect(await sent(page, "connect")).toHaveLength(2);
  expect(await sent(page, "import")).toHaveLength(1);
  await page.locator("#first-skip").click();
  await expect(page.getByRole("navigation").getByRole("link", { name: "Обзор" })).toHaveAttribute("aria-current", "page");
});

test("firstrun-several: with several servers the user picks one", async ({ page }) => {
  await open(page);
  await page.locator("#first-link").fill(`${LINK}/several`);
  await page.getByRole("button", { name: "Добавить и подключиться" }).click();
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("Выберите сервер");
  expect(await sent(page, "connect")).toHaveLength(0);
  await page.getByRole("button", { name: /Второй сервер/ }).click();
  await expect(page.locator("#first-apps")).toBeVisible();
  const connects = await sent(page, "connect");
  expect(connects).toHaveLength(1);
  expect((connects[0].body as { profile: string }).profile).toMatch(/-1$/);
});

test("firstrun: a file is opened into the field, an unreadable text stays on the first step", async ({ page }) => {
  await open(page);
  await page.evaluate(() => {
    window.__fakePick = "vless://id@host:443#from-file";
  });
  await page.getByRole("button", { name: "Открыть файл" }).click();
  await expect(page.locator("#first-link")).toHaveValue("vless://id@host:443#from-file");
  await page.locator("#first-link").fill("garbage");
  await page.getByRole("button", { name: "Добавить и подключиться" }).click();
  await expect(page.locator("#first-error")).toContainText(ru["error.unrecognized"]);
  await page.locator("#first-link").fill("garbage2");
  await expect(page.locator("#first-error")).toHaveCount(0);
});

test("firstrun is not shown when there are subscriptions", async ({ page }) => {
  await page.goto("/panel.html?fake=connected");
  await page.locator(".shell main h1").waitFor();
  await expect(page.locator("#first-link")).toHaveCount(0);
});

test("no-inline-style: first run", async ({ page }) => {
  await open(page);
  await expect(page.locator("[style]")).toHaveCount(0);
});

test.describe("screenshots", () => {
  for (const scheme of ["dark", "light"] as const) {
    test(`screenshot firstrun ${scheme}`, async ({ page }) => {
      await page.emulateMedia({ colorScheme: scheme, reducedMotion: "reduce" });
      await open(page);
      await page.locator("#first-link").fill("https://sub.example.net/sub/k2f9…");
      await page.evaluate(() => document.fonts.ready);
      await page.locator("#first-link").blur();
      await page.waitForTimeout(150);
      await expect(page).toHaveScreenshot(`firstrun-${scheme}.png`);
    });
  }
});
