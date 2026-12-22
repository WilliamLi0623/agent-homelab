# UI localisation

The task console and the Codex sessions page are available in English (`en`,
source and fallback), Simplified Chinese (`zh-CN`), Traditional Chinese
(`zh-TW`), Japanese (`ja`) and Korean (`ko`). There is no i18n library: this
directory holds a small typed layer.

| File | Purpose |
| --- | --- |
| `en.ts` | Source catalogue; its keys define the `MessageKey` type. |
| `zh-CN.ts`, `zh-TW.ts`, `ja.ts`, `ko.ts` | Translations, each `satisfies Catalogue`. |
| `types.ts` | Catalogue, placeholder and `Message` types. |
| `translate.ts` | `createTranslator` (placeholders, `Intl.PluralRules`) and `createFormatters` (`Intl` dates, numbers, relative times). |
| `locales.ts` | Supported locales, native names, browser-language matching, guarded `localStorage`. |
| `context.tsx` | `I18nProvider` and `useI18n()`; sets `<html lang>` and the localised `document.title`. `usePageTitle(message)` overrides the provider's `titleKey` while the calling component is mounted. |
| `LanguageSwitcher.tsx` | The header `<select>`. |
| `GLOSSARY.md` | One term per concept and locale, plus style rules. |

Locale choice: a stored explicit choice (`homelab.ui.locale`), else the first
match in `navigator.languages`, else English. `zh-Hans*`, `zh-CN`, `zh-SG` and
bare `zh` select `zh-CN`; `zh-Hant*`, `zh-TW`, `zh-HK` and `zh-MO` select
`zh-TW`.

## Add a string

1. Add the key and English text to `en.ts`. Use `{name}` placeholders; for a
   count, use a plural object (`{ one: "{count} message", other: "{count}
   messages" }`) and pass `count` as a number.
2. Add the same key to the four other catalogues. The build fails until every
   catalogue has exactly the source keys with the same shape. Chinese,
   Japanese and Korean plural objects have `other` only.
3. Use it: `const { t, format } = useI18n(); t("detail.attemptNumber", {
   number })`. Keep messages in state as `{ key, params }` (`Message`) and
   render them with `t.message(...)`, so a language change re-renders them.
   API modules return keys, never sentences.
4. Format dates, numbers and relative times with `format.dateTime`,
   `format.number` and `format.relativeTime`, never `toLocaleString()`.
5. `npm test` checks that every catalogue keeps the source placeholders, CJK
   punctuation and spacing rules, and that no `.ts`/`.tsx` file under `src`
   has hard-coded user-visible English (`hardcoded-strings.test.ts`; a
   deliberate exception goes in its `ALLOWED` list with a reason).

Do not translate identifiers, codes, refs, SHAs or text that comes from the
Controller. Show a translated label next to the raw code (see `StateBadge`).
The one exception is a list row: `StateBadge variant="row"` shows the label
without the code, and the task view that the row opens shows both.

## Add a locale

1. Add the tag to `SUPPORTED_LOCALES` and its own-language name to
   `LOCALE_NATIVE_NAMES` in `locales.ts`; extend `matchLocale` and its test
   table.
2. Create `<tag>.ts` that `satisfies Catalogue` and register it in
   `catalogues` in `translate.ts`.
3. Add a column to `GLOSSARY.md`, a `:lang(<tag>)` font stack in
   `src/styles.css` (the region's own families first, `system-ui` and
   `sans-serif` last; local fonts only, because the Content-Security-Policy
   forbids web-font downloads), and the tag to the tracking reset there.
   `css-cascade.test.ts` checks the stack order and that the reset outranks
   the sessions stylesheet, which loads later.
4. Exclude the new catalogue in `hardcoded-strings.test.ts`.

## Glossary rule

Use the terms in `GLOSSARY.md`, one term per concept per locale. Change a term
there first, then in every catalogue (and the translated READMEs) together.
