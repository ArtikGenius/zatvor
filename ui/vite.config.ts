import { resolve } from "node:path";
import { defineConfig } from "vitest/config";

// Three pages: index (a fallback that only names the app), the tray popup and
// the panel. Tauri loads popup.html and panel.html into their own windows.
export default defineConfig({
  clearScreen: false,
  oxc: { jsx: { runtime: "automatic", importSource: "preact" } },
  test: { include: ["src/**/*.test.ts"] },
  // ../NOTICE is shown on the About screen, so the dev server may read one level up.
  server: { port: 5173, strictPort: true, host: "localhost", fs: { allow: [".."] } },
  build: {
    outDir: "dist",
    emptyOutDir: true,
    target: "es2022",
    rollupOptions: {
      input: {
        index: resolve(import.meta.dirname, "index.html"),
        popup: resolve(import.meta.dirname, "popup.html"),
        panel: resolve(import.meta.dirname, "panel.html"),
      },
    },
  },
});
