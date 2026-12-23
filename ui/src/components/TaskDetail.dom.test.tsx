// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { useState } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import TaskDetail, { MAX_PENDING_CONTINUATIONS, pendingContinuationCount, pendingContinuationFor, resetPendingContinuations, savePendingContinuation } from "./TaskDetail";
import { parkReplacedContinuation, settleDeliveredContinuation } from "./continuationStore";
import { FakeEventSource, installBrowserFakes, type FetchQueue } from "../test/harness";

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  sessionStorage.clear();
  resetPendingContinuations();
});

const taskA = { id: "task-a", repository: "owner/a", base_ref: "main", objective: "Objective of task A", execution_class: "worker", state: "RECEIVED" };
const taskB = { id: "task-b", repository: "owner/b", base_ref: "main", objective: "Objective of task B", execution_class: "worker", state: "RUNNING" };
const attemptB = { id: "attempt-b1", number: 1, model_profile: "worker", state: "RUNNING" };

async function flush() {
  await act(async () => {
    for (let i = 0; i < 6; i++) await Promise.resolve();
  });
}

function replyDetail(queue: FetchQueue, task: typeof taskA, attempts: unknown[]) {
  queue.reply("GET", `/ui/api/tasks/${task.id}`, { task });
  queue.reply("GET", `/ui/api/tasks/${task.id}/attempts`, { attempts });
  queue.reply("GET", `/ui/api/tasks/${task.id}/messages`, { messages: [] });
  queue.reply("GET", `/ui/api/tasks/${task.id}/events`, { events: [] });
}

// A list beside the detail, as on the console: a click selects another task.
function Selector({ tasks }: { tasks: (typeof taskA)[] }) {
  const [selected, setSelected] = useState(tasks[0].id);
  return (
    <>
      {tasks.map((task) => <button key={task.id} onClick={() => setSelected(task.id)}>{`Select ${task.id}`}</button>)}
      <TaskDetail taskID={selected} onTaskChanged={() => undefined} />
    </>
  );
}
async function select(id: string) {
  fireEvent.click(screen.getByRole("button", { name: `Select ${id}` }));
  await flush();
}
function cancelAttempt(number: number) {
  fireEvent.click(screen.getByRole("button", { name: `Cancel attempt ${number}…` }));
  fireEvent.click(screen.getByRole("button", { name: `Yes, cancel attempt ${number}` }));
}

describe("task detail selection race (F2)", () => {
  it("ignores a late load for the previously selected task and acts only on the shown task", async () => {
    const queue = installBrowserFakes();
    const view = render(<TaskDetail taskID="task-a" onTaskChanged={() => undefined} />);
    await flush();
    view.rerender(<TaskDetail taskID="task-b" onTaskChanged={() => undefined} />);
    await flush();
    replyDetail(queue, taskB, [attemptB]);
    await flush();
    expect(screen.getByRole("heading", { name: "Objective of task B" })).toBeTruthy();

    // The slow reply for A arrives after B is shown.
    replyDetail(queue, taskA, []);
    await flush();
    expect(screen.getByRole("heading", { name: "Objective of task B" })).toBeTruthy();
    expect(screen.queryByText("Objective of task A")).toBeNull();

    cancelAttempt(1);
    await flush();
    const cancellation = queue.requests.filter((request) => request.method === "POST");
    expect(cancellation).toHaveLength(1);
    expect(cancellation[0].url).toBe("/ui/api/tasks/task-b/cancellations");
    expect(JSON.parse(cancellation[0].body!)).toMatchObject({ expected_attempt_id: "attempt-b1" });
  });

  it("keeps the selected task when the list selection changes during a slow load", async () => {
    const queue = installBrowserFakes();
    render(<Selector tasks={[taskA, taskB]} />);
    await flush();
    await select("task-b");
    replyDetail(queue, taskB, [attemptB]);
    await flush();
    replyDetail(queue, taskA, []);
    await flush();
    expect(screen.getByRole("heading", { name: "Objective of task B" })).toBeTruthy();
    cancelAttempt(1);
    await flush();
    const posts = queue.requests.filter((request) => request.method === "POST");
    expect(posts.map((request) => request.url)).toEqual(["/ui/api/tasks/task-b/cancellations"]);
    expect(JSON.parse(posts[0].body!)).toMatchObject({ expected_attempt_id: "attempt-b1" });
  });

  it("does not let an older event-triggered refresh overwrite a newer one", async () => {
    vi.useFakeTimers();
    const queue = installBrowserFakes();
    render(<TaskDetail taskID="task-b" onTaskChanged={() => undefined} />);
    await flush();
    replyDetail(queue, taskB, [attemptB]);
    await flush();
    const source = FakeEventSource.instances[0];
    act(() => source.emit("message", { id: "event-1", type: "attempt.STARTING", created_at: "2026-12-07T00:00:00Z" }));
    act(() => { vi.advanceTimersByTime(300); });
    await flush();
    act(() => source.emit("message", { id: "event-2", type: "task.message_received", created_at: "2026-12-07T00:00:01Z" }));
    act(() => { vi.advanceTimersByTime(300); });
    await flush();
    // Second refresh answers first with the newer state, then the first one arrives late.
    const newer = queue.pending("GET", "/ui/api/tasks/task-b");
    expect(newer).toHaveLength(2);
    newer[1].resolve(new Response(JSON.stringify({ task: { ...taskB, state: "VALIDATING" } }), { status: 200 }));
    queue.pending("GET", "/ui/api/tasks/task-b/attempts")[1].resolve(new Response(JSON.stringify({ attempts: [{ ...attemptB, state: "RUNNING" }] }), { status: 200 }));
    await flush();
    queue.reply("GET", "/ui/api/tasks/task-b", { task: taskB });
    queue.reply("GET", "/ui/api/tasks/task-b/attempts", { attempts: [attemptB] });
    await flush();
    expect(screen.getAllByText("Validating").length).toBeGreaterThan(0);
    expect(screen.getAllByText("VALIDATING").length).toBeGreaterThan(0);
  });

  it("coalesces a burst of SSE events into a single refresh and renders UNKNOWN reconciliation warnings", async () => {
    vi.useFakeTimers();
    const queue = installBrowserFakes();
    render(<TaskDetail taskID="task-b" onTaskChanged={() => undefined} />);
    await flush();
    replyDetail(queue, taskB, [{ ...attemptB, state: "UNKNOWN" }]);
    await flush();

    expect(screen.getByText(/UNKNOWN state: reconcile on the Controller/)).toBeTruthy();

    const source = FakeEventSource.instances[0];
    act(() => source.emit("message", { id: "burst-1", type: "task.RUNNING", created_at: "2026-12-07T00:00:00Z" }));
    act(() => source.emit("message", { id: "burst-2", type: "task.VALIDATING", created_at: "2026-12-07T00:00:01Z" }));
    act(() => source.emit("message", { id: "burst-3", type: "attempt.RUNNING", created_at: "2026-12-07T00:00:02Z" }));
    expect(queue.pending("GET", "/ui/api/tasks/task-b")).toHaveLength(0);

    act(() => { vi.advanceTimersByTime(300); });
    await flush();
    expect(queue.pending("GET", "/ui/api/tasks/task-b")).toHaveLength(1);
  });

  it("starts an attempt for the shown task only", async () => {
    const queue = installBrowserFakes();
    const view = render(<TaskDetail taskID="task-b" onTaskChanged={() => undefined} />);
    await flush();
    view.rerender(<TaskDetail taskID="task-a" onTaskChanged={() => undefined} />);
    await flush();
    replyDetail(queue, taskA, []);
    await flush();
    replyDetail(queue, taskB, [attemptB]);
    await flush();
    fireEvent.click(screen.getByRole("button", { name: "Start attempt" }));
    await flush();
    expect(queue.requests.filter((request) => request.method === "POST").map((request) => request.url)).toEqual(["/ui/api/tasks/task-a/attempts"]);
  });
});

describe("mutation notice (F13)", () => {
  it("keeps the success notice when the refresh after an accepted cancellation fails", async () => {
    const queue = installBrowserFakes();
    render(<TaskDetail taskID="task-b" onTaskChanged={() => undefined} />);
    await flush();
    replyDetail(queue, taskB, [attemptB]);
    await flush();
    cancelAttempt(1);
    await flush();
    queue.reply("POST", "/ui/api/tasks/task-b/cancellations", { task: taskB, cancellation: { id: "cancel-1", task_id: "task-b", attempt_id: "attempt-b1", outcome: "CANCELLED", state: "REQUESTED", cleanup_state: "PENDING" } }, 202);
    await flush();
    queue.take("GET", "/ui/api/tasks/task-b").resolve(new Response("{}", { status: 503 }));
    queue.reply("GET", "/ui/api/tasks/task-b/attempts", { attempts: [attemptB] });
    queue.reply("GET", "/ui/api/tasks/task-b/messages", { messages: [] });
    queue.reply("GET", "/ui/api/tasks/task-b/events", { events: [] });
    await flush();
    expect(screen.getByRole("status").textContent).toContain("Attempt 1: cancellation is pending");
    expect(screen.getByRole("status").textContent).toContain("attempt-b1");
  });
});

describe("continuation identity across re-selection (review P3)", () => {
  it("keeps the draft and its idempotency key when the operator selects another task and comes back", async () => {
    const queue = installBrowserFakes();
    const taskC = { ...taskB, id: "task-c", objective: "Objective of task C" };
    const attemptC = { ...attemptB, id: "attempt-c1" };
    const taskD = { ...taskA, id: "task-d", objective: "Objective of task D" };
    render(<Selector tasks={[taskC, taskD]} />);
    await flush();
    replyDetail(queue, taskC, [attemptC]);
    await flush();
    fireEvent.change(screen.getByLabelText("Continue this attempt"), { target: { value: "please also run the tests" } });
    fireEvent.click(screen.getByRole("button", { name: "Send continuation" }));
    await flush();
    queue.take("POST", "/ui/api/tasks/task-c/turns").reject(new TypeError("Failed to fetch"));
    await flush();
    replyDetail(queue, taskC, [attemptC]);
    await flush();

    await select("task-d");
    replyDetail(queue, taskD, []);
    await flush();
    await select("task-c");
    replyDetail(queue, taskC, [attemptC]);
    await flush();

    const field = screen.getByLabelText("Continue this attempt") as HTMLTextAreaElement;
    expect(field.value).toBe("please also run the tests");
    expect(field.readOnly).toBe(true);
    fireEvent.click(screen.getByRole("button", { name: "Check the same instruction" }));
    await flush();
    const turns = queue.requests.filter((request) => request.method === "POST" && request.url === "/ui/api/tasks/task-c/turns");
    expect(turns).toHaveLength(2);
    expect(JSON.parse(turns[1].body!).idempotency_key).toBe(JSON.parse(turns[0].body!).idempotency_key);
    expect(JSON.parse(turns[1].body!)).toMatchObject({ attempt_id: "attempt-c1", body: "please also run the tests" });
  });
});

describe("continuation delivered while another task is shown (review round 2)", () => {
  it("clears the delivered draft and key for the task the request was made for", async () => {
    const queue = installBrowserFakes();
    const taskE = { ...taskB, id: "task-e", objective: "Objective of task E" };
    const attemptE = { ...attemptB, id: "attempt-e1" };
    const taskF = { ...taskA, id: "task-f", objective: "Objective of task F" };
    render(<Selector tasks={[taskE, taskF]} />);
    await flush();
    replyDetail(queue, taskE, [attemptE]);
    await flush();
    fireEvent.change(screen.getByLabelText("Continue this attempt"), { target: { value: "deliver me once" } });
    fireEvent.click(screen.getByRole("button", { name: "Send continuation" }));
    await flush();

    await select("task-f");
    replyDetail(queue, taskF, []);
    await flush();
    queue.reply("POST", "/ui/api/tasks/task-e/turns", { id: "turn-1", task_id: "task-e", attempt_id: "attempt-e1", idempotency_key: "k", state: "DELIVERED" }, 202);
    await flush();

    await select("task-e");
    replyDetail(queue, taskE, [attemptE]);
    await flush();
    expect((screen.getByLabelText("Continue this attempt") as HTMLTextAreaElement).value).toBe("");
    expect(pendingContinuationFor("task-e")).toBeUndefined();
  });
});

describe("pending continuation store bound", () => {
  afterEach(() => resetPendingContinuations());
  it("evicts the oldest draft-only entries but never one holding an unconfirmed key", () => {
    const intent = (taskID: string) => ({ taskID, attemptID: "a", body: "b", key: `k-${taskID}` });
    savePendingContinuation("keyed-0", { draft: "b", intent: intent("keyed-0") });
    for (let i = 0; i < MAX_PENDING_CONTINUATIONS + 5; i++) savePendingContinuation(`draft-${i}`, { draft: `d${i}` });
    expect(pendingContinuationCount()).toBe(MAX_PENDING_CONTINUATIONS);
    expect(pendingContinuationFor("keyed-0")?.intent?.key).toBe("k-keyed-0");
    expect(pendingContinuationFor("draft-0")).toBeUndefined();
    expect(pendingContinuationFor(`draft-${MAX_PENDING_CONTINUATIONS + 4}`)?.draft).toBe(`d${MAX_PENDING_CONTINUATIONS + 4}`);

    resetPendingContinuations();
    for (let i = 0; i < MAX_PENDING_CONTINUATIONS + 3; i++) savePendingContinuation(`keyed-${i}`, { draft: "b", intent: intent(`keyed-${i}`) });
    savePendingContinuation("draft-only", { draft: "x" });
    expect(pendingContinuationCount()).toBe(MAX_PENDING_CONTINUATIONS + 3);
    expect(pendingContinuationFor("keyed-0")?.intent).toBeDefined();
    expect(pendingContinuationFor("draft-only")).toBeUndefined();
  });

  it("never evicts a request that was set aside, and a later send never drops it", () => {
    const attempts = [{ id: "a", number: 1 }, { id: "b", number: 2 }];
    const intent = { taskID: "parked", attemptID: "a", body: "b", key: "k-parked" };
    savePendingContinuation("parked", { draft: " b ", intent });
    expect(parkReplacedContinuation("parked", attempts.slice(0, 1))).toBeUndefined();
    expect(parkReplacedContinuation("parked", attempts.slice(1))).toBeUndefined();
    expect(parkReplacedContinuation("parked", attempts)).toBe(intent);
    expect(pendingContinuationFor("parked")).toEqual({ draft: "", parked: [intent] });
    for (let i = 0; i < MAX_PENDING_CONTINUATIONS + 5; i++) savePendingContinuation(`draft-${i}`, { draft: `d${i}` });
    expect(pendingContinuationCount()).toBe(MAX_PENDING_CONTINUATIONS);
    expect(pendingContinuationFor("parked")?.parked?.[0]).toBe(intent);

    const later = { taskID: "parked", attemptID: "b", body: "b", key: "k-later" };
    savePendingContinuation("parked", { draft: "b", intent: later });
    expect(pendingContinuationFor("parked")?.parked).toEqual([intent]);
    // The same text for two attempts: each delivery ends only its own request.
    settleDeliveredContinuation("parked", intent);
    expect(pendingContinuationFor("parked")).toEqual({ draft: "b", intent: later });
    settleDeliveredContinuation("parked", later);
    expect(pendingContinuationFor("parked")).toBeUndefined();
  });

  it("keeps a draft that is not the text of the request that is set aside", () => {
    const intent = { taskID: "differs", attemptID: "a", body: "sent", key: "k-differs" };
    savePendingContinuation("differs", { draft: "something else", intent });
    expect(parkReplacedContinuation("differs", [{ id: "a", number: 1 }, { id: "b", number: 2 }])).toBe(intent);
    expect(pendingContinuationFor("differs")).toEqual({ draft: "something else", parked: [intent] });
  });
});
