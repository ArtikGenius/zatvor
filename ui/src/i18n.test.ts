import { describe, expect, it } from "vitest";
import { errorText, pickLang, setLang, t } from "./i18n";

describe("pickLang", () => {
  it("system language: ru-RU is ru, de is en", () => {
    expect(pickLang("", ["ru-RU"])).toBe("ru");
    expect(pickLang("", ["de", "ru"])).toBe("en");
    expect(pickLang("", [])).toBe("en");
  });
  it("a saved choice wins", () => {
    expect(pickLang("en", ["ru-RU"])).toBe("en");
    expect(pickLang("ru", ["de"])).toBe("ru");
  });
  it("ignores a saved value it does not know", () => {
    expect(pickLang("fr", ["ru"])).toBe("ru");
  });
});

describe("t", () => {
  it("translates and substitutes", () => {
    setLang("ru");
    expect(t("popup.panel")).toBe("Панель");
    expect(t("exit.ipv6", { ip: "1.2.3.4" })).toContain("1.2.3.4");
    setLang("en");
    expect(t("popup.panel")).toBe("Panel");
  });
  it("never shows a raw key for a missing one", () => {
    setLang("en");
    expect(t("no.such.key")).toBe("");
  });
});

describe("errorText", () => {
  it("known code", () => {
    setLang("en");
    const e = errorText("device_limit");
    expect(e.text).toBe("The provider refused this device: the limit is reached");
    expect(e.hint).toContain("provider");
  });
  it("unknown or empty code falls back to internal, never a raw code", () => {
    setLang("en");
    for (const code of ["totally_new", "", undefined]) {
      const e = errorText(code);
      expect(e.text).toBe("Zatvor hit an internal error");
      expect(e.text).not.toContain("totally_new");
      expect(e.hint.length).toBeGreaterThan(0);
    }
  });
});
