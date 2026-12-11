export const SUPPORTED_LOCALES = ["en", "zh-CN", "zh-TW", "ja", "ko"] as const;
export type Locale = (typeof SUPPORTED_LOCALES)[number];
export const DEFAULT_LOCALE: Locale = "en";

// Each language is shown in its own name, whatever the active locale is.
export const LOCALE_NATIVE_NAMES: Readonly<Record<Locale, string>> = {
  en: "English",
  "zh-CN": "简体中文",
  "zh-TW": "繁體中文",
  ja: "日本語",
  ko: "한국어",
};

export const LOCALE_STORAGE_KEY = "homelab.ui.locale";

export function isLocale(value: unknown): value is Locale {
  return typeof value === "string" && (SUPPORTED_LOCALES as readonly string[]).includes(value);
}

// Maps one BCP 47 tag to a supported locale, or undefined when none fits.
// Chinese is decided by script first, then by region: Hans and the Mainland
// and Singapore regions are Simplified; Hant, Taiwan, Hong Kong and Macao are
// Traditional; bare "zh" defaults to Simplified.
export function matchLocale(tag: string): Locale | undefined {
  const parts = tag.trim().replaceAll("_", "-").toLowerCase().split("-").filter(Boolean);
  const language = parts[0];
  if (!language) return undefined;
  if (language === "en") return "en";
  if (language === "ja") return "ja";
  if (language === "ko") return "ko";
  if (language !== "zh") return undefined;
  const subtags = parts.slice(1);
  if (subtags.includes("hant")) return "zh-TW";
  if (subtags.includes("hans")) return "zh-CN";
  if (subtags.some((subtag) => subtag === "tw" || subtag === "hk" || subtag === "mo")) return "zh-TW";
  return "zh-CN";
}

// The first preferred language that maps to a supported locale wins.
export function negotiateLocale(preferred: readonly string[]): Locale {
  for (const tag of preferred) {
    const match = matchLocale(tag);
    if (match) return match;
  }
  return DEFAULT_LOCALE;
}

type LocaleStorage = Pick<Storage, "getItem" | "setItem">;

// Every storage access is guarded: a private window, a disabled storage or a
// sandboxed frame throws on access, and the page must still work.
function defaultStorage(): LocaleStorage | undefined {
  try {
    return globalThis.localStorage ?? undefined;
  } catch {
    return undefined;
  }
}

export function readStoredLocale(storage: LocaleStorage | undefined = defaultStorage()): Locale | undefined {
  try {
    const value = storage?.getItem(LOCALE_STORAGE_KEY);
    return isLocale(value) ? value : undefined;
  } catch {
    return undefined;
  }
}

export function writeStoredLocale(locale: Locale, storage: LocaleStorage | undefined = defaultStorage()): boolean {
  try {
    if (!storage) return false;
    storage.setItem(LOCALE_STORAGE_KEY, locale);
    return true;
  } catch {
    return false;
  }
}

function browserLanguages(): readonly string[] {
  try {
    const nav = globalThis.navigator;
    if (!nav) return [];
    if (Array.isArray(nav.languages) && nav.languages.length) return nav.languages;
    return nav.language ? [nav.language] : [];
  } catch {
    return [];
  }
}

// Explicit stored choice, then the browser's preferences, then English.
export function detectLocale(storage?: LocaleStorage, languages: readonly string[] = browserLanguages()): Locale {
  return readStoredLocale(storage === undefined ? defaultStorage() : storage) ?? negotiateLocale(languages);
}
