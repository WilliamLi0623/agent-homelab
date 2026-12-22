// Drafts and unconfirmed continuations of the task view, in memory only.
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
export function settleDeliveredContinuation(taskID: string, intent: ContinuationIntent) {
  const entry = pendingContinuations.get(taskID);
  if (!entry) return;
  savePendingContinuation(taskID, {
    intent: entry.intent === intent ? undefined : entry.intent,
    draft: entry.draft.trim() === intent.body ? "" : entry.draft,
  });
}

// Intents the Controller answered (accepted, delivered or refused). Every other
// intent in the store is unconfirmed: its text must not change before the same
// request has been checked. Kept apart so the store entry stays as it is.
const answered = new WeakSet<ContinuationIntent>();
export function markAnswered(intent: ContinuationIntent) { answered.add(intent); }
export function isUnconfirmed(intent: ContinuationIntent | undefined): intent is ContinuationIntent {
  return intent !== undefined && !answered.has(intent);
}
