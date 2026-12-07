import { FormEvent, useEffect, useMemo, useRef, useState } from "react";
import { cancelTask, cancellationIntentFor, continueTask, ControllerError, getTask, getTaskAttempts, getTaskEvents, getTaskMessages, retryTask, startTaskAttempt } from "../api/controller";
import { subscribeToTaskEvents } from "../api/events";
import type { Task, TaskAttempt, TaskEvent, TaskMessage } from "../types";
import type { CancellationIdentity } from "../api/controller";

interface TaskDetailProps {
  taskID: string;
  onTaskChanged(task: Task): void;
}

const terminalTaskStates = new Set(["SUCCEEDED", "FAILED", "BLOCKED", "CANCELLED"]);
const terminalAttemptStates = new Set(["COMPLETED", "PROVIDER_FAILED", "EXECUTION_FAILED", "VALIDATION_FAILED", "CANCELLED"]);

export function formatHistoricalAttemptProfile(profile: string): string {
  return profile;
}

export function formatCancellationNotice(cancellation: CancellationIdentity, pending: boolean): string {
  const target = cancellation.attempt_id ? `Attempt ${cancellation.attempt_id}` : "The request made before an attempt existed";
  if (pending) return `${target}: cancellation is pending; work is not yet confirmed stopped.`;
  return cancellation.cleanup_state === "DONE"
    ? `${target}: cancellation completed and resources were cleaned up.`
    : `${target}: cancellation completed. Resource cleanup is pending.`;
}

function stateLabel(state: string): string {
  return state.replaceAll("_", " ").toLowerCase();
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

export default function TaskDetail({ taskID, onTaskChanged }: TaskDetailProps) {
  const [task, setTask] = useState<Task>();
  const [attempts, setAttempts] = useState<TaskAttempt[]>([]);
  const [messages, setMessages] = useState<TaskMessage[]>([]);
  const [events, setEvents] = useState<TaskEvent[]>([]);
  const [body, setBodyState] = useState(() => pendingContinuations.get(taskID)?.draft ?? "");
  const [loading, setLoading] = useState(true);
  const [working, setWorking] = useState(false);
  const [error, setError] = useState<ControllerError>();
  const [notice, setNotice] = useState<string>();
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
  }

  useEffect(() => {
    let active = true;
    setLoading(true);
    setError(undefined);
    setNotice(undefined);
    void refresh(taskID)
      .catch((cause: unknown) => {
        if (active) setError(cause instanceof ControllerError ? cause : new ControllerError(0, "Could not load task details."));
      })
      .finally(() => active && setLoading(false));
    const subscription = subscribeToTaskEvents(taskID, {
      onEvent(event) {
        if (!active) return;
        setEvents((current) => current.some((item) => item.id === event.id) ? current : [...current, event]);
        void refresh(taskID).catch(() => undefined);
      },
      onError(cause) {
        if (active) setError(new ControllerError(0, cause.message));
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
    setError(new ControllerError(409, "The shown task changed; review it before acting."));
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
      if (requestedID === currentTaskID.current) setError(new ControllerError(0, "The operation was accepted, but the task view could not be refreshed. Reload the task to see its current state."));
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
      setNotice("Retry attempt created.");
    } catch (cause: unknown) {
      if (target.id === currentTaskID.current) setError(cause instanceof ControllerError ? cause : new ControllerError(0, "The operation could not be completed."));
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
      if (target.id === currentTaskID.current) setError(cause instanceof ControllerError ? cause : new ControllerError(0, "Cancellation could not be confirmed. Retry uses the same request identity."));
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
      setNotice(`Attempt ${result.attempt.number} created.`);
    } catch (cause: unknown) {
      if (target.id === currentTaskID.current) setError(cause instanceof ControllerError ? cause : new ControllerError(0, "The attempt could not be started."));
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
      setNotice(result.state === "UNKNOWN" ? "Continuation outcome is unknown. Retry checks the same request." : `Continuation ${stateLabel(result.state)}.`);
    } catch (cause: unknown) {
      if (target.id === currentTaskID.current) setError(cause instanceof ControllerError ? cause : new ControllerError(0, "The continuation could not be delivered."));
      return;
    } finally {
      setWorking(false);
    }
    await refreshAfterMutation(target.id);
  }

  if (loading) return <aside className="task-detail-panel"><p className="state-message">Loading task detail…</p></aside>;
  if (!task) return <aside className="task-detail-panel"><p className="state-message">Task detail is unavailable.</p></aside>;

  return (
    <aside className="task-detail-panel" aria-labelledby="detail-title">
      <div className="section-heading"><div><p className="eyebrow">Selected task</p><h2 id="detail-title">{task.objective}</h2></div><span className={`state state-${task.state.toLowerCase()}`}>{stateLabel(task.state)}</span></div>
      {error && <div className="notice notice-error" role="alert">{error.message}</div>}
      {notice && <div className="notice notice-success" role="status">{notice}</div>}
      <dl className="detail-list"><div><dt>Repository</dt><dd>{task.repository}</dd></div><div><dt>Base ref</dt><dd>{task.base_ref}</dd></div><div><dt>Execution</dt><dd>{task.execution_class}</dd></div><div><dt>Task ID</dt><dd className="mono">{task.id}</dd></div></dl>

      <section className="detail-section" aria-labelledby="attempts-title"><div className="subsection-heading"><h3 id="attempts-title">Attempts</h3><span className="muted-label">{attempts.length}</span></div>
        {attempts.length === 0 && <form className="inline-form" onSubmit={submitAttempt}><label htmlFor="attempt-profile">Worker role<output id="attempt-profile" aria-readonly="true">Automatic (Codex quota state)</output></label><button className="button button-primary" disabled={working}>Start attempt</button></form>}
        {attempts.length > 0 && <ol className="attempt-list">{attempts.map((attempt) => <li key={attempt.id}><span><strong>Attempt {attempt.number}</strong><small className="mono">Historical profile: {formatHistoricalAttemptProfile(attempt.model_profile)}</small></span><span className={`state state-${attempt.state.toLowerCase()}`}>{stateLabel(attempt.state)}</span></li>)}</ol>}
      </section>

      <section className="detail-section" aria-labelledby="messages-title"><div className="subsection-heading"><h3 id="messages-title">Conversation</h3><span className="muted-label">{messages.length} messages</span></div>
        <div className="message-list">{messages.length === 0 ? <p className="state-message">No operator messages yet.</p> : messages.map((message) => <article className={`message message-${message.role}`} key={message.id}><div className="message-meta">{message.role} · {new Date(message.created_at).toLocaleString()}</div><p>{message.body}</p></article>)}</div>
        {latestAttempt && !terminalAttemptStates.has(latestAttempt.state) && <form className="continuation-form" onSubmit={submitContinuation}><label htmlFor="continuation-body">Continue this attempt<textarea id="continuation-body" rows={3} value={body} onChange={(event) => setBody(event.target.value)} placeholder="Send a bounded instruction to the running attempt." /></label><button className="button button-primary" disabled={!canContinue || working}>{working ? "Sending…" : "Send continuation"}</button></form>}
      </section>

      <section className="detail-section" aria-labelledby="events-title"><div className="subsection-heading"><h3 id="events-title">Event timeline</h3><span className="muted-label">live cursor</span></div><ol className="event-list">{events.length === 0 ? <li className="state-message">No events recorded.</li> : events.slice().reverse().map((event) => <li key={event.id}><span className="event-dot" aria-hidden="true" /><span><strong>{event.type}</strong><small>{new Date(event.created_at).toLocaleString()}</small></span></li>)}</ol></section>

      <div className="guarded-actions"><button className="button button-quiet" disabled={working || terminalTaskStates.has(task.state)} onClick={() => void cancelCurrentAttempt()}>Cancel</button><button className="button button-quiet" disabled={working || !["FAILED", "BLOCKED", "CANCELLED"].includes(task.state)} onClick={() => void retryShownTask()}>Retry</button></div>
    </aside>
  );
}
