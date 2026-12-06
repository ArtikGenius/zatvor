// The page's only door to the outside: the Tauri core's commands and events.
// tauriBridge is the real one; fakeBridge (src/fake) scripts states for tests.
import { invoke } from "@tauri-apps/api/core";
import { listen } from "@tauri-apps/api/event";
import type { ApiError, EngineState } from "./types";

export type Unlisten = () => void;

export interface Bridge {
  get<T = unknown>(path: string): Promise<T>;
  send<T = unknown>(method: "POST" | "PUT" | "PATCH" | "DELETE", path: string, body?: unknown): Promise<T>;
  /** Listens to a daemon:* event; resolves to the function that stops it. */
  on(event: string, cb: (data: unknown) => void): Promise<Unlisten>;
  startDaemon(): Promise<EngineState>;
  /** Whether this install has a Windows startup entry for the start-at-login switch to act on (the portable zip has none). */
  autostartSupported(): Promise<boolean>;
  openPanel(): Promise<void>;
  hidePopup(): Promise<void>;
  quit(): Promise<void>;
  /** The text of a file the user picked, or null when they cancelled. */
  pickFile(): Promise<string | null>;
  /** The path of a program the user picked (the file is not read), or null when they cancelled. */
  pickPath(): Promise<string | null>;
  /** Opens an https link in the system browser (the core refuses anything else). */
  openUrl(url: string): Promise<void>;
  /** The path the diagnostics zip was saved to, or null when cancelled. */
  saveDiag(): Promise<string | null>;
}

/** Whatever a command rejected with, as an {code, message} (never a raw object). */
export function toApiError(e: unknown): ApiError {
  if (e && typeof e === "object" && typeof (e as ApiError).code === "string") {
    const x = e as ApiError;
    return { code: x.code, message: typeof x.message === "string" ? x.message : "", conflict: x.conflict };
  }
  return { code: "internal", message: "unexpected failure" };
}

async function call<T>(cmd: string, args?: Record<string, unknown>): Promise<T> {
  try {
    return await invoke<T>(cmd, args);
  } catch (e) {
    throw toApiError(e);
  }
}

export const tauriBridge: Bridge = {
  get: (path) => call("api_get", { path }),
  send: (method, path, body) => call("api_send", { method, path, body: body ?? null }),
  on: (event, cb) => listen(event, (e) => cb(e.payload)),
  startDaemon: () => call("start_daemon"),
  autostartSupported: () => call("autostart_supported"),
  openPanel: () => call("open_panel"),
  hidePopup: () => call("hide_popup"),
  quit: () => call("quit"),
  pickFile: () => call("pick_file"),
  pickPath: () => call("pick_path"),
  openUrl: (url) => call("open_url", { url }),
  saveDiag: () => call("save_diag"),
};
