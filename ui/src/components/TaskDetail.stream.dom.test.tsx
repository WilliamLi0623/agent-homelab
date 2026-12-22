// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import TaskDetail, { resetPendingContinuations } from "./TaskDetail";
import { FakeEventSource, installBrowserFakes, type FetchQueue } from "../test/harness";

let queue: FetchQueue;

beforeEach(() => {
  vi.useFakeTimers();
  queue = installBrowserFakes();
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  resetPendingContinuations();
});

const base = { id: "task-s", repository: "owner/repo", base_ref: "main", objective: "Streamed task", execution_class: "worker" };
const path = `/ui/api/tasks/${base.id}`;
const event = (id: string, type: string) => ({ id, type, created_at: "2026-12-07T00:00:00Z" });
const attempt = (number: number, state: string) => ({ id: `attempt-${number}`, number, model_profile: "worker", state });
const failedHistory = [event("e1", "task.received"), event("e2", "task.failed")];
const sources = () => FakeEventSource.instances;
const badge = () => document.querySelector(".conn-state")!.className;

async function flush() {
  await act(async () => {
    for (let i = 0; i < 8; i++) await Promise.resolve();
  });
}

async function advance(ms: number) {
  act(() => { vi.advanceTimersByTime(ms); });
  await flush();
}

async function replyDetail(state: string, attempts: unknown[], events: unknown[]) {
  queue.reply("GET", path, { task: { ...base, state } });
  queue.reply("GET", `${path}/attempts`, { attempts });
  queue.reply("GET", `${path}/messages`, { messages: [] });
  queue.reply("GET", `${path}/events`, { events });
  await flush();
}

async function show(state: string, attempts: unknown[], events: unknown[]) {
  render(<TaskDetail taskID={base.id} onTaskChanged={() => undefined} />);
  await flush();
  await replyDetail(state, attempts, events);
}

describe("live stream of a retried task", () => {
  it("resumes after the loaded history of a running retried task instead of replaying it", async () => {
    await show("RUNNING", [attempt(2, "RUNNING")], [...failedHistory, event("e3", "task.retry_requested")]);
    expect(sources().map((source) => source.url)).toEqual([`${path}/events/stream?after=e3`]);
    expect(badge()).not.toContain("ended");
  });

  it("subscribes after a confirmed retry, keeps the notice, and closes once a refresh shows a terminal task", async () => {
    await show("FAILED", [attempt(1, "EXECUTION_FAILED")], failedHistory);
    expect(sources()).toHaveLength(0);
    expect(badge()).toContain("ended");

    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    await flush();
    queue.reply("POST", `${path}/retry`, { task: { ...base, state: "PLANNED" } }, 201);
    await flush();
    const retried = [...failedHistory, event("e3", "task.retry_requested")];
    await replyDetail("PLANNED", [attempt(1, "EXECUTION_FAILED")], retried);
    expect(sources().map((source) => source.url)).toEqual([`${path}/events/stream?after=e2`]);
    expect(screen.getByRole("status").textContent).toContain("etry");

    act(() => sources()[0].emit("attempt.RUNNING", event("e4", "attempt.RUNNING")));
    expect(screen.getByText("attempt.RUNNING")).toBeTruthy();
    await advance(300);
    await replyDetail("RUNNING", [attempt(2, "RUNNING")], [...retried, event("e4", "attempt.RUNNING")]);
    expect(sources()).toHaveLength(1);
    expect(screen.getByRole("status").textContent).toContain("etry");

    act(() => sources()[0].emit("task.FAILED", event("e5", "task.FAILED")));
    expect(sources()[0].closed).toBe(false);
    await advance(300);
    await replyDetail("FAILED", [attempt(2, "EXECUTION_FAILED")], [...retried, event("e4", "attempt.RUNNING"), event("e5", "task.FAILED")]);
    expect(sources()[0].closed).toBe(true);
    expect(badge()).toContain("ended");
    await advance(60_000);
    expect(sources()).toHaveLength(1);
    expect(queue.pending("GET", path)).toHaveLength(0);
  });

  it("still subscribes when the refresh after a confirmed retry fails", async () => {
    await show("FAILED", [attempt(1, "EXECUTION_FAILED")], failedHistory);
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    await flush();
    queue.reply("POST", `${path}/retry`, { task: { ...base, state: "PLANNED" } }, 201);
    await flush();
    queue.take("GET", path).reject(new TypeError("offline"));
    await flush();
    expect(sources()).toHaveLength(1);
    expect(sources()[0].closed).toBe(false);
  });

  it("does not subscribe when the retry is rejected", async () => {
    await show("FAILED", [attempt(1, "EXECUTION_FAILED")], failedHistory);
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    await flush();
    queue.reply("POST", `${path}/retry`, { error: "conflict" }, 409);
    await flush();
    expect(sources()).toHaveLength(0);
  });

  it("restarts a failed stream after a confirmed attempt start", async () => {
    await show("RECEIVED", [], [event("e1", "task.received")]);
    act(() => sources()[0].emit("controller.error", event("", "controller.error")));
    expect(badge()).toContain("failed");
    fireEvent.click(screen.getByRole("button", { name: "Start attempt" }));
    await flush();
    queue.reply("POST", `${path}/attempts`, { task: { ...base, state: "QUEUED" }, attempt: attempt(1, "CREATED") }, 201);
    await flush();
    expect(sources()).toHaveLength(2);
    expect(sources()[1].url).toBe(`${path}/events/stream?after=e1`);
    expect(screen.getByRole("status")).toBeTruthy();
  });

  it("resubscribes when the stream ended but a refresh shows an active task, keeping the draft", async () => {
    await show("RUNNING", [attempt(1, "RUNNING")], [event("e1", "task.received")]);
    fireEvent.change(screen.getByLabelText("Continue this attempt"), { target: { value: "my draft" } });
    act(() => sources()[0].emit("attempt.CANCELLED", event("e2", "attempt.CANCELLED")));
    act(() => sources()[0].onerror?.());
    expect(badge()).toContain("ended");
    await advance(300);
    // The Controller is briefly unreachable: the check is repeated, not dropped.
    for (const request of queue.requests.filter((item) => !item.settled)) request.reject(new TypeError("offline"));
    await flush();
    await advance(5_000);
    await replyDetail("RUNNING", [attempt(2, "RUNNING")], [event("e1", "task.received"), event("e2", "attempt.CANCELLED")]);
    expect(sources()).toHaveLength(2);
    expect(sources()[1].url).toBe(`${path}/events/stream?after=e2`);
    expect((screen.getByLabelText("Continue this attempt") as HTMLTextAreaElement).value).toBe("my draft");
  });

  it("loads the detail once more when the closing refresh missed the final event", async () => {
    await show("RUNNING", [attempt(1, "RUNNING")], [event("e1", "task.received")]);
    act(() => sources()[0].emit("attempt.RUNNING", event("e2", "attempt.RUNNING")));
    await advance(300);
    await replyDetail("FAILED", [attempt(1, "VALIDATING")], [event("e1", "task.received"), event("e2", "attempt.RUNNING")]);
    expect(sources()[0].closed).toBe(true);
    await advance(300);
    await replyDetail("FAILED", [attempt(1, "VALIDATION_FAILED")], [event("e1", "task.received"), event("e2", "attempt.RUNNING"), event("e3", "task.FAILED")]);
    expect(screen.getByText("task.FAILED")).toBeTruthy();
    await advance(60_000);
    expect(queue.pending("GET", path)).toHaveLength(0);
    expect(sources()).toHaveLength(1);
  });

  // The reads of one refresh are not a snapshot: the task can be read just
  // before the final commit and the history just after it. The stream then
  // starts behind the final event and stays silent, so the task is read again.
  const finished = [event("e1", "task.received"), event("e2", "task.SUCCEEDED")];

  it.each([
    ["last", finished],
    ["followed by a bookkeeping event", [...finished, event("e3", "release.reconciled")]],
  ])("reads the task again when it is older than a history whose final event is %s", async (_name, history) => {
    await show("PUBLISHING", [attempt(1, "COMPLETED")], history);
    await advance(300);
    await replyDetail("SUCCEEDED", [attempt(1, "COMPLETED")], history);
    expect(sources()).toHaveLength(1);
    expect(sources()[0].closed).toBe(true);
    expect(badge()).toContain("ended");
    await advance(60_000);
    expect(queue.pending("GET", path)).toHaveLength(0);
  });

  it("repeats that second read when it fails, but not without end when the task still reads active", async () => {
    await show("PUBLISHING", [attempt(1, "COMPLETED")], finished);
    await advance(300);
    for (const request of queue.requests.filter((item) => !item.settled)) request.reject(new TypeError("offline"));
    await flush();
    await advance(5_000);
    await replyDetail("PUBLISHING", [attempt(1, "COMPLETED")], finished);
    await advance(60_000);
    expect(queue.pending("GET", path)).toHaveLength(0);
    expect(sources()).toHaveLength(1);
    expect(sources()[0].closed).toBe(false);
  });

  it("does not read an active task again because of an attempt event or a final event before a retry", async () => {
    await show("VALIDATING", [attempt(2, "COMPLETED")], [...failedHistory, event("e3", "task.retry_requested"), event("e4", "attempt.COMPLETED")]);
    await advance(60_000);
    expect(queue.pending("GET", path)).toHaveLength(0);
    expect(sources()).toHaveLength(1);
  });

  it("stops checking an ended stream once the task is not found", async () => {
    await show("RUNNING", [attempt(1, "RUNNING")], [event("e1", "task.received")]);
    act(() => sources()[0].emit("attempt.CANCELLED", event("e2", "attempt.CANCELLED")));
    act(() => sources()[0].onerror?.());
    await advance(300);
    queue.reply("GET", path, { error: "task not found" }, 404);
    await flush();
    await advance(60_000);
    expect(queue.pending("GET", path)).toHaveLength(0);
  });

  it("closes the stream after a confirmed cancellation", async () => {
    await show("RUNNING", [attempt(1, "RUNNING")], [event("e1", "task.received")]);
    fireEvent.click(screen.getByRole("button", { name: /cancel/i }));
    await flush();
    queue.reply("POST", `${path}/cancellations`, { task: { ...base, state: "CANCELLED" }, cancellation: { id: "cancel-1", task_id: base.id, attempt_id: "attempt-1", outcome: "CANCELLED", state: "SETTLED", cleanup_state: "DONE" } });
    await flush();
    await replyDetail("CANCELLED", [attempt(1, "CANCELLED")], [event("e1", "task.received"), event("e2", "task.cancelled")]);
    expect(sources()).toHaveLength(1);
    expect(sources()[0].closed).toBe(true);
    expect(badge()).toContain("ended");
  });

  it("keeps a failed stream closed when a refresh shows an active task", async () => {
    await show("RUNNING", [attempt(1, "RUNNING")], [event("e1", "task.received")]);
    act(() => sources()[0].emit("attempt.RUNNING", event("e2", "attempt.RUNNING")));
    act(() => sources()[0].emit("controller.error", event("", "controller.error")));
    await advance(300);
    await replyDetail("RUNNING", [attempt(1, "RUNNING")], [event("e1", "task.received"), event("e2", "attempt.RUNNING")]);
    await advance(60_000);
    expect(sources()).toHaveLength(1);
    expect(badge()).toContain("failed");
  });

  it("reports an expired session while the stream keeps reconnecting", async () => {
    await show("RUNNING", [attempt(1, "RUNNING")], [event("e1", "task.received")]);
    for (let i = 0; i < 3; i++) {
      act(() => sources()[sources().length - 1].onerror?.());
      if (i < 2) await advance(5_000);
    }
    await flush();
    queue.reply("GET", "/ui/api/status", { error: "access_session_required" }, 401);
    await flush();
    expect(badge()).toContain("expired");
  });

  it("does not open a stream after the panel is unmounted", async () => {
    const view = render(<TaskDetail taskID={base.id} onTaskChanged={() => undefined} />);
    await flush();
    view.unmount();
    await replyDetail("RUNNING", [], []);
    expect(sources()).toHaveLength(0);
  });
});
