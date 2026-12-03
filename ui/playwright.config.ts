import { defineConfig } from "@playwright/test";

// CI installs chromium with `npx playwright install --with-deps chromium`;
// a container with a preinstalled browser sets PW_CHROMIUM to its executable.
const executablePath = process.env.PW_CHROMIUM || undefined;

export default defineConfig({
  testDir: "tests",
  // Screenshot baselines are kept per platform; only the ubuntu CI runner's
  // (linux) are committed.
  snapshotPathTemplate: "{testDir}/__screenshots__/{platform}/{testFilePath}/{arg}{ext}",
  fullyParallel: true,
  reporter: [["list"]],
  use: {
    baseURL: "http://localhost:5173",
    viewport: { width: 360, height: 560 },
    locale: "ru-RU",
    colorScheme: "dark",
    launchOptions: { executablePath },
  },
  expect: { toHaveScreenshot: { maxDiffPixelRatio: 0.01 } },
  webServer: {
    command: "npm run dev",
    url: "http://localhost:5173/popup.html",
    reuseExistingServer: !process.env.CI,
  },
});
