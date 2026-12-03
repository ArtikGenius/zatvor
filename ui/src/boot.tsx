import { render, type ComponentChildren } from "preact";
import { type Bridge, tauriBridge } from "./bridge";
import { store } from "./store";
import "./tokens.css";
import "./theme.css";

/** ?fake=<scenario> runs the page against scripted states (tests, a plain browser). */
async function pickBridge(): Promise<Bridge> {
  const fake = new URLSearchParams(location.search).get("fake");
  if (fake !== null) {
    const { fakeBridge } = await import("./fake/fakeBridge");
    return fakeBridge(fake);
  }
  return tauriBridge;
}

/** Shows the page, then loads the daemon's state into the store. */
export async function boot(page: ComponentChildren): Promise<void> {
  const bridge = await pickBridge();
  render(page, document.getElementById("app")!);
  await store.init(bridge);
}
