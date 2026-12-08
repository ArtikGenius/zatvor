import { beforeEach, describe, expect, it } from "vitest";
import { setLang } from "./i18n";
import { busiestSentence, busiestWindow, dropsCluster, dropsLabel, pauseText } from "./stats";
import type { Stats } from "./types";

const hours = (at: Record<number, number>): number[] => Array.from({ length: 24 }, (_, h) => at[h] ?? 0);
const week = (over: Partial<Stats> = {}): Stats => ({ drops: 6, dropsPrevWeek: 9, avgPauseMs: 6000, closed: 0, byHour: hours({ 7: 1, 8: 3, 9: 2 }), ...over });

describe("busiest hours", () => {
  beforeEach(() => setLang("ru"));

  it("the mockup week reads 'с 8 до 10 утра'", () => {
    expect(busiestWindow(week().byHour)).toMatchObject({ from: 8, to: 10 });
    expect(busiestSentence(week().byHour)).toBe("Чаще всего туннель падает с 8 до 10 утра.");
  });
  it("evening, day and night words follow the first hour; midnight reads 0", () => {
    expect(busiestSentence(hours({ 20: 4, 21: 3 }))).toBe("Чаще всего туннель падает с 20 до 22 вечера.");
    expect(busiestSentence(hours({ 13: 2, 14: 2 }))).toBe("Чаще всего туннель падает с 13 до 15 дня.");
    expect(busiestSentence(hours({ 2: 2, 3: 2 }))).toBe("Чаще всего туннель падает с 2 до 4 ночи.");
    expect(busiestSentence(hours({ 23: 3, 22: 2 }))).toBe("Чаще всего туннель падает с 22 до 0 вечера.");
  });
  it("English", () => {
    setLang("en");
    expect(busiestSentence(week().byHour)).toBe("The tunnel drops most often between 8:00 and 10:00 (morning).");
  });
  it("one drop or none is no pattern", () => {
    expect(busiestSentence(hours({}))).toBe("");
    expect(busiestSentence(hours({ 8: 1 }))).toBe("");
  });
  it("a neighbour under half of the peak stays out, the window is at most four hours", () => {
    expect(busiestWindow(hours({ 5: 1, 8: 4 }))).toMatchObject({ from: 8, to: 9 });
    expect(busiestWindow(hours({ 6: 4, 7: 4, 8: 4, 9: 4, 10: 4 }))).toMatchObject({ from: 6, to: 10 });
  });
});

describe("failover offer", () => {
  it("drops clustered in a few hours make the offer", () => {
    expect(dropsCluster(week())).toBe(true);
  });
  it("spread-out drops do not", () => {
    expect(dropsCluster(week({ byHour: hours({ 1: 1, 6: 1, 11: 1, 15: 1, 19: 1, 22: 1 }) }))).toBe(false);
    expect(dropsCluster(week({ byHour: hours({ 8: 1, 9: 1 }) }))).toBe(false);
  });
});

describe("labels", () => {
  beforeEach(() => setLang("ru"));

  it("drops: the Russian plural and the week before", () => {
    expect(dropsLabel(week({ drops: 4 }), "ru")).toBe("падения, неделей раньше 9");
    expect(dropsLabel(week({ drops: 1, dropsPrevWeek: 0 }), "ru")).toBe("падение, неделей раньше 0");
    expect(dropsLabel(week({ drops: 7 }), "ru")).toBe("падений, неделей раньше 9");
  });
  it("average pause", () => {
    expect(pauseText(6000, "ru")).toBe("6 с");
    expect(pauseText(0, "ru")).toBe("0 с");
    expect(pauseText(125_000, "ru")).toBe("2 мин");
  });
});
