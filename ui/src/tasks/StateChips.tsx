import type { JSX } from "react";
import type { TaskFilterState } from "../hash";
import { useI18n } from "../i18n/context";
import type { MessageKey } from "../i18n/types";

const chips: readonly [TaskFilterState, MessageKey][] = [
  ["attention", "console.filter.state.attention"],
  ["active", "console.filter.state.active"],
  ["done", "console.filter.state.done"],
  ["all", "console.filter.state.all"],
];

interface StateChipsProps {
  value: TaskFilterState;
  // Undefined until the list was read once: a dash, never a zero.
  counts?: Record<TaskFilterState, number>;
  onChange(value: TaskFilterState): void;
}

export function StateChips({ value, counts, onChange }: StateChipsProps): JSX.Element {
  const { t, format } = useI18n();
  return (
    <div className="state-chips" role="group" aria-label={t("console.filter.state")}>
      {chips.map(([state, label]) => (
        <button key={state} type="button" className="chip" aria-pressed={value === state} onClick={() => onChange(state)}>
          <span>{t.message({ key: label })}</span>
          {" "}
          <span className="chip__count">{counts ? format.number(counts[state]) : "–"}</span>
        </button>
      ))}
    </div>
  );
}
