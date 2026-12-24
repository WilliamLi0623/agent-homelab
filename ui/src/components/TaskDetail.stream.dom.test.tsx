// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import TaskDetail, { resetPendingContinuations } from "./TaskDetail";
import { FakeEventSource, installBrowserFakes, jsonResponse, type FetchQueue, type HeldRequest } from "../test/harness";
import { INITIAL_HEALTH, pageHealth, reduceHealth } from "../ui/health";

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
  sessionStorage.clear();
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

// One stream event reads the task and its attempts, and nothing else.
async function replyCore(state: string, attempts: unknown[]) {
  queue.reply("GET", path, { task: { ...base, state } });
  queue.reply("GET", `${path}/attempts`, { attempts });
  await flush();
}

// A catch-up also reads the messages and the events after the last known one.
async function replyCatchUp(state: string, attempts: unknown[], after: string, events: unknown[]) {
  queue.reply("GET", `${path}/messages`, { messages: [] });
  queue.reply("GET", `${path}/events?after=${after}`, { events });
  await replyCore(state, attempts);
}

const requested = (from: number) => queue.requests.slice(from).map((request) => `${request.method} ${request.url.replace(path, "")}`);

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
    await replyCatchUp("PLANNED", [attempt(1, "EXECUTION_FAILED")], "e2", [event("e3", "task.retry_requested")]);
    expect(sources().map((source) => source.url)).toEqual([`${path}/events/stream?after=e2`]);
    expect(screen.getByRole("status").textContent).toContain("etry");

    act(() => sources()[0].emit("attempt.RUNNING", event("e4", "attempt.RUNNING")));
    expect(screen.getAllByText("attempt.RUNNING").length).toBeGreaterThan(0);
    await advance(300);
    await replyCore("RUNNING", [attempt(2, "RUNNING")]);
    expect(sources()).toHaveLength(1);
    expect(screen.getByRole("status").textContent).toContain("etry");

    act(() => sources()[0].emit("task.FAILED", event("e5", "task.FAILED")));
    expect(sources()[0].closed).toBe(false);
    await advance(300);
    await replyCore("FAILED", [attempt(2, "EXECUTION_FAILED")]);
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
    await replyCatchUp("RUNNING", [attempt(2, "RUNNING")], "e2", []);
    expect(sources()).toHaveLength(2);
    expect(sources()[1].url).toBe(`${path}/events/stream?after=e2`);
    expect((screen.getByLabelText("Continue this attempt") as HTMLTextAreaElement).value).toBe("my draft");
  });

  it("loads the detail once more when the closing refresh missed the final event", async () => {
    await show("RUNNING", [attempt(1, "RUNNING")], [event("e1", "task.received")]);
    act(() => sources()[0].emit("attempt.RUNNING", event("e2", "attempt.RUNNING")));
    await advance(300);
    await replyCore("FAILED", [attempt(1, "VALIDATING")]);
    expect(sources()[0].closed).toBe(true);
    await advance(300);
    await replyCatchUp("FAILED", [attempt(1, "VALIDATION_FAILED")], "e2", [event("e3", "task.FAILED")]);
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
    await replyCatchUp("SUCCEEDED", [attempt(1, "COMPLETED")], history[history.length - 1].id, []);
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
    await replyCatchUp("PUBLISHING", [attempt(1, "COMPLETED")], "e2", []);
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
    fireEvent.click(screen.getByRole("button", { name: "Cancel attempt 1…" }));
    fireEvent.click(screen.getByRole("button", { name: "Yes, cancel attempt 1" }));
    await flush();
    queue.reply("POST", `${path}/cancellations`, { task: { ...base, state: "CANCELLED" }, cancellation: { id: "cancel-1", task_id: base.id, attempt_id: "attempt-1", outcome: "CANCELLED", state: "SETTLED", cleanup_state: "DONE" } });
    await flush();
    await replyCatchUp("CANCELLED", [attempt(1, "CANCELLED")], "e1", [event("e2", "task.cancelled")]);
    expect(sources()).toHaveLength(1);
    expect(sources()[0].closed).toBe(true);
    expect(badge()).toContain("ended");
  });

  it("keeps a failed stream closed when a refresh shows an active task", async () => {
    await show("RUNNING", [attempt(1, "RUNNING")], [event("e1", "task.received")]);
    act(() => sources()[0].emit("attempt.RUNNING", event("e2", "attempt.RUNNING")));
    act(() => sources()[0].emit("controller.error", event("", "controller.error")));
    await advance(300);
    await replyCore("RUNNING", [attempt(1, "RUNNING")]);
    await advance(60_000);
    expect(sources()).toHaveLength(1);
    expect(badge()).toContain("failed");
    // Only the operator opens it again.
    fireEvent.click(screen.getByRole("button", { name: "Reconnect" }));
    await flush();
    expect(sources().map((source) => source.url)[1]).toBe(`${path}/events/stream?after=e2`);
  });

  it.each(["before", "after"])("reconnects with one click when the old cursor is refused, also when the stream says so %s the list", async (order) => {
    await show("RUNNING", [attempt(1, "RUNNING")], [event("e1", "task.received")]);
    act(() => sources()[0].emit("controller.error", event("", "controller.error")));
    fireEvent.click(screen.getByRole("button", { name: "Reconnect" }));
    await flush();
    const refuse = () => act(() => { if (!sources()[1].closed) sources()[1].emit("controller.error", event("", "controller.error")); });
    if (order === "before") refuse();
    queue.reply("GET", `${path}/events?after=e1`, { error: "event cursor not found" }, 400);
    await flush();
    await replyCore("RUNNING", [attempt(1, "RUNNING")]);
    queue.reply("GET", `${path}/events`, { events: [event("f1", "task.received")] });
    await flush();
    if (order === "after") refuse();
    expect(sources().at(-1)!.url).toBe(`${path}/events/stream?after=f1`);
    expect(sources().filter((source) => !source.closed)).toHaveLength(1);
    expect(badge()).not.toContain("failed");
    // A failure of the new stream still waits for the operator.
    act(() => sources().at(-1)!.emit("controller.error", event("", "controller.error")));
    await advance(60_000);
    expect(sources()).toHaveLength(3);
    expect(badge()).toContain("failed");
  });

  describe("a full event list that replaces a refused cursor", () => {
    const panel = (refreshToken: number) => <TaskDetail taskID={base.id} refreshToken={refreshToken} onTaskChanged={() => undefined} />;
    const fail = () => act(() => sources().at(-1)!.emit("controller.error", event("", "controller.error")));

    async function showFailed() {
      const view = render(panel(1));
      await flush();
      await replyDetail("RUNNING", [attempt(1, "RUNNING")], [event("e1", "task.received")]);
      fail();
      return view;
    }
    async function refuseCursor(after: string) {
      queue.reply("GET", `${path}/events?after=${after}`, { error: "event cursor not found" }, 400);
      await flush();
      queue.reply("GET", `${path}/messages`, { messages: [] });
      await replyCore("RUNNING", [attempt(1, "RUNNING")]);
      queue.reply("GET", `${path}/events`, { events: [event("f1", "task.received")] });
      await flush();
    }

    it("leaves a failed stream closed when nobody asked for a new one", async () => {
      const view = await showFailed();
      view.rerender(panel(2));
      await flush();
      await refuseCursor("e1");
      expect(sources()).toHaveLength(1);
      expect(badge()).toContain("failed");
    });

    // The read that follows Reconnect ends what the click asked for; the new
    // stream fails later, for a reason of its own.
    it.each([["succeeded", 200, { events: [] }], ["failed", 503, { error: "down" }]])("leaves a stream closed that failed after the read of Reconnect had %s", async (_name, status, body) => {
      const view = await showFailed();
      fireEvent.click(screen.getByRole("button", { name: "Reconnect" }));
      await flush();
      queue.reply("GET", `${path}/events?after=e1`, body, status);
      queue.reply("GET", `${path}/messages`, { messages: [] });
      await replyCore("RUNNING", [attempt(1, "RUNNING")]);
      act(() => sources()[1].open());
      fail();
      view.rerender(panel(2));
      await flush();
      await refuseCursor("e1");
      expect(sources()).toHaveLength(2);
      expect(badge()).toContain("failed");
    });

    it("still reopens the stream when only the first download of that list fails", async () => {
      const view = await showFailed();
      fireEvent.click(screen.getByRole("button", { name: "Reconnect" }));
      await flush();
      fail();
      queue.reply("GET", `${path}/events?after=e1`, { error: "event cursor not found" }, 400);
      queue.reply("GET", `${path}/messages`, { messages: [] });
      await replyCore("RUNNING", [attempt(1, "RUNNING")]);
      queue.reply("GET", `${path}/events`, { error: "down" }, 503);
      await flush();
      view.rerender(panel(2));
      await flush();
      await refuseCursor("e1");
      expect(sources().at(-1)!.url).toBe(`${path}/events/stream?after=f1`);
    });

    it("reopens the stream of a confirmed retry", async () => {
      await show("FAILED", [attempt(1, "EXECUTION_FAILED")], failedHistory);
      fireEvent.click(screen.getByRole("button", { name: "Retry" }));
      await flush();
      queue.reply("POST", `${path}/retry`, { task: { ...base, state: "PLANNED" } }, 201);
      await flush();
      expect(sources().map((source) => source.url)).toEqual([`${path}/events/stream?after=e2`]);
      fail();
      await refuseCursor("e2");
      expect(sources().at(-1)!.url).toBe(`${path}/events/stream?after=f1`);
      expect(sources().at(-1)!.closed).toBe(false);
    });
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

describe("what is read when", () => {
  const history = [event("e1", "task.received")];
  const header = () => document.querySelector(".task-detail__read")!.textContent;

  it("reads the task and its attempts for one event, and nothing else", async () => {
    await show("RUNNING", [attempt(1, "RUNNING")], history);
    const before = queue.requests.length;
    act(() => sources()[0].emit("attempt.RUNNING", event("e2", "attempt.RUNNING")));
    await advance(300);
    expect(requested(before)).toEqual(["GET ", "GET /attempts"]);
    await replyCore("RUNNING", [attempt(1, "RUNNING")]);
    await advance(60_000);
    expect(requested(before)).toHaveLength(2);
    expect(queue.requests.filter((request) => request.url === `${path}/events`)).toHaveLength(1);
  });

  it("also reads the messages for a message event", async () => {
    await show("RUNNING", [attempt(1, "RUNNING")], history);
    const before = queue.requests.length;
    act(() => sources()[0].emit("task.message_received", event("e2", "task.message_received")));
    await advance(300);
    expect(requested(before)).toEqual(["GET ", "GET /attempts", "GET /messages"]);
  });

  it("refreshes within two seconds under a constant stream of events", async () => {
    await show("RUNNING", [attempt(1, "RUNNING")], history);
    const before = queue.requests.length;
    for (let i = 0; i < 9; i++) {
      act(() => sources()[0].emit("attempt.RUNNING", event(`n${i}`, "attempt.RUNNING")));
      await advance(200);
    }
    expect(requested(before)).toHaveLength(0);
    act(() => sources()[0].emit("attempt.RUNNING", event("n9", "attempt.RUNNING")));
    await advance(200);
    expect(requested(before)).toEqual(["GET ", "GET /attempts"]);
  });

  it("downloads the full history once when the Controller refuses the cursor, and keeps newer events", async () => {
    const view = render(<TaskDetail taskID={base.id} refreshToken={1} onTaskChanged={() => undefined} />);
    await flush();
    await replyDetail("RUNNING", [attempt(1, "RUNNING")], history);
    view.rerender(<TaskDetail taskID={base.id} refreshToken={2} onTaskChanged={() => undefined} />);
    await flush();
    queue.reply("GET", `${path}/events?after=e1`, { error: "bad cursor" }, 400);
    await flush();
    act(() => sources()[0].emit("attempt.RUNNING", event("e9", "attempt.RUNNING")));
    queue.reply("GET", `${path}/events`, { events: [event("f1", "task.received"), event("f2", "attempt.STARTING")] });
    await flush();
    expect([...document.querySelectorAll(".timeline__event code")].map((node) => node.textContent)).toEqual(["attempt.RUNNING", "attempt.STARTING", "task.received"]);
    expect(queue.pending("GET", `${path}/events`)).toHaveLength(0);
    // The replaced list also replaces the refused cursor.
    view.rerender(<TaskDetail taskID={base.id} refreshToken={3} onTaskChanged={() => undefined} />);
    await flush();
    expect(queue.pending("GET", `${path}/events?after=e9`)).toHaveLength(1);
  });

  it("paints the verdict when messages fail, and reads only that section again", async () => {
    render(<TaskDetail taskID={base.id} onTaskChanged={() => undefined} />);
    await flush();
    queue.reply("GET", `${path}/messages`, { error: "down" }, 503);
    queue.reply("GET", `${path}/events`, { events: failedHistory });
    await replyCore("FAILED", [{ ...attempt(1, "EXECUTION_FAILED"), failure_code: "setup_failed" }]);
    expect(screen.getByText("Why it stopped")).toBeTruthy();
    expect(screen.getAllByText("This section could not be loaded.")).toHaveLength(1);
    const before = queue.requests.length;
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    expect(requested(before)).toEqual(["GET /messages"]);
    queue.reply("GET", `${path}/messages`, { messages: [{ id: "m1", role: "assistant", body: "hello", created_at: "2026-12-07T00:00:00Z" }] });
    await flush();
    expect(screen.queryByText("This section could not be loaded.")).toBeNull();
    expect(screen.getByText("Agent")).toBeTruthy();
  });

  it("repeats a failed first event read and opens the stream only then", async () => {
    render(<TaskDetail taskID={base.id} onTaskChanged={() => undefined} />);
    await flush();
    queue.reply("GET", `${path}/messages`, { messages: [] });
    queue.reply("GET", `${path}/events`, { error: "down" }, 503);
    await replyCore("RUNNING", [attempt(1, "RUNNING")]);
    expect(sources()).toHaveLength(0);
    await advance(5_000);
    queue.reply("GET", `${path}/events`, { events: history });
    await flush();
    expect(sources().map((source) => source.url)).toEqual([`${path}/events/stream?after=e1`]);
  });

  it("catches up once per list state that differs from the shown one", async () => {
    const panel = (listState?: string) => <TaskDetail taskID={base.id} listState={listState} onTaskChanged={() => undefined} />;
    const view = render(panel("FAILED"));
    await flush();
    await replyDetail("FAILED", [attempt(1, "EXECUTION_FAILED")], failedHistory);
    const before = queue.requests.length;
    view.rerender(panel("PLANNED"));
    await flush();
    expect(requested(before)).toEqual(["GET ", "GET /attempts", "GET /messages", "GET /events?after=e2"]);
    await replyCatchUp("FAILED", [attempt(1, "EXECUTION_FAILED")], "e2", []);
    view.rerender(panel("PLANNED"));
    await advance(60_000);
    expect(requested(before)).toHaveLength(4);
    view.rerender(panel("RUNNING"));
    await flush();
    expect(requested(before)).toHaveLength(8);
    await replyCatchUp("RUNNING", [attempt(2, "RUNNING")], "e2", [event("e3", "task.retry_requested")]);
    expect(sources()).toHaveLength(1);
  });

  it("catches up when the page is shown again after more than 15 seconds", async () => {
    await show("FAILED", [attempt(1, "EXECUTION_FAILED")], failedHistory);
    const before = queue.requests.length;
    const visibility = vi.spyOn(document, "visibilityState", "get");
    const turn = (state: DocumentVisibilityState) => act(() => { visibility.mockReturnValue(state); document.dispatchEvent(new Event("visibilitychange")); });
    turn("hidden");
    await advance(10_000);
    turn("visible");
    expect(requested(before)).toHaveLength(0);
    turn("hidden");
    await advance(16_000);
    turn("visible");
    expect(requested(before)).toHaveLength(4);
    visibility.mockRestore();
  });

  // Unlike the list poll, which only a visible page needs: an open task is
  // followed in a hidden tab too (its stream stays open and the title shows its
  // state), and a sign-in from another tab must end the "expired" state.
  it.each([["a hidden tab", 503, "down"], ["an expired sign-in", 401, "access_session_required"]])("repeats a failed read of an active task with %s", async (_name, status, error) => {
    const visibility = vi.spyOn(document, "visibilityState", "get").mockReturnValue(status === 503 ? "hidden" : "visible");
    render(<TaskDetail taskID={base.id} onTaskChanged={() => undefined} />);
    await flush();
    queue.reply("GET", path, { error }, status);
    await flush();
    const before = queue.requests.length;
    await advance(5_000);
    expect(requested(before)).toContain("GET ");
    visibility.mockRestore();
  });

  it("says live only while the stream is live and the last read succeeded, and recovers by itself", async () => {
    const onHealth = vi.fn();
    render(<TaskDetail taskID={base.id} onHealth={onHealth} onTaskChanged={() => undefined} />);
    await flush();
    await replyDetail("RUNNING", [attempt(1, "RUNNING")], history);
    expect(header()).toMatch(/^Not live/);
    act(() => sources()[0].open());
    expect(header()).toMatch(/^Live/);
    act(() => sources()[0].emit("attempt.RUNNING", event("e2", "attempt.RUNNING")));
    await advance(300);
    for (const request of queue.requests.filter((item) => !item.settled)) request.reject(new TypeError("offline"));
    await flush();
    expect(header()).toMatch(/^Not live/);
    // The chip of the open stream does not contradict the header.
    expect(document.querySelector(".conn-state--live")).toBeNull();
    expect(screen.getByRole("heading", { name: "Streamed task" })).toBeTruthy();
    await advance(5_000);
    await replyCatchUp("SUCCEEDED", [attempt(1, "RUNNING")], "e2", [event("e3", "task.SUCCEEDED")]);
    expect(header()).toMatch(/^Final state/);
    expect(onHealth.mock.calls.map(([item]) => `${item.source} ${item.type}`)).toEqual(["detail success", "detail failure", "detail success"]);
  });

  it("keeps the task on screen while it is loading, unreachable or missing, and never opens another", async () => {
    const onShowList = vi.fn();
    render(<TaskDetail taskID={base.id} seed={{ ...base, state: "RUNNING" }} onShowList={onShowList} onTaskChanged={() => undefined} />);
    expect(screen.getByRole("heading", { name: "Streamed task" }).id).toBe("detail-title");
    await flush();
    for (const request of queue.requests.filter((item) => !item.settled)) request.reject(new TypeError("offline"));
    await flush();
    expect(screen.getByRole("alert").textContent).toContain("This task could not be loaded");
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    act(() => document.getElementById("detail-title")!.focus());
    await flush();
    queue.reply("GET", path, { error: "no" }, 404);
    await flush();
    expect(screen.getByRole("heading", { name: "Task not found" }).id).toBe("detail-title");
    expect(document.activeElement?.id).toBe("detail-title");
    expect(document.body.textContent).toContain(base.id);
    fireEvent.click(screen.getByRole("button", { name: "All tasks" }));
    expect(onShowList).toHaveBeenCalledOnce();
    const before = queue.requests.length;
    await advance(60_000);
    expect(requested(before)).toEqual([]);
  });

  it("shows a loaded task that is no longer found as not found, closes its stream and reads nothing by itself", async () => {
    const onHealth = vi.fn();
    const panel = (refreshToken: number, listState?: string) => <TaskDetail taskID={base.id} refreshToken={refreshToken} listState={listState} onHealth={onHealth} onTaskChanged={() => undefined} />;
    const view = render(panel(1, "RUNNING"));
    await flush();
    await replyDetail("RUNNING", [attempt(1, "RUNNING")], history);
    act(() => sources()[0].open());
    fireEvent.change(screen.getByLabelText("Continue this attempt"), { target: { value: "typed" } });
    view.rerender(panel(2, "RUNNING"));
    await flush();
    queue.reply("GET", path, { error: "no" }, 404);
    await flush();
    // The other reads of the same catch-up answer later and open nothing again.
    queue.reply("GET", `${path}/attempts`, { attempts: [attempt(1, "RUNNING")] });
    queue.reply("GET", `${path}/messages`, { messages: [] });
    queue.reply("GET", `${path}/events?after=e1`, { events: [] });
    await flush();
    expect(screen.getByRole("heading", { name: "Task not found" })).toBeTruthy();
    expect(document.querySelector(".task-detail__read, .verdict, .badge")).toBeNull();
    expect(sources().map((source) => source.closed)).toEqual([true]);
    const before = queue.requests.length;
    await advance(120_000);
    expect(requested(before)).toEqual([]);
    // A change of the list still reads it again.
    view.rerender(panel(2, "VALIDATING"));
    await flush();
    await replyCatchUp("RUNNING", [attempt(1, "RUNNING")], "e1", []);
    expect(screen.getByRole("heading", { name: "Streamed task" })).toBeTruthy();
    expect((screen.getByLabelText("Continue this attempt") as HTMLTextAreaElement).value).toBe("typed");
    expect(sources().map((source) => source.closed)).toEqual([true, false]);
    expect(queue.requests.every((request) => request.method === "GET")).toBe(true);
  });

  it("drops the waiting repetition of an older failed read when the task is not found", async () => {
    const panel = (refreshToken: number) => <TaskDetail taskID={base.id} refreshToken={refreshToken} onTaskChanged={() => undefined} />;
    const view = render(panel(1));
    await flush();
    await replyDetail("RUNNING", [attempt(1, "RUNNING")], history);
    for (const token of [2, 3]) { view.rerender(panel(token)); await flush(); }
    const [older, newer] = queue.pending("GET", path);
    older.resolve(jsonResponse({}, 503));
    await flush();
    newer.resolve(jsonResponse({}, 404));
    await flush();
    expect(screen.getByRole("heading", { name: "Task not found" })).toBeTruthy();
    const before = queue.requests.length;
    await advance(120_000);
    expect(requested(before)).toEqual([]);
  });

  it("drops the read back of a lost retry when the task is not found", async () => {
    await show("FAILED", [attempt(1, "EXECUTION_FAILED")], failedHistory);
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    await flush();
    queue.take("POST", `${path}/retry`).reject(new TypeError("offline"));
    await flush();
    queue.reply("GET", path, {}, 404);
    await flush();
    const before = queue.requests.length;
    await advance(120_000);
    expect(requested(before)).toEqual([]);
  });

  it("does not show an old sign-in problem when the task is found again", async () => {
    const panel = (refreshToken: number) => <TaskDetail taskID={base.id} refreshToken={refreshToken} onTaskChanged={() => undefined} />;
    const view = render(panel(1));
    await flush();
    await replyDetail("RUNNING", [attempt(1, "RUNNING")], history);
    for (let i = 0; i < 3; i++) {
      act(() => sources()[sources().length - 1].onerror?.());
      if (i < 2) await advance(5_000);
    }
    await flush();
    queue.reply("GET", "/ui/api/status", { error: "access_session_required" }, 401);
    await flush();
    expect(badge()).toContain("expired");
    view.rerender(panel(2));
    await flush();
    queue.reply("GET", path, {}, 404);
    await flush();
    queue.reply("GET", `${path}/attempts`, { attempts: [] });
    queue.reply("GET", `${path}/messages`, { messages: [] });
    queue.reply("GET", `${path}/events?after=e1`, { events: [] });
    await flush();
    view.rerender(panel(3));
    await flush();
    await replyCatchUp("RUNNING", [attempt(1, "RUNNING")], "e1", []);
    expect(badge()).not.toContain("expired");
  });

  it("orders a not-found answer among the other replies of the task", async () => {
    const panel = (refreshToken: number) => <TaskDetail taskID={base.id} refreshToken={refreshToken} onTaskChanged={() => undefined} />;
    const view = render(panel(1));
    await flush();
    await replyDetail("RUNNING", [attempt(1, "RUNNING")], history);
    const reads = async (first: number) => {
      for (const token of [first, first + 1]) { view.rerender(panel(token)); await flush(); }
      return { tasks: queue.pending("GET", path), attempts: queue.pending("GET", `${path}/attempts`) };
    };
    // An older reply does not bring the old data back.
    const first = await reads(2);
    first.tasks[1].resolve(jsonResponse({}, 404));
    await flush();
    first.tasks[0].resolve(jsonResponse({ task: { ...base, state: "RUNNING" } }));
    first.attempts[0].resolve(jsonResponse({ attempts: [attempt(1, "RUNNING")] }));
    await flush();
    expect(screen.getByRole("heading", { name: "Task not found" })).toBeTruthy();
    expect(sources().every((source) => source.closed)).toBe(true);
    for (const request of first.attempts.slice(1)) request.resolve(jsonResponse({ attempts: [] }));
    // An older not-found does not stop the repetition of a newer failed read.
    const second = await reads(4);
    second.tasks[1].resolve(jsonResponse({}, 503));
    await flush();
    second.tasks[0].resolve(jsonResponse({}, 404));
    await flush();
    const before = queue.requests.length;
    await advance(5_000);
    expect(requested(before)).toContain("GET ");
  });

  it("does not take the focus again for an old notice when the task is found again", async () => {
    const panel = (refreshToken: number) => <TaskDetail taskID={base.id} refreshToken={refreshToken} onTaskChanged={() => undefined} />;
    const view = render(panel(1));
    await flush();
    await replyDetail("FAILED", [attempt(1, "EXECUTION_FAILED")], failedHistory);
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    await flush();
    queue.take("POST", `${path}/retry`).reject(new TypeError("offline"));
    await flush();
    expect(document.activeElement?.classList.contains("notice")).toBe(true);
    queue.reply("GET", path, {}, 404);
    await flush();
    queue.reply("GET", `${path}/attempts`, { attempts: [] });
    view.rerender(panel(2));
    await flush();
    await replyCore("FAILED", [attempt(1, "EXECUTION_FAILED")]);
    expect(document.body.textContent).toContain("a new attempt may or may not have been created");
    // It went to the heading with the task, and stays there.
    expect(document.activeElement).toBe(screen.getByRole("heading", { name: "Streamed task" }));
    expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
  });

  it("reads an ended task again after one failed read, so that no outage outlives it", async () => {
    let health = INITIAL_HEALTH;
    render(<TaskDetail taskID={base.id} listState="FAILED" onHealth={(item) => { health = reduceHealth(health, item); }} onTaskChanged={() => undefined} />);
    await flush();
    await replyDetail("FAILED", [attempt(1, "EXECUTION_FAILED")], failedHistory);
    const visibility = vi.spyOn(document, "visibilityState", "get").mockReturnValue("hidden");
    act(() => { document.dispatchEvent(new Event("visibilitychange")); });
    await advance(20_000);
    visibility.mockRestore();
    act(() => { document.dispatchEvent(new Event("visibilitychange")); });
    for (const request of queue.requests.filter((item) => !item.settled)) request.reject(new TypeError("offline"));
    await flush();
    expect(pageHealth(health, Date.now()).kind).toBe("late");
    await advance(5_000);
    await replyCatchUp("FAILED", [attempt(1, "EXECUTION_FAILED")], "e2", []);
    expect(pageHealth(health, Date.now() + 60_000).kind).toBe("ok");
    await advance(60_000);
    expect(queue.pending("GET", path)).toHaveLength(0);
  });

  it.each(["answers", "fails"])("checks the final event again when an older read %s after a newer one", async (end) => {
    await show("PUBLISHING", [attempt(1, "COMPLETED")], [event("e1", "task.received")]);
    act(() => sources()[0].emit("task.SUCCEEDED", event("e2", "task.SUCCEEDED")));
    await advance(300);
    act(() => sources()[0].emit("attempt.COMPLETED", event("e3", "attempt.COMPLETED")));
    await advance(300);
    const [olderTask, newerTask] = queue.pending("GET", path);
    const [olderAttempts, newerAttempts] = queue.pending("GET", `${path}/attempts`);
    const answer = (task: HeldRequest, attempts: HeldRequest) => {
      task.resolve(jsonResponse({ task: { ...base, state: "PUBLISHING" } }));
      attempts.resolve(jsonResponse({ attempts: [attempt(1, "COMPLETED")] }));
    };
    answer(newerTask, newerAttempts);
    await flush();
    if (end === "answers") answer(olderTask, olderAttempts);
    else for (const request of [olderTask, olderAttempts]) request.reject(new TypeError("offline"));
    await flush();
    await advance(300);
    await replyCatchUp("SUCCEEDED", [attempt(1, "COMPLETED")], "e3", []);
    expect(header()).toMatch(/^Final state/);
    expect(sources()[0].closed).toBe(true);
  });

  it("reads the diff once per attempt, and again after a failure when the task has moved on", async () => {
    await show("PUBLISHING", [attempt(1, "COMPLETED")], history);
    const diff = `${path}/attempts/attempt-1/diff`;
    queue.reply("GET", diff, { error: "none" }, 404);
    await flush();
    expect(screen.getByText("Custody diff is unavailable for this attempt.")).toBeTruthy();
    act(() => sources()[0].emit("task.PUBLISHING", event("e2", "task.PUBLISHING")));
    await advance(300);
    await replyCore("PUBLISHING", [attempt(1, "COMPLETED")]);
    expect(queue.pending("GET", diff)).toHaveLength(0);
    act(() => sources()[0].emit("task.SUCCEEDED", event("e3", "task.SUCCEEDED")));
    await advance(300);
    await replyCore("SUCCEEDED", [attempt(1, "COMPLETED")]);
    queue.reply("GET", diff, { task_id: base.id, attempt_id: "attempt-1", custody_reference: "lc-1", branch: "", base_commit: "1".repeat(40), commit_sha: "2".repeat(40), stat: "", diff: "" });
    await flush();
    expect(document.body.textContent).toContain("lc-1");
    expect(queue.requests.filter((request) => request.url === diff)).toHaveLength(2);
  });
});
