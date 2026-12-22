import type { JSX } from "react";
import { stateKey, stateTone, type StateKind } from "../components/labels";
import { useI18n } from "../i18n/context";
import { Icon, ToneIcon } from "./Icon";

interface StateBadgeProps {
  kind: StateKind;
  code: string;
  // "full" (default): label and raw code, so the code stays searchable and
  // selectable in every language. "row": the label only, for dense lists.
  variant?: "row" | "full";
}

export function StateBadge({ kind, code, variant = "full" }: StateBadgeProps): JSX.Element {
  const { t } = useI18n();
  const key = stateKey(kind, code);
  const tone = stateTone(kind, code);
  return (
    <span className="badge" data-tone={tone}>
      {code === "CANCELLED" ? <Icon name="slash" /> : <ToneIcon tone={tone} />}
      {key && <span className="badge__label">{t.message({ key })}</span>}
      {(variant === "full" || !key) && <code className="badge__code">{code}</code>}
    </span>
  );
}
