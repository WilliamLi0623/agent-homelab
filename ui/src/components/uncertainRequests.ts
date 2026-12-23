// What this page must remember about requests whose outcome it does not know:
// a retry or start without a reply (those requests carry no idempotency key),
// and a cancellation that is not settled. Kept in session storage, so the hold
// survives a reload; ids, numbers and times only.
import type { CancellationIdentity } from "../api/controller";
import type { Message } from "../i18n/types";
import type { TaskAttempt } from "../types";
import { isUncertain, type UIErrorLike } from "../ui/errors";
import type { NoticeTone } from "../ui/Notice";
import { safeSession } from "../ui/storage";

export interface OpenRequest { kind: "retry" | "start"; knownAttemptIDs: string[]; failedAt: number }
export interface CancelRecord { attemptID?: string; attemptNumber?: number; state: "sent" | "pending"; at: number }

// One request may run 25 s behind the console, so only a read that starts this
// long after the failure proves that no attempt was created.
export const READ_BACK_MS = 30_000;

// The result of an action, shown directly above its button.
export interface ActionResult {
  tone: NoticeTone;
  title?: Message;
  message: Message;
  code?: string;
  // Errors and uncertain results take the focus; the rest is announced.
  focus?: boolean;
  // The refusal is about the text itself.
  field?: boolean;
}

// Used only for what session storage refused.
const memory = new Map<string, string>();

function read(key: string): unknown {
  const raw = memory.get(key) ?? safeSession.get(key);
  if (raw === undefined) return undefined;
  try { return JSON.parse(raw) as unknown; } catch { return undefined; }
}

function write(key: string, value: unknown) {
  const raw = JSON.stringify(value);
  safeSession.set(key, raw);
  if (safeSession.get(key) === raw) memory.delete(key);
  else memory.set(key, raw);
}

function clear(key: string) {
  memory.delete(key);
  safeSession.remove(key);
}

const openKey = (taskID: string) => `homelab.open-request.v1:${encodeURIComponent(taskID)}`;
const cancelKey = (taskID: string) => `homelab.cancel-state.v1:${encodeURIComponent(taskID)}`;
const optional = (value: unknown, type: "string" | "number") => value === undefined || typeof value === type;

export function readOpenRequest(taskID: string): OpenRequest | undefined {
  const value = read(openKey(taskID)) as Partial<OpenRequest> | null | undefined;
  if (!value || (value.kind !== "retry" && value.kind !== "start") || typeof value.failedAt !== "number") return undefined;
  if (!Array.isArray(value.knownAttemptIDs) || !value.knownAttemptIDs.every((id) => typeof id === "string")) return undefined;
  return value as OpenRequest;
}
export function writeOpenRequest(taskID: string, request: OpenRequest) { write(openKey(taskID), request); }
export function clearOpenRequest(taskID: string) { clear(openKey(taskID)); }

export function readCancelRecord(taskID: string): CancelRecord | undefined {
  const value = read(cancelKey(taskID)) as Partial<CancelRecord> | null | undefined;
  if (!value || (value.state !== "sent" && value.state !== "pending") || typeof value.at !== "number") return undefined;
  if (!optional(value.attemptID, "string") || !optional(value.attemptNumber, "number")) return undefined;
  return value as CancelRecord;
}
export function writeCancelRecord(taskID: string, record: CancelRecord) { write(cancelKey(taskID), record); }
export function clearCancelRecord(taskID: string) { clear(cancelKey(taskID)); }

// Decides a lost retry or start from an attempt list read afterwards.
// `retryable` says that the task could still take such a request.
export function readBack(request: OpenRequest, attempts: readonly TaskAttempt[], readStartedAt: number, retryable: boolean):
  { kind: "found"; number: number } | { kind: "absent" } | { kind: "wait" } {
  const created = attempts.filter((attempt) => !request.knownAttemptIDs.includes(attempt.id));
  if (created.length > 0) return { kind: "found", number: Math.max(...created.map((attempt) => attempt.number)) };
  return retryable && readStartedAt >= request.failedAt + READ_BACK_MS ? { kind: "absent" } : { kind: "wait" };
}

// A refusal of the console or its mode says nothing about an earlier request
// that is still unconfirmed; only an answer to the request itself does. Nor
// does 429: the Controller's rate limiter answers before the request is read.
const NOT_ABOUT_THE_REQUEST = new Set(["auth", "access-session", "upstream-auth", "intake-paused", "read-only"]);
export function settlesRequest(error: UIErrorLike, wasUnconfirmed: boolean): boolean {
  return !isUncertain(error) && !(wasUnconfirmed && (error.status === 429 || NOT_ABOUT_THE_REQUEST.has(error.errorClass)));
}

// Names the attempt the cancellation was made for instead of claiming the
// current task stopped. Returned as a message so the view translates it. The
// raw id stands in when the attempt is not loaded.
export function formatCancellationNotice(
  cancellation: Pick<CancellationIdentity, "attempt_id" | "cleanup_state"> & Partial<CancellationIdentity>,
  pending: boolean,
  attempts: readonly Pick<TaskAttempt, "id" | "number">[] = [],
): Message {
  const outcome = pending ? "pending" : cancellation.cleanup_state === "DONE" ? "cleaned" : "cleanupPending";
  if (!cancellation.attempt_id) return { key: `cancel.cold.${outcome}` };
  const attempt = attempts.find((item) => item.id === cancellation.attempt_id);
  return { key: `cancel.attempt.${outcome}`, params: { id: attempt?.number ?? cancellation.attempt_id } };
}
