import { createContext, useCallback, useContext, useEffect, useMemo, useState, type ReactNode } from "react";
import { DEFAULT_LOCALE, detectLocale, writeStoredLocale, type Locale } from "./locales";
import { createFormatters, createTranslator, type Formatters } from "./translate";
import type { Message, MessageKey } from "./types";

export interface I18n {
  readonly locale: Locale;
  setLocale(locale: Locale): void;
  readonly t: ReturnType<typeof createTranslator>;
  readonly format: Formatters;
}

function buildI18n(locale: Locale, setLocale: (locale: Locale) => void): I18n {
  return { locale, setLocale, t: createTranslator(locale), format: createFormatters(locale) };
}

// Components rendered without a provider (isolated component tests) get
// English and a language switch that does nothing.
const I18nContext = createContext<I18n>(buildI18n(DEFAULT_LOCALE, () => undefined));

export function useI18n(): I18n {
  return useContext(I18nContext);
}

const PageTitleContext = createContext<(message: Message | undefined) => void>(() => undefined);

// Overrides the document title of the page while the calling component is
// mounted; undefined restores the provider's titleKey. The provider keeps the
// override, so it survives a language change. One caller per page. Without a
// provider it does nothing.
export function usePageTitle(message: Message | undefined): void {
  const setTitle = useContext(PageTitleContext);
  // Callers build the message on every render: compare it by content.
  const content = message && JSON.stringify(message);
  useEffect(() => {
    setTitle(content === undefined ? undefined : JSON.parse(content) as Message);
    return () => setTitle(undefined);
  }, [content, setTitle]);
}

interface I18nProviderProps {
  // The key of the localised document title of this page.
  readonly titleKey: MessageKey;
  readonly initialLocale?: Locale;
  readonly children: ReactNode;
}

export function I18nProvider({ titleKey, initialLocale, children }: I18nProviderProps) {
  const [locale, setLocaleState] = useState<Locale>(() => initialLocale ?? detectLocale());
  const [titleOverride, setTitleOverride] = useState<Message>();
  const setLocale = useCallback((next: Locale) => {
    // The choice still applies to this page when it cannot be persisted.
    writeStoredLocale(next);
    setLocaleState(next);
  }, []);
  const value = useMemo(() => buildI18n(locale, setLocale), [locale, setLocale]);
  useEffect(() => {
    if (typeof document === "undefined") return;
    document.documentElement.lang = locale;
    document.title = value.t.message(titleOverride ?? { key: titleKey });
  }, [locale, titleKey, titleOverride, value]);
  return (
    <I18nContext.Provider value={value}>
      <PageTitleContext.Provider value={setTitleOverride}>{children}</PageTitleContext.Provider>
    </I18nContext.Provider>
  );
}
