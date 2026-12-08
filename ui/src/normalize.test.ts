import { describe, expect, it } from "vitest";
import { protectionConfig, protectionView, settings } from "./normalize";
import type { ProtectionConfig, ProtectionView, Settings } from "./types";

// What a fresh daemon before the fix sent: Go nil slices as null.
const goProtection = {
  enabled: false,
  mode: "tunnel",
  keepFrozen: false,
  onQuit: "close",
  closeAfterSec: 60,
  groups: null,
  trusted: null,
  failover: { enabled: false, profiles: null },
} as unknown as ProtectionConfig;
const check = { status: "", at: "0001-01-01T00:00:00Z", gen: 0 };
const goView = {
  enabled: false,
  mode: "tunnel",
  groups: null,
  checks: {
    tunnel: check,
    ipv6: check,
    route: null,
    dns: check,
    dnsConfig: check,
    timeZone: check,
  },
  suggestions: null,
  trusted: false,
  canUndo: false,
  warnings: null,
} as unknown as ProtectionView;

describe("normalize", () => {
  it("turns the null lists of a fresh daemon's settings into arrays", () => {
    const s = settings({
      ui: { lang: "", theme: "system" },
      protection: goProtection,
    } as unknown as Settings);
    expect(s.protection).toMatchObject({
      groups: [],
      trusted: [],
      failover: { enabled: false, profiles: [] },
    });
  });
  it("fills a group's null apps and rule lists", () => {
    const p = protectionConfig({
      ...goProtection,
      groups: [
        {
          id: "g",
          name: "G",
          apps: null,
          rule: { tunnelOnly: true, countries: null, cidrs: null },
        },
      ],
    } as unknown as ProtectionConfig);
    expect(p.groups[0]).toEqual({
      id: "g",
      name: "G",
      apps: [],
      rule: { tunnelOnly: true, countries: [], cidrs: [] },
    });
  });
  it("turns the null lists of a fresh daemon's protection view into arrays", () => {
    const v = protectionView({
      ...goView,
      groups: [
        {
          id: "g",
          name: "G",
          state: "idle",
          since: "",
          reason: "",
          apps: null,
        },
      ],
    } as unknown as ProtectionView);
    expect(v.warnings).toEqual([]);
    expect(v.suggestions).toEqual([]);
    expect(v.checks.route).toEqual([]);
    expect(v.groups[0].apps).toEqual([]);
  });
  it("keeps values that are there", () => {
    const p = protectionConfig({
      ...goProtection,
      trusted: [{ mac: "aa", name: "home" }],
    } as unknown as ProtectionConfig);
    expect(p.trusted).toEqual([{ mac: "aa", name: "home" }]);
  });
});
