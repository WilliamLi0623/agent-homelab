import { useLayoutEffect, useRef, type FocusEvent, type JSX, type ReactNode } from "react";
import type { TaskFilterState } from "../hash";
import { useI18n } from "../i18n/context";
import type { MessageKey } from "../i18n/types";
import type { Task } from "../types";
import { Button } from "../ui/Button";
import type { Region } from "../ui/region";
import { RegionState } from "../ui/RegionState";
import type { useRovingList } from "../ui/useRovingList";
import { TaskRow } from "./TaskRow";
import { groupSize, type AttemptPeek, type TaskGroup } from "./triage";

const titles: Record<TaskGroup["id"], MessageKey> = {
  attention: "console.filter.state.attention",
  active: "console.filter.state.active",
  done: "console.filter.state.done",
};

interface TaskListProps {
  region: Region<Task[]>;
  // The groups the state filter leaves, in order.
  groups: TaskGroup[];
  // Whether a repository or search filter hides tasks as well.
  narrowed: boolean;
  filter: TaskFilterState;
  empty: string;
  selectedID?: string;
  peeks: ReadonlyMap<string, AttemptPeek>;
  retried: ReadonlySet<string>;
  checked: { done: number; total: number };
  olderOpen: boolean;
  onOlder(open: boolean): void;
  // The page owns the roving list: j, k and Back move its focus too.
  roving: ReturnType<typeof useRovingList>;
  errorActions?: ReactNode;
  onRetry(): void;
  onClear(): void;
  onOpen(id: string): void;
  hrefFor(id: string): string;
}

export function TaskList(props: TaskListProps): JSX.Element {
  const { t, format } = useI18n();
  const { region, groups, narrowed, filter, empty, selectedID, peeks, retried, checked, olderOpen, onOlder, roving, errorActions, onRetry, onClear, onOpen, hrefFor } = props;

  // Each group has its own list, so a row that changes group is a new element
  // and the focus of the old one is lost. It goes to the new one, else to the
  // fold the row is in, else to the row that is the tab stop.
  const box = useRef<HTMLDivElement>(null);
  const focused = useRef<string | undefined>(undefined);
  useLayoutEffect(() => {
    const id = focused.current;
    if (id === undefined || document.activeElement !== document.body || roving.focus(id)) return;
    focused.current = undefined;
    const folded = !olderOpen && groups.some((group) => group.older.some((task) => task.id === id));
    box.current?.querySelector<HTMLElement>(folded ? ".task-group__older > summary" : '[data-row][tabindex="0"]')?.focus({ preventScroll: true });
  });
  function handleFocus(event: FocusEvent) {
    focused.current = event.target.closest<HTMLElement>("[data-row]")?.dataset.row;
  }
  function handleBlur(event: FocusEvent) {
    // When the window loses focus, the row keeps its place in the page.
    if (document.activeElement !== event.target) focused.current = undefined;
  }

  const rows = (tasks: Task[], done: boolean) => (
    <ul className="task-list" role="list">
      {tasks.map((task) => (
        <li key={task.id}>
          <TaskRow task={task} peek={peeks.get(task.id)} retried={done && retried.has(task.id)} selected={task.id === selectedID} href={hrefFor(task.id)} onOpen={() => onOpen(task.id)} rowProps={roving.rowProps(task.id)} />
        </li>
      ))}
    </ul>
  );

  function section(group: TaskGroup): JSX.Element | null {
    const size = groupSize(group);
    // "Nothing needs you" is a statement about the whole list, not about a
    // filtered part of it.
    const allClear = group.id === "attention" && size === 0 && !narrowed;
    if (size === 0 && !allClear) return null;
    const id = `task-group-${group.id}`;
    return (
      <section key={group.id} aria-labelledby={id}>
        <h2 id={id} className="task-group__title"><span>{t.message({ key: titles[group.id] })}</span> <span className="task-group__count">{format.number(size)}</span></h2>
        {allClear && <p className="region-text">{t("console.attention.none")}</p>}
        {group.tasks.length > 0 && rows(group.tasks, group.id === "done")}
        {group.older.length > 0 && (
          <details className="task-group__older" open={olderOpen} onToggle={(event) => { if (event.target === event.currentTarget) onOlder(event.currentTarget.open); }}>
            <summary>{t("console.list.older", { count: group.older.length })}</summary>
            {olderOpen && rows(group.older, false)}
          </details>
        )}
        {group.id === "attention" && checked.total > 0 && <p className="task-group__note">{t("console.attention.checked", { checked: checked.done, total: checked.total })}</p>}
      </section>
    );
  }

  return (
    <RegionState region={region} loading={t("console.list.loading")} errorTitle={t("console.list.failed")} isEmpty={(tasks) => tasks.length === 0} empty={empty} onRetry={onRetry} errorActions={errorActions}>
      {() => {
        const nothing = groups.every((group) => groupSize(group) === 0);
        if (nothing && (narrowed || filter !== "attention")) {
          return <div className="task-list-empty"><p className="region-text">{t("console.filter.noMatch")}</p><Button onClick={onClear}>{t("console.filter.clear")}</Button></div>;
        }
        return <div ref={box} className="task-groups" onKeyDown={roving.onKeyDown} onFocus={handleFocus} onBlur={handleBlur}>{groups.map(section)}</div>;
      }}
    </RegionState>
  );
}
