import { afterEach, describe, expect, it, vi } from "vitest";
import { stateCodes } from "../components/labels";
import { knownEventNames, subscribeToTaskEvents, type EventSourceLike, type StreamStatus } from "./events";

class FakeSource implements EventSourceLike {
  readonly url: string;
  readonly listeners = new Map<string, ((event: { data: string; lastEventId?: string }) => void)[]>();
  onopen: (() => void) | null = null;
  onerror: (() => void) | null = null;
  closed = false;

  constructor(url: string) {
    this.url = url;
  }

  addEventListener(type: string, listener: (event: { data: string; lastEventId?: string }) => void) {
    this.listeners.set(type, [...(this.listeners.get(type) ?? []), listener]);
  }

  close() {
    this.closed = true;
  }

  emit(type: string, data: string, lastEventId?: string) {
    for (const listener of this.listeners.get(type) ?? []) listener({ data, lastEventId });
  }
}

afterEach(() => vi.useRealTimers());

describe("task event subscription", () => {
  it("registers listeners for every task and attempt state code plus lowercase lifecycle events", () => {
    for (const code of stateCodes("task")) {
      expect(knownEventNames).toContain(`task.${code}`);
    }
    for (const code of stateCodes("attempt")) {
      expect(knownEventNames).toContain(`attempt.${code}`);
    }
    for (const lower of [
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
    ]) {
      expect(knownEventNames).toContain(lower);
    }
  });

  it("resumes from the last cursor and suppresses duplicate events", () => {
    const source = new FakeSource("/ui/api/tasks/task-1/events/stream");
    const factory = vi.fn(() => source);
    const events: string[] = [];
    const subscription = subscribeToTaskEvents("task-1", { onEvent: (event) => events.push(event.id) }, factory);

    source.emit("task.RUNNING", JSON.stringify({ id: "event-1", type: "task.RUNNING", created_at: "now" }));
    source.emit("message", JSON.stringify({ id: "event-1", type: "task.RUNNING", created_at: "now" }));
    subscription.close();
    expect(events).toEqual(["event-1"]);
    expect(source.closed).toBe(true);
  });

  it("closes and reports ended status after lowercase or uppercase terminal events", () => {
    for (const type of ["task.succeeded", "task.SUCCEEDED", "task.FAILED", "attempt.COMPLETED"]) {
      const source = new FakeSource("/ui/api/tasks/task-1/events/stream");
      const terminal = vi.fn();
      const statuses: StreamStatus[] = [];
      subscribeToTaskEvents("task-1", { onEvent: vi.fn(), onTerminal: terminal, onStatus: (s) => statuses.push(s) }, () => source);

      source.emit(type, JSON.stringify({ id: `event-${type}`, type, created_at: "now" }));
      expect(terminal).toHaveBeenCalledOnce();
      expect(source.closed).toBe(true);
      expect(statuses).toEqual(["connecting", "ended"]);
    }
  });

  it("stops reconnecting and reports failed status on controller.error", () => {
    vi.useFakeTimers();
    const source = new FakeSource("/ui/api/tasks/task-1/events/stream");
    const factory = vi.fn(() => source);
    const statuses: StreamStatus[] = [];
    subscribeToTaskEvents("task-1", { onEvent: vi.fn(), onStatus: (s) => statuses.push(s) }, factory);

    source.emit("controller.error", JSON.stringify({ id: "", type: "controller.error", created_at: "now" }));
    vi.advanceTimersByTime(10_000);
    expect(source.closed).toBe(true);
    expect(factory).toHaveBeenCalledTimes(1);
    expect(statuses).toEqual(["connecting", "failed"]);
  });

  it("resets reconnect delay on open and tracks stream status transitions", () => {
    vi.useFakeTimers();
    const first = new FakeSource("/ui/api/tasks/task-1/events/stream");
    const second = new FakeSource("/ui/api/tasks/task-1/events/stream?after=event-1");
    const third = new FakeSource("/ui/api/tasks/task-1/events/stream?after=event-1");
    const factory = vi.fn().mockReturnValueOnce(first).mockReturnValueOnce(second).mockReturnValueOnce(third);
    const statuses: StreamStatus[] = [];
    subscribeToTaskEvents("task-1", { onEvent: vi.fn(), onStatus: (s) => statuses.push(s) }, factory);

    first.onopen?.();
    first.emit("attempt.STARTING", JSON.stringify({ id: "event-1", type: "attempt.STARTING", created_at: "now" }));
    first.onerror?.();
    vi.advanceTimersByTime(250);
    expect(factory).toHaveBeenCalledTimes(2);
    expect(second.url).toBe("/ui/api/tasks/task-1/events/stream?after=event-1");

    second.onopen?.();
    second.onerror?.();
    // Backoff reset to 250ms because second opened cleanly.
    vi.advanceTimersByTime(250);
    expect(factory).toHaveBeenCalledTimes(3);
    expect(statuses).toEqual(["connecting", "live", "reconnecting", "connecting", "live", "reconnecting", "connecting"]);
  });
});
