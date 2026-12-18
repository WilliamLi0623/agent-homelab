import { FormEvent, useEffect, useMemo, useRef, useState } from "react";
import { cancelTask, cancellationIntentFor, continueTask, ControllerError, getAttemptDiff, getTask, getTaskAttempts, getTaskEvents, getTaskMessages, retryTask, startTaskAttempt } from "../api/controller";
import { subscribeToTaskEvents } from "../api/events";
import type { AttemptDiff, Task, TaskAttempt, TaskEvent, TaskMessage } from "../types";
import type { CancellationIdentity } from "../api/controller";
import { useI18n } from "../i18n/context";
import type { Message } from "../i18n/types";
import { failureCodeKey, failureDetailMessages, stateKey } from "./labels";
import StateBadge from "./StateBadge";

interface TaskDetailProps {
  taskID: string;
  readOnly?: boolean;
  onTaskChanged(task: Task): void;
}

const terminalTaskStates = new Set(["SUCCEEDED", "FAILED", "BLOCKED", "CANCELLED"]);
const terminalAttemptStates = new Set(["COMPLETED", "PROVIDER_FAILED", "EXECUTION_FAILED", "VALIDATION_FAILED", "CANCELLED"]);

export function formatHistoricalAttemptProfile(profile: string): string {
  return profile;
}

// Names the attempt the cancellation was made for instead of claiming the
// current task stopped. Returned as a message so the view translates it.
export function formatCancellationNotice(cancellation: CancellationIdentity, pending: boolean): Message {
  const outcome = pending ? "pending" : cancellation.cleanup_state === "DONE" ? "cleaned" : "cleanupPending";
  if (cancellation.attempt_id) return { key: `cancel.attempt.${outcome}`, params: { id: cancellation.attempt_id } };
  return { key: `cancel.cold.${outcome}` };
}

function makeIdempotencyKey(): string {
  return `ui-turn-${Date.now()}-${Math.random().toString(16).slice(2)}`;
}

export interface ContinuationIntent {
  readonly taskID: string;
  readonly attemptID: string;
  readonly body: string;
  readonly key: string;
}

// Keep drafts only in memory. A retry of an uncertain send must keep its ledger
// identity; changing the task, attempt or draft is a new explicit operation.
export function continuationIntentFor(current: ContinuationIntent | undefined, taskID: string, attemptID: string, body: string): ContinuationIntent {
  if (current?.taskID === taskID && current.attemptID === attemptID && current.body === body) return current;
  return { taskID, attemptID, body, key: makeIdempotencyKey() };
}

// The panel is remounted per selected task, so a pending continuation (its
// draft and, after an uncertain send, its idempotency key) is kept per task id
// outside the component, in memory only. It is restored when the task is
// selected again and cleared on a confirmed delivery; a changed draft gets a
// new key from continuationIntentFor.
interface PendingContinuation {
  draft: string;
  intent?: ContinuationIntent;
}
const pendingContinuations = new Map<string, PendingContinuation>();

// A small bound for the page lifetime. The oldest draft-only entries are
// evicted first; an entry holding an unconfirmed key is never evicted, even if
// that leaves the store above the bound.
export const MAX_PENDING_CONTINUATIONS = 20;
export function pendingContinuationFor(taskID: string): PendingContinuation | undefined { return pendingContinuations.get(taskID); }
export function pendingContinuationCount(): number { return pendingContinuations.size; }
export function resetPendingContinuations() { pendingContinuations.clear(); }

export function savePendingContinuation(taskID: string, update: Partial<PendingContinuation>) {
  const next = { draft: "", ...pendingContinuations.get(taskID), ...update };
  pendingContinuations.delete(taskID);
  if (!next.draft && !next.intent) return;
  pendingContinuations.set(taskID, next);
  for (const [id, entry] of pendingContinuations) {
    if (pendingContinuations.size <= MAX_PENDING_CONTINUATIONS) break;
    if (!entry.intent) pendingContinuations.delete(id);
  }
}

// A confirmed delivery ends the pending continuation of the task the request
// was made for, whichever task is shown now: its key is dropped, and its draft
// too while it still holds the delivered text.
function settleDeliveredContinuation(taskID: string, intent: ContinuationIntent) {
  const entry = pendingContinuations.get(taskID);
  if (!entry) return;
  savePendingContinuation(taskID, {
    intent: entry.intent === intent ? undefined : entry.intent,
    draft: entry.draft.trim() === intent.body ? "" : entry.draft,
  });
}

export default function TaskDetail({ taskID, readOnly = false, onTaskChanged }: TaskDetailProps) {
  const { t, format } = useI18n();
  const localiseNotice = useLocalisedNotice();
  const [task, setTask] = useState<Task>();
  const [attempts, setAttempts] = useState<TaskAttempt[]>([]);
  const [messages, setMessages] = useState<TaskMessage[]>([]);
  const [events, setEvents] = useState<TaskEvent[]>([]);
  const [diff, setDiff] = useState<AttemptDiff>();
  const [diffLoading, setDiffLoading] = useState(false);
  const [body, setBodyState] = useState(() => pendingContinuations.get(taskID)?.draft ?? "");
  const [loading, setLoading] = useState(true);
  const [working, setWorking] = useState(false);
  const [error, setError] = useState<ControllerError>();
  const [notice, setNotice] = useState<Message>();
  const continuationIntent = useRef<ContinuationIntent | undefined>(pendingContinuations.get(taskID)?.intent);
  function setBody(update: string | ((current: string) => string)) {
    setBodyState((current) => {
      const next = typeof update === "function" ? update(current) : update;
      savePendingContinuation(taskID, { draft: next });
      return next;
    });
  }
  // Every asynchronous result is tagged with the task it was requested for and
  // a generation. A result for another task, or older than what is already
  // shown, is dropped, so a slow reply can never replace the shown task.
  const currentTaskID = useRef(taskID);
  currentTaskID.current = taskID;
  const mounted = useRef(true);
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);
  const nextGeneration = useRef(0);
  const shownGeneration = useRef(0);

  const latestAttempt = useMemo(() => attempts.reduce<TaskAttempt | undefined>((latest, attempt) => !latest || attempt.number > latest.number ? attempt : latest, undefined), [attempts]);
  const canContinue = Boolean(latestAttempt && !terminalAttemptStates.has(latestAttempt.state) && body.trim());

  function claim(requestedID: string): number | undefined {
    const generation = ++nextGeneration.current;
    return requestedID === currentTaskID.current ? generation : undefined;
  }

  function stillCurrent(requestedID: string, generation: number | undefined): boolean {
    if (generation === undefined || requestedID !== currentTaskID.current || generation <= shownGeneration.current) return false;
    shownGeneration.current = generation;
    return true;
  }

  function showTask(requestedID: string, nextTask: Task, generation: number | undefined): boolean {
    if (nextTask.id !== requestedID || !stillCurrent(requestedID, generation)) return false;
    setTask(nextTask);
    onTaskChanged(nextTask);
    return true;
  }

  async function refresh(requestedID = taskID): Promise<void> {
    const generation = claim(requestedID);
    const [nextTask, nextAttempts, nextMessages, nextEvents] = await Promise.all([
      getTask(requestedID),
      getTaskAttempts(requestedID),
      getTaskMessages(requestedID),
      getTaskEvents(requestedID),
    ]);
    if (!showTask(requestedID, nextTask, generation)) return;
    setAttempts(nextAttempts);
    setMessages(nextMessages);
    setEvents(nextEvents);
    const completed = nextAttempts
      .filter((item) => item.state === "COMPLETED")
      .reduce<TaskAttempt | undefined>((latest, item) => !latest || item.number > latest.number ? item : latest, undefined);
    if (completed) {
      setDiffLoading(true);
      getAttemptDiff(requestedID, completed.id)
        .then((nextDiff) => {
          if (mounted.current && requestedID === currentTaskID.current) setDiff(nextDiff);
        })
        .catch(() => {
          if (mounted.current && requestedID === currentTaskID.current) setDiff(undefined);
        })
        .finally(() => {
          if (mounted.current && requestedID === currentTaskID.current) setDiffLoading(false);
        });
    } else {
      setDiff(undefined);
      setDiffLoading(false);
    }
  }

  useEffect(() => {
    let active = true;
    setLoading(true);
    setError(undefined);
    setNotice(undefined);
    void refresh(taskID)
      .catch((cause: unknown) => {
        if (active) setError(cause instanceof ControllerError ? cause : new ControllerError(0, "error.task.loadDetail"));
      })
      .finally(() => active && setLoading(false));
    const subscription = subscribeToTaskEvents(taskID, {
      onEvent(event) {
        if (!active) return;
        setEvents((current) => current.some((item) => item.id === event.id) ? current : [...current, event]);
        void refresh(taskID).catch(() => undefined);
      },
      onError() {
        if (active) setError(new ControllerError(0, "error.events.malformed"));
      },
    });
    return () => {
      active = false;
      subscription.close();
    };
  }, [taskID]);

  // Actions act only on the task whose data is on screen, and only while it is
  // still the selected task.
  function shownTarget(): Task | undefined {
    if (task && task.id === taskID && task.id === currentTaskID.current) return task;
    setError(new ControllerError(409, "error.task.shownChanged"));
    return undefined;
  }

  // A mutation's own result is shown first. A failed refresh afterwards adds
  // an error but never replaces the confirmed result.
  async function refreshAfterMutation(requestedID: string) {
    // A panel that was unmounted meanwhile does not refresh; the remounted
    // panel loads its own data.
    if (!mounted.current) return;
    try {
      await refresh(requestedID);
    } catch {
      if (requestedID === currentTaskID.current) setError(new ControllerError(0, "error.task.refreshFailed"));
    }
  }

  async function retryShownTask() {
    const target = shownTarget();
    if (!target) return;
    setWorking(true);
    setError(undefined);
    setNotice(undefined);
    try {
      const result = await retryTask(target.id);
      if (!showTask(target.id, result.task, claim(target.id))) return;
      setNotice({ key: "detail.retryCreated" });
    } catch (cause: unknown) {
      if (target.id === currentTaskID.current) setError(cause instanceof ControllerError ? cause : new ControllerError(0, "error.task.operationFailed"));
      return;
    } finally {
      setWorking(false);
    }
    await refreshAfterMutation(target.id);
  }

  async function cancelCurrentAttempt() {
    const target = shownTarget();
    if (!target) return;
    // The attempt shown on screen is the one cancelled. A cold request (no
    // attempt id) is sent only when the shown task has no attempt at all.
    const intent = cancellationIntentFor(target.id, latestAttempt?.id);
    setWorking(true);
    setError(undefined);
    setNotice(undefined);
    try {
      const result = await cancelTask(intent.taskID, intent.expectedAttemptID, intent.idempotencyKey);
      if (!showTask(target.id, result.task, claim(target.id))) return;
      setNotice(formatCancellationNotice(result.cancellation, result.pending));
    } catch (cause: unknown) {
      if (target.id === currentTaskID.current) setError(cause instanceof ControllerError ? cause : new ControllerError(0, "error.task.cancelUnconfirmed"));
      return;
    } finally {
      setWorking(false);
    }
    await refreshAfterMutation(target.id);
  }

  async function submitAttempt(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const target = shownTarget();
    if (!target) return;
    setWorking(true);
    setError(undefined);
    try {
      const result = await startTaskAttempt(target.id);
      if (!showTask(target.id, result.task, claim(target.id))) return;
      setAttempts((current) => [...current, result.attempt]);
      setNotice({ key: "detail.attemptCreated", params: { number: result.attempt.number } });
    } catch (cause: unknown) {
      if (target.id === currentTaskID.current) setError(cause instanceof ControllerError ? cause : new ControllerError(0, "error.task.attemptStartFailed"));
    } finally {
      setWorking(false);
    }
  }

  async function submitContinuation(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!latestAttempt || !body.trim()) return;
    const target = shownTarget();
    if (!target) return;
    setWorking(true);
    setError(undefined);
    setNotice(undefined);
    const message = body.trim();
    const intent = continuationIntentFor(continuationIntent.current, target.id, latestAttempt.id, message);
    continuationIntent.current = intent;
    savePendingContinuation(target.id, { intent });
    try {
      const result = await continueTask(intent.taskID, intent.attemptID, intent.body, intent.key);
      if (result.state === "DELIVERED") {
        if (continuationIntent.current === intent) continuationIntent.current = undefined;
        settleDeliveredContinuation(target.id, intent);
        setBody((current) => current.trim() === message ? "" : current);
      }
      if (target.id !== currentTaskID.current) return;
      // The state code is stored, not its label, so the notice follows a
      // later language change.
      setNotice(result.state === "UNKNOWN" ? { key: "detail.continuationUnknown" } : { key: "detail.continuationState", params: { state: result.state } });
    } catch (cause: unknown) {
      if (target.id === currentTaskID.current) setError(cause instanceof ControllerError ? cause : new ControllerError(0, "error.task.continuationFailed"));
      return;
    } finally {
      setWorking(false);
    }
    await refreshAfterMutation(target.id);
  }

  if (loading) return <aside className="task-detail-panel"><p className="state-message">{t("detail.loading")}</p></aside>;
  if (!task) return <aside className="task-detail-panel"><p className="state-message">{t("detail.unavailable")}</p></aside>;

  return (
    <aside className="task-detail-panel" aria-labelledby="detail-title">
      <div className="section-heading"><div><p className="eyebrow">{t("detail.eyebrow")}</p><h2 id="detail-title">{task.objective}</h2></div><StateBadge kind="task" code={task.state} /></div>
      {error && <div className="notice notice-error" role="alert"><span>{t.message({ key: error.messageKey })}</span>{error.status > 0 && <code className="notice-code">{`${error.status} ${error.errorClass}`}</code>}</div>}
      {notice && <div className="notice notice-success" role="status">{t.message(localiseNotice(notice))}</div>}
      <dl className="detail-list"><div><dt>{t("detail.repository")}</dt><dd>{task.repository}</dd></div><div><dt>{t("detail.baseRef")}</dt><dd>{task.base_ref}</dd></div><div><dt>{t("detail.execution")}</dt><dd>{task.execution_class}</dd></div><div><dt>{t("detail.taskId")}</dt><dd className="mono">{task.id}</dd></div></dl>

      <section className="detail-section" aria-labelledby="attempts-title"><div className="subsection-heading"><h3 id="attempts-title">{t("detail.attempts")}</h3><span className="muted-label">{format.number(attempts.length)}</span></div>
        {!readOnly && attempts.length === 0 && <form className="inline-form" onSubmit={submitAttempt}><label htmlFor="attempt-profile">{t("console.form.workerRole")}<output id="attempt-profile" aria-readonly="true">{t("console.form.workerRoleAutomatic")}</output></label><button className="button button-primary" disabled={working}>{t("detail.startAttempt")}</button></form>}
        {attempts.length > 0 && <ol className="attempt-list">{attempts.map((attempt) => <li key={attempt.id}><span><strong>{t("detail.attemptNumber", { number: attempt.number })}</strong><small className="mono">{t("detail.historicalProfile", { profile: formatHistoricalAttemptProfile(attempt.model_profile) })}</small><AttemptFailure code={attempt.failure_code} detail={attempt.failure_detail} /></span><StateBadge kind="attempt" code={attempt.state} /></li>)}</ol>}
      </section>

      {latestAttempt?.state === "COMPLETED" && (
        <section className="detail-section" aria-labelledby="custody-title">
          <div className="subsection-heading">
            <h3 id="custody-title">{t("detail.custody.title")}</h3>
            {diff?.custody_reference && <span className="muted-label mono">{t("detail.custody.reference", { ref: diff.custody_reference })}</span>}
          </div>
          {diffLoading && <p className="state-message">{t("detail.custody.loading")}</p>}
          {!diffLoading && !diff && <p className="state-message">{t("detail.custody.unavailable")}</p>}
          {diff && (
            <div className="custody-diff">
              <div className="custody-meta mono">
                <span>{t("detail.custody.commit", { sha: diff.commit_sha })}</span>
                <span>{t("detail.custody.baseCommit", { sha: diff.base_commit })}</span>
              </div>
              {diff.stat && <pre className="diff-stat">{diff.stat}</pre>}
              {diff.diff && <pre className="diff-preview">{diff.diff}</pre>}
              {diff.truncated && <p className="helper-text">{t("detail.custody.truncated")}</p>}
            </div>
          )}
        </section>
      )}

      <section className="detail-section" aria-labelledby="messages-title"><div className="subsection-heading"><h3 id="messages-title">{t("detail.conversation")}</h3><span className="muted-label">{t("detail.messageCount", { count: messages.length })}</span></div>
        <div className="message-list">{messages.length === 0 ? <p className="state-message">{t("detail.noMessages")}</p> : messages.map((message) => <article className={`message message-${message.role}`} key={message.id}><div className="message-meta">{message.role} · <time dateTime={message.created_at} title={format.relativeTime(message.created_at)}>{format.dateTime(message.created_at)}</time></div><p>{message.body}</p></article>)}</div>
        {!readOnly && latestAttempt && !terminalAttemptStates.has(latestAttempt.state) && <form className="continuation-form" onSubmit={submitContinuation}><label htmlFor="continuation-body">{t("detail.continueLabel")}<textarea id="continuation-body" rows={3} value={body} onChange={(event) => setBody(event.target.value)} placeholder={t("detail.continuePlaceholder")} /></label><button className="button button-primary" disabled={!canContinue || working}>{working ? t("common.sending") : t("detail.sendContinuation")}</button></form>}
      </section>

      <section className="detail-section" aria-labelledby="events-title"><div className="subsection-heading"><h3 id="events-title">{t("detail.events")}</h3><span className="muted-label">{t("detail.liveCursor")}</span></div><ol className="event-list">{events.length === 0 ? <li className="state-message">{t("detail.noEvents")}</li> : events.slice().reverse().map((event) => <li key={event.id}><span className="event-dot" aria-hidden="true" /><span><strong className="mono">{event.type}</strong><small><time dateTime={event.created_at} title={format.relativeTime(event.created_at)}>{format.dateTime(event.created_at)}</time></small></span></li>)}</ol></section>

      {!readOnly && <div className="guarded-actions"><button className="button button-quiet" disabled={working || terminalTaskStates.has(task.state)} onClick={() => void cancelCurrentAttempt()}>{t("common.cancel")}</button><button className="button button-quiet" disabled={working || !["FAILED", "BLOCKED", "CANCELLED"].includes(task.state)} onClick={() => void retryShownTask()}>{t("common.retry")}</button></div>}
    </aside>
  );
}

// A continuation-state notice carries the raw state code; it is shown as
// "label (CODE)" in the active language.
function useLocalisedNotice() {
  const { t } = useI18n();
  return (notice: Message): Message => {
    if (notice.key !== "detail.continuationState" || typeof notice.params?.state !== "string") return notice;
    const code = notice.params.state;
    const key = stateKey("continuation", code);
    return { key: notice.key, params: { state: key ? `${t.message({ key })} (${code})` : code } };
  };
}

// The worker's failure tokens: a translated label when the token is known,
// and always the raw token, which operators search for.
function AttemptFailure({ code, detail }: { code?: string; detail?: string }) {
  const { t } = useI18n();
  if (!code) return null;
  const codeKey = failureCodeKey(code);
  const parts = detail ? failureDetailMessages(detail) : undefined;
  return (
    <>
      <small className="attempt-failure">{codeKey && <span>{t("detail.failure", { label: t.message({ key: codeKey }) })} </span>}<code className="mono">{code}</code></small>
      {detail && <small className="attempt-failure">{parts && <span>{t("detail.failureDetail", { stage: t.message(parts.stage), cause: t.message(parts.cause) })} </span>}<code className="mono">{detail}</code></small>}
    </>
  );
}
