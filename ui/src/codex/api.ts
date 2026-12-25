import type { MessageKey } from "../i18n/types";
import type { ApprovalRequest, RoutingStatus, SessionHistory, SessionNotice, SessionSummary } from "./types";

// The error carries a message key that the view translates; `message` is the
// key too. No upstream body text is ever kept.
export class SessionUIError extends Error {
  readonly messageKey: MessageKey;
  constructor(readonly status: number, reason?: string) {
    const key = safeMessage(status, reason);
    super(key);
    this.name = "SessionUIError";
    this.messageKey = key;
  }
}

export interface CreatedSession {
  session: SessionSummary;
  turn_id: string;
}

export interface EventSourceLike {
  addEventListener(type: string, listener: (event: MessageEvent<string>) => void): void;
  close(): void;
  onerror: ((event: Event) => void) | null;
  onopen: ((event: Event) => void) | null;
  // 2 (closed): the browser has given up and will not reconnect.
  readyState?: number;
}

export type SessionConnection = "connecting" | "connected" | "reconnecting" | "disconnected";

export interface SessionSubscription {
  // Tries again now instead of at the announced time.
  reconnect(): void;
  close(): void;
}

// The only refusal of a new session that names one field.
const INVALID_CWD = "working directory must be an existing local directory";

export function safeMessage(status: number, reason?: string): MessageKey {
  if (status === 503 && reason === "intake_paused") return "error.intakePaused";
  if (status === 400 && reason === INVALID_CWD) return "error.session.invalidCwd";
  if (status === 413) return "error.tooLarge";
  if (status === 401 || status === 403) return "error.session.auth";
  if (status === 404) return "error.session.notFound";
  if (status === 409) return "error.session.conflict";
  if (status >= 500) return "error.session.unavailable";
  return "error.request";
}

async function errorReason(response: Response): Promise<string | undefined> {
  try {
    const body = (await response.json()) as unknown;
    if (typeof body === "object" && body !== null && typeof (body as { error?: unknown }).error === "string") return (body as { error: string }).error;
  } catch {
    // Unreadable bodies carry no reason.
  }
  return undefined;
}

async function requestJSON<T>(path: string, init?: RequestInit): Promise<T> {
  let response: Response;
  try {
    response = await fetch(path, {
      credentials: "same-origin",
      ...init,
      headers: {
        Accept: "application/json",
        ...(init?.body ? { "Content-Type": "application/json" } : {}),
        ...init?.headers,
      },
    });
  } catch {
    throw new SessionUIError(503);
  }
  if (!response.ok) throw new SessionUIError(response.status, await errorReason(response));
  if (response.status === 204) return undefined as T;
  try {
    return await response.json() as T;
  } catch {
    throw new SessionUIError(502);
  }
}

export async function getRoutingStatus(): Promise<RoutingStatus> {
  return requestJSON<RoutingStatus>("/api/status");
}

export async function listSessions(): Promise<SessionSummary[]> {
  const result = await requestJSON<{ sessions: SessionSummary[] }>("/api/sessions");
  if (!Array.isArray(result?.sessions)) throw new SessionUIError(502);
  return result.sessions;
}

export async function getSessionHistory(threadID: string): Promise<SessionHistory> {
  const result = await requestJSON<SessionHistory>(`/api/sessions/${encodeURIComponent(threadID)}/history`);
  if (!Array.isArray(result?.messages)) throw new SessionUIError(502);
  return result;
}

export function createSession(cwd: string, prompt: string): Promise<CreatedSession> {
  return requestJSON<CreatedSession>("/api/sessions", {
    method: "POST",
    body: JSON.stringify({ cwd, prompt }),
  });
}

export function sendTurn(threadID: string, text: string): Promise<{ turn_id: string }> {
  return requestJSON<{ turn_id: string }>(`/api/sessions/${encodeURIComponent(threadID)}/turns`, {
    method: "POST",
    body: JSON.stringify({ text }),
  });
}

export function interruptTurn(threadID: string, turnID: string): Promise<void> {
  return requestJSON<void>(`/api/sessions/${encodeURIComponent(threadID)}/interrupt`, {
    method: "POST",
    body: JSON.stringify({ turn_id: turnID }),
  });
}

export function approveAction(threadID: string, id: string, decision: string): Promise<void> {
  if (!["accept", "decline", "cancel"].includes(decision)) {
    return Promise.reject(new SessionUIError(400));
  }
  return requestJSON<void>("/api/approvals", {
    method: "POST",
    body: JSON.stringify({ thread_id: threadID, id, decision }),
  });
}

const maxEventBytes = 48 * 1024;
const maxDeltaBytes = 32 * 1024;

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

// The server has already rejected an unsupported request. It offers no
// decision then, and is still reported.
function safeApproval(value: unknown, supported: boolean): ApprovalRequest | undefined {
  if (!isRecord(value) || typeof value.id !== "string" || typeof value.method !== "string" || typeof value.threadId !== "string" || typeof value.turnId !== "string" || typeof value.itemId !== "string") return undefined;
  const offered: unknown[] = Array.isArray(value.decisions) ? value.decisions : [];
  const decisions = offered.filter((item): item is string => typeof item === "string" && ["accept", "decline", "cancel"].includes(item));
  if (supported && !decisions.length) return undefined;
  return {
    id: value.id,
    method: value.method,
    threadId: value.threadId,
    turnId: value.turnId,
    itemId: value.itemId,
    ...(typeof value.kind === "string" ? { kind: value.kind.slice(0, 256) } : {}),
    ...(typeof value.command === "string" ? { command: value.command.slice(0, 16 * 1024) } : {}),
    ...(typeof value.cwd === "string" ? { cwd: value.cwd.slice(0, 4 * 1024) } : {}),
    ...(typeof value.reason === "string" ? { reason: value.reason.slice(0, 4 * 1024) } : {}),
    decisions,
  };
}

function parseNotice(data: string, threadID: string): SessionNotice | undefined {
  if (new TextEncoder().encode(data).byteLength > maxEventBytes) return undefined;
  let value: unknown;
  try {
    value = JSON.parse(data) as unknown;
  } catch {
    return undefined;
  }
  if (!isRecord(value) || typeof value.type !== "string") return undefined;
  if (value.type === "assistant_delta" && value.thread_id === threadID && typeof value.turn_id === "string" && typeof value.item_id === "string" && typeof value.delta === "string" && new TextEncoder().encode(value.delta).byteLength <= maxDeltaBytes) {
    return { type: "assistant_delta", thread_id: threadID, turn_id: value.turn_id, item_id: value.item_id, delta: value.delta };
  }
  if ((value.type === "turn/started" || value.type === "turn/completed") && value.thread_id === threadID && typeof value.turn_id === "string") {
    return { type: value.type, thread_id: threadID, turn_id: value.turn_id, status: typeof value.status === "string" ? value.status.slice(0, 128) : "", ...(value.replayed === true ? { replayed: true as const } : {}) };
  }
  if (value.type === "approval" && value.thread_id === threadID) {
    const approval = safeApproval(value.approval, value.supported === true);
    if (!approval || approval.threadId !== threadID) return undefined;
    return { type: "approval", thread_id: threadID, turn_id: typeof value.turn_id === "string" ? value.turn_id : approval.turnId, approval, supported: value.supported === true, ...(typeof value.error === "string" ? { error: value.error.slice(0, 512) } : {}) };
  }
  if (value.type === "stream_error" && typeof value.message === "string") {
    return { type: "stream_error", message: value.message.slice(0, 512) };
  }
  return undefined;
}

const RETRY_DELAYS_MS = [2_000, 4_000, 8_000, 16_000, 30_000];
const CLOSED = 2;

// Follows one thread. A dropped connection is the browser's to restore; when
// the browser has given up (another tab holds the only stream, or the service
// is gone) this opens a new source after a growing delay. Only this GET is
// ever repeated.
export function subscribeToSession(
  threadID: string,
  onNotice: (notice: SessionNotice) => void,
  factory: (url: string) => EventSourceLike = (url) => new EventSource(url),
  onConnection?: (state: SessionConnection, retryAt?: number) => void,
): SessionSubscription {
  let source: EventSourceLike | undefined;
  let timer: ReturnType<typeof setTimeout> | undefined;
  let failures = 0;
  let closed = false;

  function open() {
    const current = factory(`/api/sessions/${encodeURIComponent(threadID)}/events`);
    source = current;
    const stale = () => closed || source !== current;
    current.onopen = () => {
      if (stale()) return;
      failures = 0;
      onConnection?.("connected");
    };
    current.onerror = () => {
      if (stale()) return;
      if (current.readyState !== CLOSED) {
        onConnection?.("reconnecting");
        return;
      }
      current.close();
      source = undefined;
      const delay = RETRY_DELAYS_MS[Math.min(failures, RETRY_DELAYS_MS.length - 1)];
      failures += 1;
      timer = setTimeout(open, delay);
      onConnection?.("disconnected", Date.now() + delay);
    };
    current.addEventListener("message", (event) => {
      if (stale() || event.data.length > maxEventBytes) return;
      const notice = parseNotice(event.data, threadID);
      if (notice) onNotice(notice);
    });
  }

  onConnection?.("connecting");
  open();
  return {
    reconnect() {
      if (closed) return;
      clearTimeout(timer);
      source?.close();
      onConnection?.("connecting");
      open();
    },
    close() {
      closed = true;
      clearTimeout(timer);
      source?.close();
    },
  };
}
