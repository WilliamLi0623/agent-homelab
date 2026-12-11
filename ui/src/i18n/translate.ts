import { en } from "./en";
import { ja } from "./ja";
import { ko } from "./ko";
import type { Locale } from "./locales";
import type { Catalogue, Message, MessageKey, MessageValue, Params, TranslateArgs } from "./types";
import { zhCN } from "./zh-CN";
import { zhTW } from "./zh-TW";

export const catalogues: Readonly<Record<Locale, Catalogue>> = { en, "zh-CN": zhCN, "zh-TW": zhTW, ja, ko };

const placeholder = /\{([A-Za-z][A-Za-z0-9_]*)\}/g;

export function placeholdersOf(text: string): string[] {
  return [...text.matchAll(placeholder)].map((match) => match[1]).sort();
}

export interface Translator {
  <K extends MessageKey>(key: K, ...args: TranslateArgs<K>): string;
}

export interface Formatters {
  number(value: number): string;
  dateTime(value: string | Date, options?: Intl.DateTimeFormatOptions): string;
  relativeTime(value: string | Date, now?: number): string;
}

const defaultDateTime: Intl.DateTimeFormatOptions = { dateStyle: "medium", timeStyle: "medium" };

function toDate(value: string | Date): Date | undefined {
  const date = value instanceof Date ? value : new Date(value);
  return Number.isNaN(date.getTime()) ? undefined : date;
}

const relativeUnits: readonly [Intl.RelativeTimeFormatUnit, number][] = [
  ["year", 365 * 24 * 3600],
  ["month", 30 * 24 * 3600],
  ["week", 7 * 24 * 3600],
  ["day", 24 * 3600],
  ["hour", 3600],
  ["minute", 60],
  ["second", 1],
];

export function createFormatters(locale: Locale): Formatters {
  const numberFormat = new Intl.NumberFormat(locale);
  const relativeFormat = new Intl.RelativeTimeFormat(locale, { numeric: "auto" });
  return {
    number: (value) => numberFormat.format(value),
    // An unparsable timestamp from the server is shown as received.
    dateTime(value, options = defaultDateTime) {
      const date = toDate(value);
      return date ? new Intl.DateTimeFormat(locale, options).format(date) : String(value);
    },
    relativeTime(value, now = Date.now()) {
      const date = toDate(value);
      if (!date) return String(value);
      const seconds = Math.round((date.getTime() - now) / 1000);
      for (const [unit, size] of relativeUnits) {
        if (Math.abs(seconds) >= size || unit === "second") return relativeFormat.format(Math.round(seconds / size), unit);
      }
      return relativeFormat.format(0, "second");
    },
  };
}

function interpolate(text: string, params: Params | undefined, format: (value: number) => string): string {
  if (!params) return text;
  return text.replace(placeholder, (whole, name: string) => {
    const value = params[name];
    if (value === undefined) return whole;
    return typeof value === "number" ? format(value) : value;
  });
}

function select(value: MessageValue, params: Params | undefined, plural: Intl.PluralRules): string {
  if (typeof value === "string") return value;
  const count = typeof params?.count === "number" ? params.count : Number.NaN;
  const category = Number.isNaN(count) ? "other" : plural.select(count);
  return value[category] ?? value.other;
}

export function createTranslator(locale: Locale): Translator & { message(message: Message): string } {
  const catalogue = catalogues[locale];
  const plural = new Intl.PluralRules(locale);
  const numberFormat = new Intl.NumberFormat(locale);
  const format = (value: number) => numberFormat.format(value);
  function lookup(key: MessageKey, params: Params | undefined): string {
    // English is the fallback for a value a catalogue does not have (only
    // reachable through an unchecked key at run time).
    const value: MessageValue | undefined = catalogue[key] ?? (en as Catalogue)[key];
    if (value === undefined) return String(key);
    return interpolate(select(value, params, plural), params, format);
  }
  const t = ((key: MessageKey, params?: Params) => lookup(key, params)) as Translator & { message(message: Message): string };
  t.message = (message) => lookup(message.key, message.params);
  return t;
}
