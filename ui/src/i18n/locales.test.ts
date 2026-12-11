import { describe, expect, it } from "vitest";
import { detectLocale, LOCALE_STORAGE_KEY, matchLocale, negotiateLocale, readStoredLocale, writeStoredLocale, type Locale } from "./locales";

describe("locale matcher", () => {
  const table: [string, Locale | undefined][] = [
    ["en", "en"],
    ["en-US", "en"],
    ["en-GB", "en"],
    ["zh", "zh-CN"],
    ["zh-CN", "zh-CN"],
    ["zh-cn", "zh-CN"],
    ["zh_CN", "zh-CN"],
    ["zh-SG", "zh-CN"],
    ["zh-Hans", "zh-CN"],
    ["zh-Hans-CN", "zh-CN"],
    ["zh-Hans-HK", "zh-CN"],
    ["zh-TW", "zh-TW"],
    ["zh-HK", "zh-TW"],
    ["zh-MO", "zh-TW"],
    ["zh-Hant", "zh-TW"],
    ["zh-Hant-TW", "zh-TW"],
    ["zh-Hant-HK", "zh-TW"],
    ["zh-Hant-CN", "zh-TW"],
    ["ja", "ja"],
    ["ja-JP", "ja"],
    ["ko", "ko"],
    ["ko-KR", "ko"],
    ["fr-FR", undefined],
    ["de", undefined],
    ["", undefined],
    ["jav", undefined],
  ];
  it.each(table)("maps %j to %j", (tag, expected) => {
    expect(matchLocale(tag)).toBe(expected);
  });

  it("takes the first supported preference and falls back to English", () => {
    expect(negotiateLocale(["fr-FR", "zh-HK", "ja"])).toBe("zh-TW");
    expect(negotiateLocale(["de-DE", "fr"])).toBe("en");
    expect(negotiateLocale([])).toBe("en");
  });
});

describe("locale persistence", () => {
  function memoryStorage(initial?: string) {
    const values = new Map<string, string>(initial ? [[LOCALE_STORAGE_KEY, initial]] : []);
    return { getItem: (key: string) => values.get(key) ?? null, setItem: (key: string, value: string) => { values.set(key, value); }, values };
  }
  const throwing = { getItem: () => { throw new DOMException("denied", "SecurityError"); }, setItem: () => { throw new DOMException("denied", "SecurityError"); } };

  it("prefers an explicit stored choice over the browser languages", () => {
    expect(detectLocale(memoryStorage("ko"), ["ja-JP"])).toBe("ko");
    expect(detectLocale(memoryStorage(), ["ja-JP"])).toBe("ja");
    expect(detectLocale(memoryStorage("xx"), ["zh-Hant"])).toBe("zh-TW");
  });

  it("works when storage throws on every access", () => {
    expect(readStoredLocale(throwing)).toBeUndefined();
    expect(writeStoredLocale("ja", throwing)).toBe(false);
    expect(detectLocale(throwing, ["zh-SG"])).toBe("zh-CN");
  });

  it("persists a choice", () => {
    const storage = memoryStorage();
    expect(writeStoredLocale("zh-TW", storage)).toBe(true);
    expect(storage.values.get(LOCALE_STORAGE_KEY)).toBe("zh-TW");
    expect(readStoredLocale(storage)).toBe("zh-TW");
  });
});
