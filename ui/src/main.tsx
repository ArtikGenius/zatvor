import { render } from "preact";
import { type Bridge, tauriBridge } from "./bridge";
import { Popup } from "./popup/Popup";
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

async function main(): Promise<void> {
  const bridge = await pickBridge();
  render(<Popup />, document.getElementById("app")!);
  await store.init(bridge);
}

void main();
