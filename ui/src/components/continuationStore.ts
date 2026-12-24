// Drafts and unconfirmed continuations of the task view, in memory only.
import type { TaskAttempt } from "../types";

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
export interface PendingContinuation {
  readonly draft: string;
  readonly intent?: ContinuationIntent;
  // Unconfirmed requests whose attempt was replaced by a later one, oldest
  // first. They are checked beside the form and leave only when settled.
  readonly parked?: readonly ContinuationIntent[];
}
// An entry is replaced, never changed, so that a view sees every change.
const pendingContinuations = new Map<string, PendingContinuation>();

// A reply can arrive after its panel has gone; the panel shown now then learns
// from the store that its entry has changed. `delivered`: the request that was
// set aside and has just left the list because it was delivered.
type Listener = (delivered?: ContinuationIntent) => void;
const listeners = new Set<Listener>();
export function subscribeToContinuations(listener: Listener): () => void {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}
function notify(delivered?: ContinuationIntent) { for (const listener of [...listeners]) listener(delivered); }

// A small bound for the page lifetime. The oldest draft-only entries are
// evicted first; an entry holding a request, in the form or set aside, is never
// evicted, even if that leaves the store above the bound.
export const MAX_PENDING_CONTINUATIONS = 20;
export function pendingContinuationFor(taskID: string): PendingContinuation | undefined { return pendingContinuations.get(taskID); }
export function pendingContinuationCount(): number { return pendingContinuations.size; }
export function resetPendingContinuations() {
  pendingContinuations.clear();
  notify();
}

export function savePendingContinuation(taskID: string, update: Partial<PendingContinuation>) {
  const next = { draft: "", ...pendingContinuations.get(taskID), ...update };
  pendingContinuations.delete(taskID);
  if (next.draft || next.intent || next.parked) pendingContinuations.set(taskID, next);
  for (const [id, entry] of pendingContinuations) {
    if (pendingContinuations.size <= MAX_PENDING_CONTINUATIONS) break;
    if (!entry.intent && !entry.parked) pendingContinuations.delete(id);
  }
  notify();
}

export function isParked(intent: ContinuationIntent): boolean {
  return pendingContinuations.get(intent.taskID)?.parked?.includes(intent) ?? false;
}

// Once a later attempt exists, an unconfirmed request no longer holds the form:
// it is set aside with its key, and its text leaves the form. The request is
// returned when that happened. An attempt that has only ended was not replaced,
// and an attempt missing from the list proves nothing.
export function parkReplacedContinuation(taskID: string, attempts: readonly Pick<TaskAttempt, "id" | "number">[]): ContinuationIntent | undefined {
  const entry = pendingContinuations.get(taskID);
  const intent = entry?.intent;
  if (!entry || !isUnconfirmed(intent)) return undefined;
  const own = attempts.find((attempt) => attempt.id === intent.attemptID);
  if (!own || !attempts.some((attempt) => attempt.number > own.number)) return undefined;
  savePendingContinuation(taskID, { intent: undefined, draft: entry.draft.trim() === intent.body ? "" : entry.draft, parked: [...(entry.parked ?? []), intent] });
  return intent;
}

// Only for a request with a final answer.
export function dropParkedContinuation(intent: ContinuationIntent) {
  const rest = pendingContinuations.get(intent.taskID)?.parked?.filter((item) => item !== intent);
  savePendingContinuation(intent.taskID, { parked: rest?.length ? rest : undefined });
}

// A confirmed delivery ends the pending continuation of the task the request
// was made for, whichever task is shown now: its key is dropped, and its draft
// too while it still holds the delivered text. A request that was set aside has
// no part in the draft any more, also when the same text was typed again.
export function settleDeliveredContinuation(taskID: string, intent: ContinuationIntent) {
  if (isParked(intent)) {
    dropParkedContinuation(intent);
    return notify(intent);
  }
  const entry = pendingContinuations.get(taskID);
  if (entry?.intent !== intent) return;
  savePendingContinuation(taskID, { intent: undefined, draft: entry.draft.trim() === intent.body ? "" : entry.draft });
}

// The requests that left for an intent and have no settling answer yet. An
// intent is confirmed only while there is none: its text must not change before
// the same request has been checked, whatever an earlier reply said. Kept apart
// from the intent, which never changes.
const openRequests = new WeakMap<ContinuationIntent, Set<symbol>>();

// Call before the request leaves. Returns what closeRequest needs.
export function openRequest(intent: ContinuationIntent): symbol {
  const request = Symbol();
  openRequests.set(intent, (openRequests.get(intent) ?? new Set()).add(request));
  return request;
}
// For a refusal, which says nothing about the other requests of the intent.
export function closeRequest(intent: ContinuationIntent, request: symbol) {
  openRequests.get(intent)?.delete(request);
}
// For a final answer about the intent.
export function markSettled(intent: ContinuationIntent) {
  openRequests.set(intent, new Set());
  const entry = pendingContinuations.get(intent.taskID);
  if (entry?.intent !== intent) return;
  pendingContinuations.set(intent.taskID, { ...entry });
  notify();
}
export function isUnconfirmed(intent: ContinuationIntent | undefined): intent is ContinuationIntent {
  return intent !== undefined && openRequests.get(intent)?.size !== 0;
}
