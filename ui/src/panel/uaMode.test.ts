import { describe, expect, it } from "vitest";
import type { SubscriptionInfo, UaPresets } from "../types";
import { uaMode } from "./SubscriptionSettings";

const presets: UaPresets = {
  zatvor: "Zatvor/0.2.0 (windows)",
  happCompatible: "Zatvor/0.2.0 (windows; happ-compatible)",
  happ: "Happ/4.7.2/Windows/zatvor",
};
const sub = (ua: string) => ({ ua }) as SubscriptionInfo;

describe("uaMode", () => {
  it("the default and the current default preset are the Zatvor one", () => {
    expect(uaMode(sub(""), presets)).toBe("zatvor");
    expect(uaMode(sub("Zatvor/0.2.0 (windows)"), presets)).toBe("zatvor");
  });
  it("a default UA stored by an older version is still the Zatvor one, not a custom one", () => {
    expect(uaMode(sub("Zatvor/0.1.0 (windows)"), presets)).toBe("zatvor");
    expect(uaMode(sub("Zatvor/0.1.0-dev.12 (windows)"), presets)).toBe("zatvor");
  });
  it("the other presets and a real custom UA", () => {
    expect(uaMode(sub(presets.happCompatible), presets)).toBe("happCompatible");
    expect(uaMode(sub("Zatvor/0.1.0 (windows; happ-compatible)"), presets)).toBe("happCompatible");
    expect(uaMode(sub(presets.happ), presets)).toBe("happ");
    expect(uaMode(sub("MyClient/1.0"), presets)).toBe("custom");
    expect(uaMode(sub("Zatvor/0.1.0 (windows) extra"), presets)).toBe("custom");
  });
});
