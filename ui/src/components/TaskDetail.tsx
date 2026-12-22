import { FormEvent, useEffect, useMemo, useRef, useState } from "react";
import { cancelTask, cancellationIntentFor, continueTask, ControllerError, getAttemptDiff, getTask, getTaskAttempts, getTaskEvents, getTaskMessages, getUIStatus, retryTask, startTaskAttempt } from "../api/controller";
import { subscribeToTaskEvents, type StreamStatus } from "../api/events";
import type { AttemptDiff, Task, TaskAttempt, TaskEvent, TaskMessage } from "../types";
import type { CancellationIdentity } from "../api/controller";
import { useI18n } from "../i18n/context";
import type { Message, MessageKey } from "../i18n/types";
import DiffView from "./DiffView";
import CopyButton from "./CopyButton";
import HandoffCard from "./HandoffCard";
import RetryHandoffCard from "./RetryHandoffCard";
import { failureCodeKey, failureDetailMessages, stateKey } from "./labels";
import StateBadge from "./StateBadge";

interface TaskDetailProps {
  taskID: string;
  readOnly?: boolean;
  onTaskChanged(task: Task): void;
}

const terminalTaskStates = new Set(["SUCCEEDED", "FAILED", "BLOCKED", "CANCELLED"]);
const terminalAttemptStates = new Set(["COMPLETED", "PROVIDER_FAILED", "EXECUTION_FAILED", "VALIDATION_FAILED", "CANCELLED"]);
const EVENT_REFRESH_DEBOUNCE_MS = 300;
const REFRESH_RETRY_MS = 5_000;
const finalTaskEvent = /^task\.(succeeded|failed|blocked|cancelled|legacy_closed)$/i;

// The event that ended the task, unless a later retry made it active again.
function finalEventID(events: TaskEvent[]): string | undefined {
  for (let i = events.length - 1; i >= 0 && events[i].type !== "task.retry_requested"; i--) {
    if (finalTaskEvent.test(events[i].type)) return events[i].id;
  }
  return undefined;
}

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

const streamStatusKey: Record<StreamStatus, MessageKey> = {
  connecting: "detail.stream.connecting",
  live: "detail.stream.live",
  reconnecting: "detail.stream.reconnecting",
  ended: "detail.stream.ended",
  failed: "detail.stream.failed",
};

export default function TaskDetail({ taskID, readOnly = false, onTaskChanged }: TaskDetailProps) {
  const { t, format } = useI18n();
  const localiseNotice = useLocalisedNotice();
  const [task, setTask] = useState<Task>();
  const [attempts, setAttempts] = useState<TaskAttempt[]>([]);
  const [messages, setMessages] = useState<TaskMessage[]>([]);
  const [events, setEvents] = useState<TaskEvent[]>([]);
  const [diff, setDiff] = useState<AttemptDiff>();
  const [diffLoading, setDiffLoading] = useState(false);
  const [diffError, setDiffError] = useState<"not-found" | "load-failed">();
  const [streamStatus, setStreamStatus] = useState<StreamStatus>("connecting");
  const [sessionExpired, setSessionExpired] = useState(false);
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
  const refreshTimer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const seenEventIDs = useRef<Set<string>>(new Set());
  const lastEventID = useRef("");
  const shownState = useRef<string | undefined>(undefined);
  // Set only while the stream is open or reconnecting.
  const subscription = useRef<{ close(): void } | undefined>(undefined);
  const streamFailed = useRef(false);
  // The final event for which an active-looking task was already read again,
  // and whether that second read is still due.
  const recheckedFinalEventID = useRef<string | undefined>(undefined);
  const recheckDue = useRef(false);
  const loadedDiffAttemptID = useRef<string | undefined>(undefined);

  const latestAttempt = useMemo(() => attempts.reduce<TaskAttempt | undefined>((latest, attempt) => !latest || attempt.number > latest.number ? attempt : latest, undefined), [attempts]);
  const completedAttempt = useMemo(
    () => attempts
      .filter((item) => item.state === "COMPLETED")
      .reduce<TaskAttempt | undefined>((latest, item) => !latest || item.number > latest.number ? item : latest, undefined),
    [attempts],
  );
  const hasUnknownAttempt = useMemo(() => attempts.some((attempt) => attempt.state === "UNKNOWN"), [attempts]);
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
    shownState.current = nextTask.state;
    setTask(nextTask);
    onTaskChanged(nextTask);
    return true;
  }

  async function refresh(requestedID = taskID, forceDiff = false): Promise<Task | undefined> {
    const generation = claim(requestedID);
    const [nextTask, nextAttempts, nextMessages, nextEvents] = await Promise.all([
      getTask(requestedID),
      getTaskAttempts(requestedID),
      getTaskMessages(requestedID),
      getTaskEvents(requestedID),
    ]);
    if (!showTask(requestedID, nextTask, generation)) return undefined;
    for (const item of nextEvents) {
      seenEventIDs.current.add(item.id);
    }
    // A list read before the newest streamed event must not move the cursor back.
    const newestEvent = nextEvents[nextEvents.length - 1];
    if (newestEvent && (!lastEventID.current || nextEvents.some((item) => item.id === lastEventID.current))) lastEventID.current = newestEvent.id;
    setAttempts(nextAttempts);
    setMessages(nextMessages);
    setEvents(nextEvents);
    const completed = nextAttempts
      .filter((item) => item.state === "COMPLETED")
      .reduce<TaskAttempt | undefined>((latest, item) => !latest || item.number > latest.number ? item : latest, undefined);
    if (completed) {
      if (forceDiff || loadedDiffAttemptID.current !== completed.id) {
        loadedDiffAttemptID.current = completed.id;
        setDiffLoading(true);
        setDiffError(undefined);
        getAttemptDiff(requestedID, completed.id)
          .then((nextDiff) => {
            if (mounted.current && requestedID === currentTaskID.current) {
              setDiff(nextDiff);
              setDiffError(undefined);
            }
          })
          .catch((cause: unknown) => {
            if (mounted.current && requestedID === currentTaskID.current) {
              loadedDiffAttemptID.current = undefined;
              setDiff(undefined);
              setDiffError(cause instanceof ControllerError && cause.errorClass === "not-found" ? "not-found" : "load-failed");
            }
          })
          .finally(() => {
            if (mounted.current && requestedID === currentTaskID.current) setDiffLoading(false);
          });
      }
    } else {
      loadedDiffAttemptID.current = undefined;
      setDiff(undefined);
      setDiffError(undefined);
      setDiffLoading(false);
    }
    recheckDue.current = false;
    if (!terminalTaskStates.has(nextTask.state)) {
      if (!streamFailed.current) openStream(requestedID);
      // The four reads are not one snapshot. An active task whose history holds
      // its final event was read too early, and a stream that starts after that
      // event stays silent, so the task is read again, once per final event.
      const finalID = finalEventID(nextEvents);
      if (finalID && finalID !== recheckedFinalEventID.current) {
        recheckedFinalEventID.current = finalID;
        recheckDue.current = true;
        scheduleRefresh(requestedID);
      }
    } else {
      const wasOpen = closeStream(requestedID);
      // The opposite case: if the history does not hold the event of the
      // final state, load once more to pick up the rest.
      if (wasOpen && !finalEventID(nextEvents)) scheduleRefresh(requestedID);
    }
    return nextTask;
  }

  function isShown(requestedID: string): boolean {
    return mounted.current && requestedID === currentTaskID.current;
  }

  function scheduleRefresh(requestedID: string, delay = EVENT_REFRESH_DEBOUNCE_MS) {
    if (!isShown(requestedID)) return;
    if (refreshTimer.current !== undefined) clearTimeout(refreshTimer.current);
    refreshTimer.current = setTimeout(() => {
      refreshTimer.current = undefined;
      if (!isShown(requestedID)) return;
      void refresh(requestedID).catch((cause: unknown) => {
        // With the stream ended, or silent behind the final event, nothing else
        // would update an active task, so the check is repeated until the task
        // can be read again or no longer exists.
        if (cause instanceof ControllerError && cause.errorClass === "not-found") return;
        const streamEnded = !subscription.current && !streamFailed.current;
        const stranded = (streamEnded || recheckDue.current) && !terminalTaskStates.has(shownState.current ?? "");
        if (stranded && refreshTimer.current === undefined) scheduleRefresh(requestedID, REFRESH_RETRY_MS);
      });
    }, delay);
  }

  function closeStream(requestedID: string): boolean {
    if (!isShown(requestedID)) return false;
    const wasOpen = subscription.current !== undefined;
    subscription.current?.close();
    subscription.current = undefined;
    setStreamStatus("ended");
    setSessionExpired(false);
    return wasOpen;
  }

  // Follows the shown task from the last seen event. Does nothing while a
  // subscription is open, and never touches the notice, the draft or the diff.
  function openStream(requestedID: string) {
    if (!isShown(requestedID) || subscription.current) return;
    let reconnectStreak = 0;
    streamFailed.current = false;
    subscription.current = subscribeToTaskEvents(requestedID, {
      onEvent(event) {
        if (!isShown(requestedID)) return;
        if (event.id) lastEventID.current = event.id;
        if (seenEventIDs.current.has(event.id)) return;
        seenEventIDs.current.add(event.id);
        setEvents((current) => current.some((item) => item.id === event.id) ? current : [...current, event]);
        scheduleRefresh(requestedID);
      },
      onStatus(status) {
        if (!isShown(requestedID)) return;
        setStreamStatus(status);
        if (status === "failed") {
          subscription.current = undefined;
          streamFailed.current = true;
          return;
        }
        if (status === "live" || status === "ended") {
          reconnectStreak = 0;
          setSessionExpired(false);
          if (status === "ended") {
            // Confirm the end: a refresh that shows an active task resubscribes.
            subscription.current = undefined;
            scheduleRefresh(requestedID);
          }
          return;
        }
        if (status === "reconnecting") {
          reconnectStreak += 1;
          if (reconnectStreak >= 3) {
            void getUIStatus()
              .then(() => undefined)
              .catch((cause: unknown) => {
                if (isShown(requestedID) && subscription.current && cause instanceof ControllerError && cause.errorClass === "access-session") {
                  setSessionExpired(true);
                }
              });
          }
        }
      },
      onError() {
        if (isShown(requestedID)) setError(new ControllerError(0, "error.events.malformed"));
      },
    }, undefined, lastEventID.current);
  }

  useEffect(() => {
    let active = true;
    seenEventIDs.current = new Set();
    lastEventID.current = "";
    shownState.current = undefined;
    streamFailed.current = false;
    recheckedFinalEventID.current = undefined;
    recheckDue.current = false;
    loadedDiffAttemptID.current = undefined;
    setLoading(true);
    setError(undefined);
    setNotice(undefined);
    setDiff(undefined);
    setStreamStatus("connecting");
    setSessionExpired(false);

    // A successful refresh also opens the event stream of an active task.
    void refresh(taskID)
      .catch((cause: unknown) => {
        if (active) setError(cause instanceof ControllerError ? cause : new ControllerError(0, "error.task.loadDetail"));
      })
      .finally(() => active && setLoading(false));

    return () => {
      active = false;
      if (refreshTimer.current !== undefined) {
        clearTimeout(refreshTimer.current);
        refreshTimer.current = undefined;
      }
      subscription.current?.close();
      subscription.current = undefined;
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
      if (!terminalTaskStates.has(result.task.state)) openStream(target.id);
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
      if (!terminalTaskStates.has(result.task.state)) openStream(target.id);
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

  const streamClass = sessionExpired ? "conn-state conn-state--expired" : `conn-state conn-state--${streamStatus}`;
  const streamLabel = sessionExpired ? t("detail.stream.sessionExpired") : t.message({ key: streamStatusKey[streamStatus] });

  return (
    <aside className="task-detail-panel" aria-labelledby="detail-title">
      <div className="section-heading"><div><p className="eyebrow">{t("detail.eyebrow")}</p><h2 id="detail-title">{task.objective}</h2></div><StateBadge kind="task" code={task.state} /></div>
      {error && <div className="notice notice-error" role="alert"><span>{t.message({ key: error.messageKey })}</span>{error.status > 0 && <code className="notice-code">{`${error.status} ${error.errorClass}`}</code>}</div>}
      {notice && <div className="notice notice-success" role="status">{t.message(localiseNotice(notice))}</div>}
      {hasUnknownAttempt && <div className="notice notice-warning" role="status">{t("detail.reconcileHold")}</div>}
      {readOnly && ["FAILED", "BLOCKED"].includes(task.state) && <div className="notice notice-info" role="status">{t("detail.handleInHermes")}</div>}
      <dl className="detail-list">
        <div><dt>{t("detail.repository")}</dt><dd>{task.repository}</dd></div>
        <div><dt>{t("detail.baseRef")}</dt><dd>{task.base_ref}</dd></div>
        <div><dt>{t("detail.execution")}</dt><dd>{task.execution_class}</dd></div>
        <div><dt>{t("detail.taskId")}</dt><dd className="mono">{task.id}</dd></div>
        {task.created_at && <div><dt>{t("detail.createdAt")}</dt><dd><time dateTime={task.created_at}>{format.dateTime(task.created_at)}</time></dd></div>}
        {task.idempotency_key && <div><dt>{t("detail.idempotencyKey")}</dt><dd className="detail-key-value mono"><span>{task.idempotency_key}</span><CopyButton value={task.idempotency_key} label={t("detail.idempotencyKey")} /></dd></div>}
      </dl>
      {readOnly && ["FAILED", "CANCELLED"].includes(task.state) && !hasUnknownAttempt && <RetryHandoffCard task={task} latestAttempt={latestAttempt} />}

      <section className="detail-section" aria-labelledby="attempts-title"><div className="subsection-heading"><h3 id="attempts-title">{t("detail.attempts")}</h3><span className="muted-label">{format.number(attempts.length)}</span></div>
        {!readOnly && attempts.length === 0 && <form className="inline-form" onSubmit={submitAttempt}><label htmlFor="attempt-profile">{t("console.form.workerRole")}<output id="attempt-profile" aria-readonly="true">{t("console.form.workerRoleAutomatic")}</output></label><button className="button button-primary" disabled={working}>{t("detail.startAttempt")}</button></form>}
        {attempts.length > 0 && <ol className="attempt-list">{attempts.map((attempt) => <li key={attempt.id}><span><strong>{t("detail.attemptNumber", { number: attempt.number })}</strong><small className={attempt.model_profile === "worker-strong" ? "profile-badge profile-badge--strong mono" : "profile-badge mono"}>{t("detail.historicalProfile", { profile: formatHistoricalAttemptProfile(attempt.model_profile) })}</small>{attempt.route && <small className="route-meta mono">{t("detail.routeSummary", { provider: attempt.route.provider, model: attempt.route.model, effort: attempt.route.reasoning_effort, mode: attempt.route.mode })}</small>}<AttemptFailure code={attempt.failure_code} detail={attempt.failure_detail} /></span><StateBadge kind="attempt" code={attempt.state} /></li>)}</ol>}
      </section>

      {completedAttempt && (
        <section className="detail-section" aria-labelledby="custody-title">
          <div className="subsection-heading">
            <h3 id="custody-title">{t("detail.custody.title")}</h3>
            {diff?.custody_reference && <span className="muted-label mono">{t("detail.custody.reference", { ref: diff.custody_reference })}</span>}
          </div>
          {diffLoading && <p className="state-message">{t("detail.custody.loading")}</p>}
          {!diffLoading && !diff && <p className="state-message">{diffError === "load-failed" ? t("detail.custody.loadFailed") : t("detail.custody.unavailable")}</p>}
          {diff && (
            <div className="custody-diff">
              <div className="custody-meta mono">
                {diff.branch && <span>{t("detail.custody.branch", { branch: diff.branch })}</span>}
                <span>{t("detail.custody.commit", { sha: diff.commit_sha })}</span>
                <span>{t("detail.custody.baseCommit", { sha: diff.base_commit })}</span>
              </div>
              {diff.truncated && <p className="notice notice-warning helper-text">{t("detail.custody.truncated")}</p>}
              <HandoffCard taskID={task.id} diff={diff} />
              {diff.stat && <pre className="diff-stat">{diff.stat}</pre>}
              {diff.diff && <DiffView diff={diff.diff} />}
            </div>
          )}
        </section>
      )}

      <section className="detail-section" aria-labelledby="messages-title"><div className="subsection-heading"><h3 id="messages-title">{t("detail.conversation")}</h3><span className="muted-label">{t("detail.messageCount", { count: messages.length })}</span></div>
        <div className="message-list">{messages.length === 0 ? <p className="state-message">{t("detail.noMessages")}</p> : messages.map((message) => <article className={`message message-${message.role}`} key={message.id}><div className="message-meta">{message.role} · <time dateTime={message.created_at} title={format.relativeTime(message.created_at)}>{format.dateTime(message.created_at)}</time></div><p>{message.body}</p></article>)}</div>
        {!readOnly && latestAttempt && !terminalAttemptStates.has(latestAttempt.state) && <form className="continuation-form" onSubmit={submitContinuation}><label htmlFor="continuation-body">{t("detail.continueLabel")}<textarea id="continuation-body" rows={3} value={body} onChange={(event) => setBody(event.target.value)} placeholder={t("detail.continuePlaceholder")} /></label><button className="button button-primary" disabled={!canContinue || working}>{working ? t("common.sending") : t("detail.sendContinuation")}</button></form>}
      </section>

      <section className="detail-section" aria-labelledby="events-title"><div className="subsection-heading"><h3 id="events-title">{t("detail.events")}</h3><span className={streamClass}>{streamLabel}</span></div><ol className="event-list">{events.length === 0 ? <li className="state-message">{t("detail.noEvents")}</li> : events.slice().reverse().map((event) => <li key={event.id}><span className="event-dot" aria-hidden="true" /><span><strong className="mono">{event.type}</strong><small><time dateTime={event.created_at} title={format.relativeTime(event.created_at)}>{format.dateTime(event.created_at)}</time></small></span></li>)}</ol></section>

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
