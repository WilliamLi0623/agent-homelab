import type { ContinuationResult, CreateTaskInput, Task, TaskAttempt, TaskEvent, TaskMessage, WorkerModelProfile } from "../types";

const API_ROOT = "/ui/api";
const WORKER_MODEL_PROFILE: WorkerModelProfile = "worker";

export class ControllerError extends Error {
  readonly status: number;
  readonly errorClass: "auth" | "not-found" | "conflict" | "unavailable" | "request";

  constructor(status: number, message: string) {
    super(message);
    this.name = "ControllerError";
    this.status = status;
    this.errorClass = classifyStatus(status);
  }
}

function classifyStatus(status: number): ControllerError["errorClass"] {
  if (status === 401 || status === 403) return "auth";
  if (status === 404) return "not-found";
  if (status === 409) return "conflict";
  if (status >= 500) return "unavailable";
  return "request";
}

function safeMessage(status: number): string {
  if (status === 401 || status === 403) return "This console is not authorized.";
  if (status === 404) return "The requested task was not found.";
  if (status === 409) return "The operation conflicts with the current task state.";
  if (status >= 500) return "The Controller is temporarily unavailable.";
  return "The request could not be completed.";
}

async function requestJSONWithStatus<T>(path: string, init?: RequestInit): Promise<{ data: T; status: number }> {
  const response = await fetch(`${API_ROOT}${path}`, {
    credentials: "same-origin",
    ...init,
    headers: {
      Accept: "application/json",
      ...(init?.body ? { "Content-Type": "application/json" } : {}),
      ...init?.headers,
    },
  });
  if (!response.ok) throw new ControllerError(response.status, safeMessage(response.status));
  return { data: (await response.json()) as T, status: response.status };
}

async function requestJSON<T>(path: string, init?: RequestInit): Promise<T> {
  return (await requestJSONWithStatus<T>(path, init)).data;
}

export async function listTasks(): Promise<Task[]> {
  const response = await requestJSON<{ tasks: Task[] }>("/tasks");
  return response.tasks;
}

export async function getTask(taskID: string): Promise<Task> {
  const response = await requestJSON<{ task: Task }>(`/tasks/${encodeURIComponent(taskID)}`);
  return response.task;
}

export async function getTaskAttempts(taskID: string): Promise<TaskAttempt[]> {
  const response = await requestJSON<{ attempts: TaskAttempt[] }>(`/tasks/${encodeURIComponent(taskID)}/attempts`);
  return response.attempts;
}

export async function getTaskMessages(taskID: string): Promise<TaskMessage[]> {
  const response = await requestJSON<{ messages: TaskMessage[] }>(`/tasks/${encodeURIComponent(taskID)}/messages`);
  return response.messages;
}

export async function getTaskEvents(taskID: string, after?: string): Promise<TaskEvent[]> {
  const query = after ? `?after=${encodeURIComponent(after)}` : "";
  const response = await requestJSON<{ events: TaskEvent[] }>(`/tasks/${encodeURIComponent(taskID)}/events${query}`);
  return response.events;
}

export async function startTaskAttempt(taskID: string): Promise<{ task: Task; attempt: TaskAttempt }> {
  return requestJSON<{ task: Task; attempt: TaskAttempt }>(`/tasks/${encodeURIComponent(taskID)}/attempts`, {
    method: "POST",
    body: JSON.stringify({ model_profile: WORKER_MODEL_PROFILE }),
  });
}

export async function continueTask(taskID: string, attemptID: string, body: string, idempotencyKey: string): Promise<ContinuationResult> {
  return requestJSON<ContinuationResult>(`/tasks/${encodeURIComponent(taskID)}/turns`, {
    method: "POST",
    body: JSON.stringify({ attempt_id: attemptID, body, idempotency_key: idempotencyKey }),
  });
}

export interface CancellationIdentity {
  id: string;
  task_id: string;
  attempt_id?: string;
  outcome: "CANCELLED";
  state: "REQUESTED" | "SUBMITTING" | "UNKNOWN" | "QUIESCENT" | "SETTLED";
  cleanup_state: "PENDING" | "UNKNOWN" | "DONE";
}
export interface CancellationResult { task: Task; cancellation: CancellationIdentity; pending: boolean }
export interface CancellationIntent { readonly taskID: string; readonly expectedAttemptID?: string; readonly idempotencyKey: string }

type CancellationStorage = Pick<Storage, "getItem" | "setItem">;
const cancellationKeys = new Map<string, string>();
function cancellationStorage(): CancellationStorage | undefined {
  try { return globalThis.sessionStorage; } catch { return undefined; }
}
function cancellationStorageKey(taskID: string, attemptID?: string): string {
  return `homelab.cancel.v1:${encodeURIComponent(taskID)}:${attemptID ? encodeURIComponent(attemptID) : "cold"}`;
}
function rememberCancellationKey(taskID: string, attemptID: string | undefined, value: string, storage = cancellationStorage()) {
  const key = cancellationStorageKey(taskID, attemptID);
  cancellationKeys.set(key, value);
  try { storage?.setItem(key, value); } catch { /* The in-memory identity still survives component remounts. */ }
}

// An exact request keeps its identity across network retries, component changes
// and, when session storage is available, page reloads. A new attempt gets a new
// identity; an old key is never rebound to the new attempt.
export function cancellationIntentFor(taskID: string, expectedAttemptID?: string, storage = cancellationStorage()): CancellationIntent {
  const key = cancellationStorageKey(taskID, expectedAttemptID);
  let saved: string | null | undefined;
  try { saved = storage?.getItem(key); } catch { /* Use the in-memory fallback. */ }
  saved ||= cancellationKeys.get(key);
  if (!saved || !/^[A-Za-z0-9._-]{1,128}$/.test(saved)) {
    saved = `ui-cancel-${Date.now()}-${Math.random().toString(16).slice(2)}`;
  }
  rememberCancellationKey(taskID, expectedAttemptID, saved, storage);
  return Object.freeze({ taskID, expectedAttemptID, idempotencyKey: saved });
}

export async function cancelTask(taskID: string, expectedAttemptID?: string, idempotencyKey?: string): Promise<CancellationResult> {
  const { data, status } = await requestJSONWithStatus<{ task: Task; cancellation: CancellationIdentity }>(`/tasks/${encodeURIComponent(taskID)}/cancellations`, {
    method: "POST",
    body: JSON.stringify({ expected_attempt_id: expectedAttemptID, idempotency_key: idempotencyKey }),
  });
  const c = data.cancellation;
  const pendingStates = new Set(["REQUESTED", "SUBMITTING", "UNKNOWN", "QUIESCENT"]);
  if (!data.task || data.task.id !== taskID || !c || typeof c.id !== "string" || !c.id || c.task_id !== taskID || c.outcome !== "CANCELLED" ||
      (expectedAttemptID !== undefined && c.attempt_id !== expectedAttemptID) ||
      !["PENDING", "UNKNOWN", "DONE"].includes(c.cleanup_state) ||
      !((status === 200 && c.state === "SETTLED") || (status === 202 && pendingStates.has(c.state)))) {
    throw new ControllerError(502, "The Controller returned an unverified cancellation response.");
  }
  // A cold request may race the creation of the first attempt. Retain the same
  // key once the Controller tells us the precise attempt it accepted.
  if (idempotencyKey && expectedAttemptID === undefined && c.attempt_id) rememberCancellationKey(taskID, c.attempt_id, idempotencyKey);
  return { ...data, pending: status === 202 };
}

export async function retryTask(taskID: string): Promise<{ task: Task; attempt: TaskAttempt }> {
  return requestJSON<{ task: Task; attempt: TaskAttempt }>(`/tasks/${encodeURIComponent(taskID)}/retry`, {
    method: "POST",
    body: JSON.stringify({ model_profile: WORKER_MODEL_PROFILE }),
  });
}

export async function createTask(input: CreateTaskInput): Promise<Task> {
  const response = await requestJSON<{ task: Task }>("/tasks", {
    method: "POST",
    body: JSON.stringify({ ...input, model_profile: WORKER_MODEL_PROFILE }),
  });
  return response.task;
}
