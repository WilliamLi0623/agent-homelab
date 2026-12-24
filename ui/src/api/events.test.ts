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

  it("reports a terminal event but ends only when the connection then closes, without reconnecting", () => {
    vi.useFakeTimers();
    for (const type of ["task.succeeded", "task.SUCCEEDED", "task.FAILED", "attempt.COMPLETED"]) {
      const source = new FakeSource("/ui/api/tasks/task-1/events/stream");
      const factory = vi.fn(() => source);
      const terminal = vi.fn();
      const statuses: StreamStatus[] = [];
      subscribeToTaskEvents("task-1", { onEvent: vi.fn(), onTerminal: terminal, onStatus: (s) => statuses.push(s) }, factory);

      source.emit(type, JSON.stringify({ id: `event-${type}`, type, created_at: "now" }));
      expect(terminal).toHaveBeenCalledOnce();
      expect(source.closed).toBe(false);
      expect(statuses).toEqual(["connecting"]);

      source.onerror?.();
      vi.advanceTimersByTime(10_000);
      expect(source.closed).toBe(true);
      expect(factory).toHaveBeenCalledTimes(1);
      expect(statuses).toEqual(["connecting", "ended"]);
    }
  });

  it("keeps listening past a terminal event of an earlier attempt and reconnects when the task went on", () => {
    vi.useFakeTimers();
    const first = new FakeSource("first");
    const second = new FakeSource("second");
    const factory = vi.fn((_url: string) => second).mockImplementationOnce(() => first);
    const seen: string[] = [];
    const statuses: StreamStatus[] = [];
    subscribeToTaskEvents("task-1", { onEvent: (event) => seen.push(event.type), onStatus: (s) => statuses.push(s) }, factory);

    for (const [id, type] of [["e1", "task.failed"], ["e2", "task.retry_requested"], ["e3", "attempt.RUNNING"]]) {
      first.emit(type, JSON.stringify({ id, type, created_at: "now" }));
    }
    expect(seen).toEqual(["task.failed", "task.retry_requested", "attempt.RUNNING"]);
    first.onerror?.();
    vi.advanceTimersByTime(250);
    expect(factory).toHaveBeenLastCalledWith("/ui/api/tasks/task-1/events/stream?after=e3");
    expect(statuses).toEqual(["connecting", "reconnecting", "connecting"]);
  });

  it("starts from the given cursor", () => {
    const factory = vi.fn((url: string) => new FakeSource(url));
    subscribeToTaskEvents("task-1", { onEvent: vi.fn() }, factory, "event 7").close();
    expect(factory).toHaveBeenCalledWith("/ui/api/tasks/task-1/events/stream?after=event%207");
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

  it("resets the reconnect delay after a connection that lasted and tracks stream status transitions", () => {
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
    vi.advanceTimersByTime(5_000);
    second.onerror?.();
    // Back to 250 ms, because the second connection lasted.
    vi.advanceTimersByTime(250);
    expect(factory).toHaveBeenCalledTimes(3);
    expect(statuses).toEqual(["connecting", "live", "reconnecting", "connecting", "live", "reconnecting", "connecting"]);
  });

  it("backs off when every connection opens and is closed at once without an event", () => {
    vi.useFakeTimers();
    const factory = vi.fn((url: string) => new FakeSource(url));
    subscribeToTaskEvents("task-1", { onEvent: vi.fn() }, factory);
    for (const delay of [250, 500, 1_000, 2_000, 4_000, 5_000, 5_000]) {
      const count = factory.mock.calls.length;
      const source = factory.mock.results[count - 1].value as FakeSource;
      source.onopen?.();
      source.onerror?.();
      vi.advanceTimersByTime(delay - 1);
      expect(factory).toHaveBeenCalledTimes(count);
      vi.advanceTimersByTime(1);
      expect(factory).toHaveBeenCalledTimes(count + 1);
    }
  });

  it("ends without reconnecting when the connection closes after a legacy closure", () => {
    vi.useFakeTimers();
    const source = new FakeSource("stream");
    const factory = vi.fn(() => source);
    subscribeToTaskEvents("task-1", { onEvent: vi.fn() }, factory);
    source.emit("task.legacy_closed", JSON.stringify({ id: "e1", type: "task.legacy_closed", created_at: "now" }));
    source.onerror?.();
    vi.advanceTimersByTime(10_000);
    expect(factory).toHaveBeenCalledTimes(1);
  });
});
