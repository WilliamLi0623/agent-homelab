import { Fragment, type JSX, type Ref } from "react";
import { useI18n } from "../i18n/context";

// Bidirectional controls can make a command read differently from what it
// does: ALM, LRM, RLM, the embeddings and overrides, and the isolates.
const CONTROL = /([\u061c\u200e\u200f\u202a-\u202e\u2066-\u2069])/;

function codePoint(char: string): string {
  return `U+${char.charCodeAt(0).toString(16).toUpperCase().padStart(4, "0")}`;
}

// Ids, paths and commands: left-to-right, isolated, never translated. Each
// hidden control stays in the text, so a selection and a copy give the
// original value; the stylesheet draws a marker from data-code.
export function CodeText({ value, as = "code", ref }: { value: string; as?: "code" | "pre"; ref?: Ref<HTMLElement> }): JSX.Element {
  const { t } = useI18n();
  // Splitting on a capture group puts every control at an odd index.
  const content = value.split(CONTROL).map((part, index) => {
    if (index % 2 === 0) return <Fragment key={index}>{part}</Fragment>;
    const code = codePoint(part);
    return <span key={index} className="ctrl" role="img" data-code={code} aria-label={t("common.hiddenControl", { code })}>{part}</span>;
  });
  const common = { className: as === "pre" ? "code code--block" : "code", dir: "ltr", translate: "no" } as const;
  return as === "pre" ? <pre {...common} ref={ref as Ref<HTMLPreElement>}>{content}</pre> : <code {...common} ref={ref}>{content}</code>;
}
