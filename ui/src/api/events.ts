import { stateCodes } from "../components/labels";
import type { TaskEvent } from "../types";

type EventPayload = { data: string; lastEventId?: string };
type EventListener = (event: EventPayload) => void;

export type StreamStatus = "connecting" | "live" | "reconnecting" | "ended" | "failed";

export interface EventSourceLike {
  onopen?: (() => void) | null;
  onerror: (() => void) | null;
  close(): void;
  addEventListener(type: string, listener: EventListener): void;
}

export interface TaskEventSubscription {
  close(): void;
}

export interface TaskEventHandlers {
  onEvent(event: TaskEvent): void;
  onTerminal?(event: TaskEvent): void;
  onError?(error: Error): void;
  onStatus?(status: StreamStatus): void;
}

// A fixed code, translated by the view; no sentence is built here.
export const MALFORMED_EVENT = "malformed_event";

export type EventSourceFactory = (url: string) => EventSourceLike;

const terminalEvents = new Set([
  "task.succeeded",
  "task.failed",
  "task.blocked",
  "task.cancelled",
  "task.SUCCEEDED",
  "task.FAILED",
  "task.BLOCKED",
  "task.CANCELLED",
  "attempt.COMPLETED",
  "attempt.PROVIDER_FAILED",
  "attempt.EXECUTION_FAILED",
  "attempt.VALIDATION_FAILED",
  "attempt.CANCELLED",
]);

const lowercaseEvents = [
  "task.received",
  "task.message_received",
  "task.continuation_requested",
  "task.retry_requested",
  "task.succeeded",
  "task.failed",
  "task.blocked",
  "task.cancelled",
  "task.legacy_closed",
  "attempt.created",
  "attempt.completed",
  "attempt.execution_failed",
  "attempt.reconciled",
  "controller.error",
];

export const knownEventNames: readonly string[] = Array.from(
  new Set([
    ...stateCodes("task").map((code) => `task.${code}`),
    ...stateCodes("attempt").map((code) => `attempt.${code}`),
    ...lowercaseEvents,
  ]),
);

export function subscribeToTaskEvents(taskID: string, handlers: TaskEventHandlers, factory: EventSourceFactory = (url) => new EventSource(url) as unknown as EventSourceLike): TaskEventSubscription {
  let cursor = "";
  let closed = false;
  let reconnectTimer: ReturnType<typeof setTimeout> | undefined;
  let reconnectDelay = 250;
  let source: EventSourceLike | undefined;

  function handle(raw: EventPayload) {
    if (closed || !raw.data) return;
    let event: TaskEvent;
    try {
      event = JSON.parse(raw.data) as TaskEvent;
    } catch {
      handlers.onError?.(new Error(MALFORMED_EVENT));
      return;
    }
    if (event.type === "controller.error") {
      handlers.onStatus?.("failed");
      close();
      return;
    }
    const nextID = event.id || raw.lastEventId || "";
    if (nextID && nextID === cursor) return;
    if (nextID) cursor = nextID;
    handlers.onEvent(event);
    if (terminalEvents.has(event.type)) {
      handlers.onTerminal?.(event);
      handlers.onStatus?.("ended");
      close();
    }
  }

  function handleControllerError() {
    if (closed) return;
    handlers.onStatus?.("failed");
    close();
  }

  function connect() {
    if (closed) return;
    handlers.onStatus?.("connecting");
    const suffix = cursor ? `?after=${encodeURIComponent(cursor)}` : "";
    source = factory(`/ui/api/tasks/${encodeURIComponent(taskID)}/events/stream${suffix}`);
    source.onopen = () => {
      if (closed) return;
      reconnectDelay = 250;
      handlers.onStatus?.("live");
    };
    source.onerror = () => {
      if (closed) return;
      source?.close();
      handlers.onStatus?.("reconnecting");
      reconnectTimer = setTimeout(() => {
        reconnectTimer = undefined;
        reconnectDelay = Math.min(reconnectDelay * 2, 5000);
        connect();
      }, reconnectDelay);
    };
    source.addEventListener("message", handle);
    for (const eventName of knownEventNames) {
      if (eventName === "controller.error") {
        source.addEventListener(eventName, handleControllerError);
      } else {
        source.addEventListener(eventName, handle);
      }
    }
  }

  function close() {
    closed = true;
    if (reconnectTimer !== undefined) {
      clearTimeout(reconnectTimer);
      reconnectTimer = undefined;
    }
    source?.close();
  }

  connect();
  return { close };
}
