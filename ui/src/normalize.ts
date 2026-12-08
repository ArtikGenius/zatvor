import type {
  GroupConfig,
  GroupView,
  ProtectionConfig,
  ProtectionRule,
  ProtectionView,
  Settings,
} from "./types";

// A daemon built before the fix (or any Go nil slice) sends an empty list as
// null. Every screen reads these lists as arrays, so they are made arrays
// once, where the data arrives (stage 2 acceptance: Программы, Разрешённые
// адреса and Сети rendered nothing on a fresh install).

const arr = <T>(v: T[] | null | undefined): T[] => (Array.isArray(v) ? v : []);

const rule = (
  r: Partial<ProtectionRule> | null | undefined,
): ProtectionRule => ({
  tunnelOnly: !!r?.tunnelOnly,
  countries: arr(r?.countries),
  cidrs: arr(r?.cidrs),
});

const groupConfig = (g: GroupConfig): GroupConfig => ({
  ...g,
  apps: arr(g.apps),
  rule: rule(g.rule),
});

export function protectionConfig(p: ProtectionConfig): ProtectionConfig {
  return {
    ...p,
    groups: arr(p.groups).map(groupConfig),
    trusted: arr(p.trusted),
    failover: {
      enabled: !!p.failover?.enabled,
      profiles: arr(p.failover?.profiles),
    },
  };
}

export function settings(s: Settings): Settings {
  return s.protection
    ? { ...s, protection: protectionConfig(s.protection) }
    : s;
}

const groupView = (g: GroupView): GroupView => ({ ...g, apps: arr(g.apps) });

export function protectionView(v: ProtectionView): ProtectionView {
  return {
    ...v,
    groups: arr(v.groups).map(groupView),
    suggestions: arr(v.suggestions),
    warnings: arr(v.warnings),
    checks: { ...v.checks, route: arr(v.checks?.route) },
  };
}
