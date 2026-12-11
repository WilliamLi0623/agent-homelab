import { useI18n } from "./context";
import { isLocale, LOCALE_NATIVE_NAMES, SUPPORTED_LOCALES } from "./locales";

// A native <select>: keyboard operable and announced with its localised
// label. Each option is written in its own language and tagged with it.
export default function LanguageSwitcher({ className }: { className?: string }) {
  const { locale, setLocale, t } = useI18n();
  return (
    <span className={className ? `language-switcher ${className}` : "language-switcher"}>
      <select value={locale} aria-label={t("common.language")} onChange={(event) => { if (isLocale(event.target.value)) setLocale(event.target.value); }}>
        {SUPPORTED_LOCALES.map((code) => <option key={code} value={code} lang={code}>{LOCALE_NATIVE_NAMES[code]}</option>)}
      </select>
    </span>
  );
}
