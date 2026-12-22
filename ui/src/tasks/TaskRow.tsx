import type { JSX, MouseEvent, RefCallback } from "react";
import { failureCodeKey, failureDetailMessages, stateKey } from "../components/labels";
import { useI18n, type I18n } from "../i18n/context";
import type { Task } from "../types";
import { ToneIcon } from "../ui/Icon";
import { StateBadge } from "../ui/StateBadge";
import { TimeText } from "../ui/TimeText";
import type { AttemptPeek } from "./triage";

interface TaskRowProps {
  task: Task;
  peek?: AttemptPeek;
  retried: boolean;
  selected: boolean;
  href: string;
  onOpen(): void;
  rowProps: { tabIndex: 0 | -1; ref: RefCallback<HTMLElement>; onFocus(): void };
}

function reasonText(t: I18n["t"], peek: AttemptPeek): string | undefined {
  const parts = peek.failureDetail ? failureDetailMessages(peek.failureDetail) : undefined;
  if (parts) return t("detail.failureDetail", { stage: t.message(parts.stage), cause: t.message(parts.cause) });
  if (peek.failureCode) {
    const key = failureCodeKey(peek.failureCode);
    return key ? t.message({ key }) : peek.failureCode;
  }
  const key = peek.attemptState ? stateKey("attempt", peek.attemptState) : undefined;
  return key ? t.message({ key }) : peek.attemptState;
}

// A link, so a modified click opens the task in another tab. Selecting it here
// is the plain click only.
export function TaskRow({ task, peek, retried, selected, href, onOpen, rowProps }: TaskRowProps): JSX.Element {
  const { t } = useI18n();
  function handleClick(event: MouseEvent<HTMLAnchorElement>) {
    if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    event.preventDefault();
    onOpen();
  }
  const stopped = task.state === "FAILED" || task.state === "BLOCKED";
  const reason = stopped && peek ? reasonText(t, peek) : undefined;
  return (
    <a {...rowProps} className="task-row" data-row={task.id} href={href} aria-current={selected ? "true" : undefined} onClick={handleClick}>
      <span className="task-row__title clamp-2" dir="auto">{task.objective}</span>
      <span className="task-row__meta">
        <StateBadge kind="task" code={task.state} variant="row" />
        <span dir="ltr" translate="no">{task.repository}</span>
        {task.created_at && <TimeText value={task.created_at} />}
      </span>
      {peek?.hasUnknown ? <span className="task-row__reason" data-tone="unknown"><ToneIcon tone="unknown" />{t("console.row.unknownAttempt")}</span>
        : retried ? <span className="task-row__reason">{t("console.row.retried")}</span>
          : reason && <span className="task-row__reason clamp-2" dir="auto">{reason}</span>}
    </a>
  );
}
