import { useI18n } from "../i18n/context";
import { stateKey, type StateKind } from "./labels";

// A translated state label with its raw code beside it, so the code stays
// visible and selectable in every language.
export default function StateBadge({ kind, code }: { kind: StateKind; code: string }) {
  const { t } = useI18n();
  const key = stateKey(kind, code);
  return (
    <span className={`state state-${code.toLowerCase()}`}>
      {key && <span className="state-label">{t.message({ key })}</span>}
      <code className="state-code">{code}</code>
    </span>
  );
}
