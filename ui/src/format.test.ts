import { describe, expect, it } from "vitest";
import { formatDuration, formatSpeed, countryName } from "./format";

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
