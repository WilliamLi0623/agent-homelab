import { useEffect, useLayoutEffect, useRef, useState, type JSX } from "react";
import { useI18n } from "../i18n/context";
import type { Message } from "../i18n/types";
import type { Task, TaskAttempt } from "../types";
import { Button } from "../ui/Button";
import { ConfirmInline } from "../ui/ConfirmInline";
import { Notice, type NoticeTone } from "../ui/Notice";
import { momentText } from "../ui/TimeText";
import { stateKey, TERMINAL_TASK_STATES, type StateKind } from "./labels";
import { formatCancellationNotice, type ActionResult, type CancelRecord, type OpenRequest } from "./uncertainRequests";
import { RETRYABLE_TASK_STATES, type BusyAction, type Signals } from "./useTaskDetail";

const stateParams: Readonly<Record<string, StateKind>> = { "detail.continuationState": "continuation", "detail.cancel.endedOtherwise": "task" };

// Results are stored with raw state codes and times, so they follow a later
// language change; a state is shown as "label (CODE)".
function useActionText(): (message: Message) => string {
  const { t, format } = useI18n();
  return (message) => {
    const { state, time } = message.params ?? {};
    const kind = stateParams[message.key];
    if (kind && typeof state === "string") {
      const key = stateKey(kind, state);
      return t.message({ key: message.key, params: { ...message.params, state: key ? t("common.labelWithCode", { label: t.message({ key }), code: state }) : state } });
    }
    if (typeof time === "number") return t.message({ key: message.key, params: { ...message.params, time: momentText(format, time) } });
    return t.message(message);
  };
}

interface ActionNoticeProps {
  tone: NoticeTone;
  title?: Message;
  message: Message;
  code?: string;
  // focus: an error or uncertain result of this page's action. polite: any
  // other result. quiet: restored after a reload, nobody just acted.
  manner: "focus" | "polite" | "quiet";
}

export function ActionNotice({ tone, title, message, code, manner }: ActionNoticeProps): JSX.Element {
  const text = useActionText();
  const box = useRef<HTMLDivElement>(null);
  const notice = useRef<HTMLDivElement>(null);
  // Mounted anew for every outcome (its key), so this runs once per outcome.
  useEffect(() => {
    if (manner === "quiet") return;
    box.current?.scrollIntoView?.({ block: "nearest" });
    if (manner === "focus") notice.current?.focus({ preventScroll: true });
  }, []);
  return (
    <div ref={box}>
      <Notice tone={tone} title={title && text(title)} code={code} {...(manner === "focus" ? { ref: notice } : manner === "polite" ? { live: "polite" } : {})}>
        {text(message)}
      </Notice>
    </div>
  );
}

// A result moves when the form around it goes away. It was shown already, so
// it neither scrolls nor takes focus nor speaks again.
const presented = new WeakSet<ActionResult>();

function Result({ result }: { result: ActionResult }): JSX.Element {
  const [manner] = useState<ActionNoticeProps["manner"]>(() => (presented.has(result) ? "quiet" : result.focus ? "focus" : "polite"));
  useEffect(() => { presented.add(result); }, []);
  return <ActionNotice tone={result.tone} title={result.title} message={result.message} code={result.code} manner={manner} />;
}

let resultCount = 0;
const resultKeys = new WeakMap<ActionResult, number>();
function resultKey(result: ActionResult): number {
  const key = resultKeys.get(result) ?? ++resultCount;
  resultKeys.set(result, key);
  return key;
}

export function ResultSlot({ result }: { result?: ActionResult }): JSX.Element | null {
  if (!result) return null;
  return <Result key={resultKey(result)} result={result} />;
}

// Says why an action is off while intake is paused, and reads the mode again.
export function CheckIntake({ onCheck }: { onCheck(): void }): JSX.Element {
  const { t } = useI18n();
  return <Button variant="quiet" onClick={onCheck}>{t("common.checkAgain")}</Button>;
}

interface TaskActionsProps {
  task: Task;
  latestAttempt?: TaskAttempt;
  hasUnknown: boolean;
  intakePaused: boolean;
  busy?: BusyAction;
  // A retry or start without a reply, not yet read back.
  open?: OpenRequest;
  cancellation?: CancelRecord;
  signals: Signals;
  result?: ActionResult;
  onStart(): void;
  onRetry(): void;
  onCancel(attemptID?: string): void;
  onCheckAttempts(): void;
  onCheckCancellation(): void;
  onCheckIntake(): void;
}

// Only the actions that are valid now, with the result of the last one
// directly above them.
export function TaskActions({ task, latestAttempt, hasUnknown, intakePaused, busy, open, cancellation, signals, result, onStart, onRetry, onCancel, onCheckAttempts, onCheckCancellation, onCheckIntake }: TaskActionsProps): JSX.Element {
  const { t } = useI18n();
  const [confirming, setConfirming] = useState<{ attemptID?: string; number?: number }>();
  const [changed, setChanged] = useState<ActionResult>();
  const area = useRef<HTMLDivElement>(null);
  const hadFocus = useRef(false);

  const ended = TERMINAL_TASK_STATES.has(task.state);
  // The panel names one attempt. When that is no longer the latest one, or the
  // task has ended, nothing is sent.
  const outdated = confirming !== undefined && (ended || confirming.attemptID !== latestAttempt?.id);
  useEffect(() => {
    if (!outdated) return;
    setConfirming(undefined);
    setChanged({ tone: "info", message: { key: "detail.cancel.changed" } });
  }, [outdated]);

  // A button that disappears with the state it acted on must not drop the
  // focus to the top of the page.
  useLayoutEffect(() => {
    if (hadFocus.current && document.activeElement === document.body) area.current?.focus({ preventScroll: true });
    hadFocus.current = Boolean(area.current?.contains(document.activeElement));
  });

  const canRetry = !open && RETRYABLE_TASK_STATES.has(task.state);
  const canStart = !open && !ended && !latestAttempt;
  // A cancellation that is still open for the same attempt is checked, never
  // sent a second time.
  const canCancel = !ended && !(cancellation && cancellation.attemptID === latestAttempt?.id);
  const paused = intakePaused ? t("detail.action.paused") : undefined;
  const isBusy = busy !== undefined;

  function act(action: () => void) {
    setChanged(undefined);
    action();
  }

  function confirmCancellation() {
    if (!confirming || outdated) return;
    const { attemptID } = confirming;
    setConfirming(undefined);
    act(() => onCancel(attemptID));
  }

  return (
    <div ref={area} className="task-actions" tabIndex={-1} onFocus={() => { hadFocus.current = true; }} onBlur={(event) => { hadFocus.current = event.currentTarget.contains(event.relatedTarget); }}>
      <ResultSlot result={changed ?? result} />
      {open && (
        <ActionNotice key={`open-${signals.open}`} tone="unknown" title={{ key: "detail.request.lostTitle" }} message={{ key: "detail.request.lostWaiting" }} manner={signals.open ? "focus" : "quiet"} />
      )}
      {cancellation && (cancellation.state === "pending" ? (
        <ActionNotice key={`cancel-${signals.cancel}`} tone="pending" title={{ key: "detail.cancel.pendingTitle" }} code={cancellation.attemptID} manner={signals.cancel ? "polite" : "quiet"}
          message={formatCancellationNotice({ attempt_id: cancellation.attemptID, cleanup_state: "PENDING" }, true, cancellation.attemptID !== undefined && cancellation.attemptNumber !== undefined ? [{ id: cancellation.attemptID, number: cancellation.attemptNumber }] : [])} />
      ) : (
        <ActionNotice key={`cancel-${signals.cancel}`} tone="unknown" title={{ key: "detail.cancel.lostTitle" }} message={{ key: "detail.cancel.lostBody" }} code={cancellation.attemptID} manner={signals.cancel ? "focus" : "quiet"} />
      ))}
      <div className="task-actions__row">
        {open && <Button onClick={onCheckAttempts}>{t("common.checkAgain")}</Button>}
        {cancellation && <Button busy={isBusy} onClick={() => act(onCheckCancellation)}>{t("detail.cancel.check")}</Button>}
        {canStart && <Button variant="primary" busy={isBusy} unavailable={paused} onClick={() => act(onStart)}>{t("detail.startAttempt")}</Button>}
        {canRetry && <Button variant="primary" busy={isBusy} unavailable={hasUnknown ? t("detail.retry.blockedByUnknown") : paused} onClick={() => act(onRetry)}>{t("common.retry")}</Button>}
        {intakePaused && (canStart || (canRetry && !hasUnknown)) && <CheckIntake onCheck={onCheckIntake} />}
        {canCancel && (
          <Button variant="danger" busy={isBusy} aria-expanded={confirming !== undefined} onClick={(event) => {
            // Safari does not focus a clicked button; the panel returns there.
            event.currentTarget.focus();
            setChanged(undefined);
            setConfirming(confirming ? undefined : { attemptID: latestAttempt?.id, number: latestAttempt?.number });
          }}>
            {latestAttempt ? t("detail.cancel.open", { number: latestAttempt.number }) : t("detail.cancel.openCold")}
          </Button>
        )}
      </div>
      {confirming && !outdated && (
        <ConfirmInline
          question={confirming.number === undefined ? t("detail.cancel.questionCold") : t("detail.cancel.question", { number: confirming.number })}
          consequence={t("detail.cancel.consequence")}
          confirm={confirming.number === undefined ? t("detail.cancel.confirmCold") : t("detail.cancel.confirm", { number: confirming.number })}
          keep={confirming.number === undefined ? t("detail.cancel.keepCold") : t("detail.cancel.keep")}
          busy={isBusy}
          onConfirm={confirmCancellation}
          onClose={() => setConfirming(undefined)}
        />
      )}
    </div>
  );
}
