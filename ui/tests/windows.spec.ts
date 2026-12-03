import { expect, test as base, type Page } from "@playwright/test";

// The popup and the panel are two windows with a store each. The fake core
// shares the settings between pages of one browser context, like the real one.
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

async function windows(page: Page, scenario: string, section = "settings") {
  const popup = page;
  await popup.goto(`/popup.html?fake=${scenario}`);
  await popup.locator("#app .popup").waitFor();
  const panel = await page.context().newPage();
  await panel.setViewportSize({ width: 1040, height: 720 });
  await panel.goto(`/panel.html?fake=${scenario}#${section}`);
  await panel.locator(".shell main h1").waitFor();
  return { popup, panel };
}

const puts = async (page: Page) =>
  (await page.evaluate(() => window.__fakeCalls ?? [])).filter((c) => c.method === "PUT" && c.path === "settings").map((c) => c.body as { activeProfile: string; ui: { lang: string; theme: string } });

test("a theme chosen in the panel reaches the popup, and a server pick in the popup does not revert it", async ({ page }) => {
  const { popup, panel } = await windows(page, "disconnected");

  await panel.getByRole("radio", { name: "Светлая" }).check();
  await expect(panel.locator("html")).toHaveAttribute("data-theme", "light");
  await expect(popup.locator("html")).toHaveAttribute("data-theme", "light");

  await popup.locator("#profile-pick").click();
  await popup.getByRole("option", { name: "VLESS Reality, Франкфурт" }).click();
  await expect(popup.locator(".profile-name")).toHaveText("VLESS Reality, Франкфурт");

  const written = await puts(popup);
  expect(written).toHaveLength(1);
  expect(written[0].activeProfile).toBe("p2");
  expect(written[0].ui.theme, "the popup wrote back the panel's theme").toBe("light");
  await expect(panel.locator("html")).toHaveAttribute("data-theme", "light");
  await expect(panel.getByRole("radio", { name: "Светлая" })).toBeChecked();
  await expect(popup.locator("html")).toHaveAttribute("data-theme", "light");
});

test("a language chosen in the popup's menu reaches the panel", async ({ page }) => {
  const { popup, panel } = await windows(page, "disconnected");
  await expect(panel.getByRole("heading", { level: 1 })).toHaveText("Настройки");
  await popup.locator("#open-menu").click();
  await popup.getByRole("menuitemradio", { name: "English" }).click();
  await expect(panel.getByRole("heading", { level: 1 })).toHaveText("Settings");
  await expect(panel.locator("html")).toHaveAttribute("lang", "en");
});

test("dev tools switched in the popup show in the panel, which then sends the opposite request", async ({ page }) => {
  const { popup, panel } = await windows(page, "disconnected", "routing");
  await expect(popup.locator("#devtools-toggle")).toHaveAttribute("aria-checked", "false");
  await expect(panel.locator("#devtools-toggle")).toHaveAttribute("aria-checked", "false");
  await popup.locator("#devtools-toggle").click();
  await expect(popup.locator("#devtools-toggle")).toHaveAttribute("aria-checked", "true");
  await expect(panel.locator("#devtools-toggle")).toHaveAttribute("aria-checked", "true");
  await panel.locator("#devtools-toggle").click();
  await expect(panel.locator("#devtools-toggle")).toHaveAttribute("aria-checked", "false");
  const sent = (await panel.evaluate(() => window.__fakeCalls ?? [])).filter((c) => c.path === "devtools" && c.method === "POST");
  expect(sent.map((c) => c.body)).toEqual([{ on: false }]);
  await expect(popup.locator("#devtools-toggle")).toHaveAttribute("aria-checked", "false");
});
