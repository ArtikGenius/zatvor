import { describe, expect, it } from "vitest";
import { countryName, formatBytes, formatDate, formatDuration, formatSpeed, formatWhen } from "./format";

describe("formatSpeed", () => {
  it("ru and en", () => {
    expect(formatSpeed(3.2 * 1024 * 1024, "ru")).toBe("3,2 МБ/с");
    expect(formatSpeed(3.2 * 1024 * 1024, "en")).toBe("3.2 MB/s");
    expect(formatSpeed(410 * 1024, "ru")).toBe("410 КБ/с");
    expect(formatSpeed(410 * 1024, "en")).toBe("410 KB/s");
    expect(formatSpeed(0, "en")).toBe("0 B/s");
    expect(formatSpeed(999, "ru")).toBe("999 Б/с");
  });
});

describe("formatDuration", () => {
  const min = 60_000;
  it("hours and minutes", () => {
    expect(formatDuration((12 * 60 + 40) * min, "ru")).toBe("12 ч 40 мин");
    expect(formatDuration((12 * 60 + 40) * min, "en")).toBe("12 h 40 min");
  });
  it("minutes only, days, and under a minute", () => {
    expect(formatDuration(5 * min, "en")).toBe("5 min");
    expect(formatDuration(0, "ru")).toBe("0 мин");
    expect(formatDuration((26 * 60 + 5) * min, "ru")).toBe("1 д 2 ч");
    expect(formatDuration(-5, "en")).toBe("0 min");
  });
});

describe("countryName", () => {
  it("names the country in the UI language", () => {
    expect(countryName("NL", "ru")).toBe("Нидерланды");
    expect(countryName("NL", "en")).toBe("Netherlands");
  });
  it("is empty for an unknown or missing code", () => {
    expect(countryName("", "en")).toBe("");
    expect(countryName("ZZZ9", "en")).toBe("");
  });
});

describe("formatBytes", () => {
  const gib = 1024 ** 3;
  it("ru and en", () => {
    expect(formatBytes(38.4 * gib, "ru")).toBe("38,4 ГБ");
    expect(formatBytes(200 * gib, "en")).toBe("200 GB");
    expect(formatBytes(512 * 1024, "ru")).toBe("512 КБ");
    expect(formatBytes(0, "en")).toBe("0 B");
    expect(formatBytes(-1, "en")).toBe("0 B");
  });
});

describe("formatWhen and formatDate", () => {
  // 2026-12-03 13:00 UTC; the tests pin TZ through the explicit zone argument.
  const now = Date.parse("2026-12-03T13:00:00Z");
  it("today, another day, another year", () => {
    expect(formatWhen("2026-12-03T12:02:00Z", now, "ru", "UTC")).toBe("сегодня в 12:02");
    expect(formatWhen("2026-12-03T12:02:00Z", now, "en", "UTC")).toBe("today at 12:02");
    expect(formatWhen("2026-11-30T12:02:00Z", now, "ru", "UTC")).toBe("30 ноября в 12:02");
    expect(formatWhen("2025-11-30T12:02:00Z", now, "en", "UTC")).toBe("30 November 2025 at 12:02");
    expect(formatWhen("garbage", now, "en", "UTC")).toBe("");
  });
  it("a date", () => {
    expect(formatDate("2027-01-14T00:00:00Z", now, "ru", "UTC")).toBe("14 января 2027");
    expect(formatDate("2026-12-20T00:00:00Z", now, "ru", "UTC")).toBe("20 декабря");
    expect(formatDate("2026-12-20T00:00:00Z", now, "en", "UTC")).toBe("20 December");
  });
});
