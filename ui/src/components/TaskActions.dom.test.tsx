// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { TaskDetailProps } from "../contracts";
import { installBrowserFakes, stubMatchMedia, type FetchQueue } from "../test/harness";
import { AnnouncerProvider } from "../ui/Announcer";
import TaskDetail, { pendingContinuationFor, resetPendingContinuations, savePendingContinuation } from "./TaskDetail";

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

const base = { id: "task-x", repository: "owner/repo", base_ref: "main", objective: "Acted task", execution_class: "worker" };
const path = `/ui/api/tasks/${base.id}`;
const attempt = (number: number, state: string) => ({ id: `attempt-${number}`, number, model_profile: "worker", state });
const button = (name: string | RegExp) => screen.getByRole("button", { name });
const noButton = (name: string | RegExp) => expect(screen.queryByRole("button", { name })).toBeNull();
const posts = () => queue.requests.filter((request) => request.method === "POST");
const notices = () => [...document.querySelectorAll(".notice")].map((node) => `${node.getAttribute("data-tone")}: ${node.textContent}`);

async function flush() {
  await act(async () => {
    for (let i = 0; i < 8; i++) await Promise.resolve();
  });
}
async function advance(ms: number) {
  act(() => { vi.advanceTimersByTime(ms); });
  await flush();
}
const panel = (props: Partial<TaskDetailProps> = {}) => <TaskDetail taskID={base.id} onTaskChanged={() => undefined} {...props} />;

// Answers every open read of the task with one state of the world.
async function answer(state: string, attempts: unknown[]) {
  for (const request of queue.requests.filter((item) => !item.settled && item.method === "GET")) {
    const [name] = request.url.slice(path.length).split("?");
    const body = name === "" ? { task: { ...base, state } } : name === "/attempts" ? { attempts } : name === "/messages" ? { messages: [] } : name === "/events" ? { events: [] } : undefined;
    if (body) request.resolve(new Response(JSON.stringify(body), { status: 200 }));
  }
  await flush();
}
async function show(state: string, attempts: unknown[], props: Partial<TaskDetailProps> = {}) {
  const view = render(panel(props));
  await flush();
  await answer(state, attempts);
  return view;
}
async function click(name: string | RegExp) {
  fireEvent.click(button(name));
  await flush();
}
async function lose(url: string) {
  queue.take("POST", `${path}${url}`).reject(new TypeError("offline"));
  await flush();
}
const cancelReply = (task: string, state: string, cleanup_state: string, attempt_id: string | undefined = "attempt-1") => ({ task: { ...base, state: task }, cancellation: { id: "c1", task_id: base.id, attempt_id, outcome: "CANCELLED", state, cleanup_state } });

describe("cancel", () => {
  it("sends nothing on the first click, focuses the safe button, and one request for the named attempt on the second", async () => {
    await show("RUNNING", [attempt(1, "COMPLETED"), attempt(2, "RUNNING")]);
    await click("Cancel attempt 2…");
    expect(posts()).toHaveLength(0);
    expect(document.activeElement).toBe(button("Keep it running"));
    fireEvent.keyDown(document.activeElement!, { key: "Escape" });
    expect(document.activeElement).toBe(button("Cancel attempt 2…"));
    await click("Cancel attempt 2…");
    fireEvent.click(button("Yes, cancel attempt 2"));
    await click("Cancel attempt 2…");
    expect(posts()).toHaveLength(1);
    expect(JSON.parse(posts()[0].body!)).toMatchObject({ expected_attempt_id: "attempt-2" });
  });

  it("closes without sending when a new attempt appears or the task ends", async () => {
    const view = await show("RUNNING", [attempt(1, "RUNNING")], { refreshToken: 0 });
    await click("Cancel attempt 1…");
    view.rerender(panel({ refreshToken: 1 }));
    await flush();
    await answer("RUNNING", [attempt(1, "EXECUTION_FAILED"), attempt(2, "RUNNING")]);
    noButton(/Yes, cancel/);
    expect(screen.getByRole("status").textContent).toContain("No cancellation was sent");
    expect(document.activeElement).toBe(button("Cancel attempt 2…"));
    await click("Cancel attempt 2…");
    expect(screen.queryByRole("status")).toBeNull();
    view.rerender(panel({ refreshToken: 2 }));
    await flush();
    await answer("SUCCEEDED", [attempt(1, "EXECUTION_FAILED"), attempt(2, "COMPLETED")]);
    expect(screen.getByRole("status").textContent).toContain("No cancellation was sent");
    // The buttons are gone, the focus is not.
    expect(document.activeElement).toBe(document.querySelector(".task-actions"));
    expect(posts()).toHaveLength(0);
  });

  it.each([
    ["accepted but not confirmed", async () => { queue.reply("POST", `${path}/cancellations`, cancelReply("RUNNING", "REQUESTED", "PENDING"), 202); await flush(); }, "pending", "Cancellation requested, not confirmed"],
    ["lost", () => lose("/cancellations"), "unknown", "No reply: the cancellation may or may not have been accepted"],
  ])("keeps an %s cancellation over a remount, and checks it with the same key", async (_name, settle, tone, title) => {
    const first = await show("RUNNING", [attempt(1, "RUNNING")]);
    await click("Cancel attempt 1…");
    await click("Yes, cancel attempt 1");
    await settle();
    await answer("RUNNING", [attempt(1, "RUNNING")]);
    expect(notices()).toEqual([expect.stringContaining(`${tone}: ${title}`)]);
    expect(notices()[0]).toContain("attempt-1");
    expect(document.activeElement?.classList.contains("notice")).toBe(tone === "unknown");
    noButton(/^Cancel attempt/);

    first.unmount();
    await show("RUNNING", [attempt(1, "RUNNING")]);
    expect(notices()).toEqual([expect.stringContaining(`${tone}: ${title}`)]);
    // Nobody acted on this page load, so the focus stays where it was.
    expect(document.activeElement).toBe(document.body);
    await click("Check the cancellation");
    expect(posts()).toHaveLength(2);
    expect(posts()[1].body).toBe(posts()[0].body);
    queue.reply("POST", `${path}/cancellations`, cancelReply("CANCELLED", "SETTLED", "DONE"));
    await flush();
    expect(notices()).toEqual([expect.stringContaining("success: Attempt 1: cancellation completed")]);
    noButton("Check the cancellation");
  });

  it("does not call a pending cleanup a success", async () => {
    await show("RUNNING", [attempt(1, "RUNNING")]);
    await click("Cancel attempt 1…");
    await click("Yes, cancel attempt 1");
    queue.reply("POST", `${path}/cancellations`, cancelReply("CANCELLED", "SETTLED", "UNKNOWN"));
    await flush();
    expect(notices()).toEqual([expect.stringContaining("warning: Attempt 1")]);
  });

  it("says so when the task ended otherwise", async () => {
    await show("RUNNING", [attempt(1, "RUNNING")]);
    await click("Cancel attempt 1…");
    await click("Yes, cancel attempt 1");
    await lose("/cancellations");
    await answer("SUCCEEDED", [attempt(1, "COMPLETED")]);
    expect(notices()).toEqual([expect.stringContaining("info: The task ended before the cancellation took effect. Its state is Succeeded (SUCCEEDED).")]);
    noButton("Check the cancellation");
  });

  it("ends on a definite refusal, but an expired sign-in does not settle an earlier request", async () => {
    await show("RUNNING", [attempt(1, "RUNNING")]);
    await click("Cancel attempt 1…");
    await click("Yes, cancel attempt 1");
    await lose("/cancellations");
    await answer("RUNNING", [attempt(1, "RUNNING")]);
    await click("Check the cancellation");
    queue.reply("POST", `${path}/cancellations`, { error: "access_session_required" }, 401);
    await flush();
    expect(notices()).toHaveLength(2);
    await click("Check the cancellation");
    queue.reply("POST", `${path}/cancellations`, { error: "conflict" }, 409);
    await flush();
    expect(notices()).toEqual([expect.stringContaining("warning: The operation conflicts")]);
    button("Cancel attempt 1…");
  });

  it("cancels a task without an attempt as a cold request", async () => {
    await show("QUEUED", []);
    await click("Cancel task…");
    await click("Yes, cancel the task");
    expect(JSON.parse(posts()[0].body!)).not.toHaveProperty("expected_attempt_id");
  });

  it("follows a cold request to the attempt the Controller accepted it for", async () => {
    const first = await show("QUEUED", []);
    await click("Cancel task…");
    await click("Yes, cancel the task");
    queue.reply("POST", `${path}/cancellations`, cancelReply("RUNNING", "REQUESTED", "PENDING"), 202);
    await flush();
    // The attempt is not in the list yet.
    noButton(/^Cancel /);
    await answer("RUNNING", [attempt(1, "RUNNING")]);
    const shown = () => {
      expect(notices()).toEqual([expect.stringContaining("Attempt 1: cancellation is pending")]);
      noButton(/^Cancel attempt/);
      button("Check the cancellation");
    };
    shown();
    first.unmount();
    await show("RUNNING", [attempt(1, "RUNNING")]);
    shown();
    await click("Check the cancellation");
    const [sent, check] = posts().map((request) => JSON.parse(request.body!));
    expect(check).toEqual({ expected_attempt_id: "attempt-1", idempotency_key: sent.idempotency_key });
  });

  it("offers to cancel the new attempt beside the open cancellation of a replaced one", async () => {
    const view = await show("RUNNING", [attempt(1, "RUNNING")], { refreshToken: 0 });
    await click("Cancel attempt 1…");
    await click("Yes, cancel attempt 1");
    queue.reply("POST", `${path}/cancellations`, cancelReply("RUNNING", "REQUESTED", "PENDING"), 202);
    await flush();
    await answer("RUNNING", [attempt(1, "RUNNING")]);
    noButton(/^Cancel attempt/);
    view.rerender(panel({ refreshToken: 1 }));
    await flush();
    await answer("RUNNING", [attempt(1, "EXECUTION_FAILED"), attempt(2, "RUNNING")]);
    button("Check the cancellation");
    button("Cancel attempt 2…");
  });

  // Nothing says which attempt, if any, the lost request was accepted for.
  it("offers to cancel attempt 1 beside a lost cancellation that named no attempt", async () => {
    await show("QUEUED", []);
    await click("Cancel task…");
    await click("Yes, cancel the task");
    await lose("/cancellations");
    await answer("RUNNING", [attempt(1, "RUNNING")]);
    button("Check the cancellation");
    button("Cancel attempt 1…");
  });
});

describe("retry and start without a reply", () => {
  const failed = [attempt(1, "EXECUTION_FAILED")];

  it("holds the action over a remount, reads back by itself, and repeats nothing", async () => {
    const first = await show("FAILED", failed);
    await click("Retry");
    await lose("/retry");
    expect(notices()).toEqual([expect.stringContaining("unknown: No reply: a new attempt may or may not have been created")]);
    expect(document.activeElement?.classList.contains("notice")).toBe(true);
    noButton("Retry");
    await answer("FAILED", failed);
    noButton("Retry");
    first.unmount();
    await advance(10_000);
    await show("FAILED", failed);
    noButton("Retry");
    await click("Check again");
    await answer("FAILED", failed);
    noButton("Retry");
    // 30 seconds after the failure one more read settles it.
    await advance(20_000);
    await answer("FAILED", failed);
    expect(notices()).toEqual([expect.stringMatching(/^warning: Read back at .*: no new attempt exists/)]);
    button("Retry");
    expect(posts()).toHaveLength(1);
  });

  it("reports the attempt that the lost request created", async () => {
    await show("FAILED", failed);
    await click("Retry");
    await lose("/retry");
    await answer("RUNNING", [...failed, attempt(2, "RUNNING")]);
    expect(notices()).toEqual([expect.stringContaining("info: The request did take effect: attempt 2 exists.")]);
    expect(posts()).toHaveLength(1);
    expect(sessionStorage).toHaveLength(0);
  });

  it("is confirmed as usual when the task was not found meanwhile", async () => {
    const view = await show("FAILED", failed, { refreshToken: 0 });
    await click("Retry");
    view.rerender(panel({ refreshToken: 1 }));
    await flush();
    queue.reply("GET", path, {}, 404);
    await flush();
    expect(screen.getByRole("heading", { name: "Task not found" })).toBeTruthy();
    queue.reply("POST", `${path}/retry`, { task: { ...base, state: "RUNNING" }, attempt: attempt(2, "RUNNING") }, 201);
    await flush();
    expect(sessionStorage).toHaveLength(0);
    await answer("RUNNING", [...failed, attempt(2, "RUNNING")]);
    expect(screen.getByRole("heading", { name: "Acted task" })).toBeTruthy();
    expect(notices()).toEqual([expect.stringMatching(/^info: /)]);
    expect(document.body.textContent).not.toContain("may or may not have been created");
    expect(posts()).toHaveLength(1);
  });

  it("keeps the hold while the read back fails", async () => {
    await show("RECEIVED", []);
    await click("Start attempt");
    await lose("/attempts");
    for (let i = 0; i < 9; i++) {
      for (const request of queue.requests.filter((item) => !item.settled)) request.reject(new TypeError("offline"));
      await flush();
      await advance(5_000);
    }
    noButton("Start attempt");
    button("Check again");
    await answer("RECEIVED", []);
    button("Start attempt");
    expect(posts()).toHaveLength(1);
  });

  // A page load just before the 30 seconds are over: no timer is waiting, and
  // the read that is under way started too early to prove anything.
  async function reloadJustBeforeTheReadBack(state: string) {
    const first = await show("FAILED", failed);
    await click("Retry");
    await lose("/retry");
    await answer("FAILED", failed);
    first.unmount();
    await advance(29_900);
    render(panel());
    await flush();
    await advance(200);
    await answer(state, failed);
  }

  it("reads again at once when a read that started too early returns after the 30 seconds", async () => {
    await reloadJustBeforeTheReadBack("FAILED");
    noButton("Retry");
    expect(queue.pending("GET", path)).toHaveLength(1);
    await answer("FAILED", failed);
    expect(notices()).toEqual([expect.stringMatching(/^warning: Read back at .*: no new attempt exists/)]);
    button("Retry");
    expect(posts()).toHaveLength(1);
  });

  it("does not read without end while the task could not take such a request", async () => {
    await reloadJustBeforeTheReadBack("RUNNING");
    await advance(60_000);
    expect(queue.pending("GET", path)).toHaveLength(0);
    button("Check again");
  });

  it("reads back after a refused cancellation that kept the due read from counting", async () => {
    await show("RECEIVED", []);
    await click("Start attempt");
    await lose("/attempts");
    await answer("RECEIVED", []);
    await advance(29_000);
    await click("Cancel task…");
    await click("Yes, cancel the task");
    await advance(1_000);
    await answer("RECEIVED", []);
    noButton("Start attempt");
    queue.reply("POST", `${path}/cancellations`, { error: "rate_limited" }, 429);
    await flush();
    await answer("RECEIVED", []);
    button("Start attempt");
  });

  it("holds a request that was still on its way when the page was left", async () => {
    const first = await show("FAILED", failed);
    await click("Retry");
    first.unmount();
    await show("FAILED", failed);
    noButton("Retry");
    expect(posts()).toHaveLength(1);
  });

  it("puts a conflict above the button, reads the task once more, and allows another try", async () => {
    await show("FAILED", failed);
    await click("Retry");
    const before = queue.requests.length;
    queue.reply("POST", `${path}/retry`, { error: "conflict" }, 409);
    await flush();
    expect(notices()).toEqual([expect.stringContaining("warning: The operation conflicts")]);
    expect(document.activeElement?.classList.contains("notice")).toBe(true);
    expect(queue.requests.slice(before).filter((request) => request.url === path)).toHaveLength(1);
    button("Retry");
  });

  it("does not offer a retry beside an UNKNOWN attempt", async () => {
    await show("FAILED", [attempt(1, "UNKNOWN")]);
    expect(button("Retry").getAttribute("aria-disabled")).toBe("true");
    expect(document.body.textContent).toContain("Retry is off: an attempt is UNKNOWN");
    await click("Retry");
    expect(posts()).toHaveLength(0);
  });
});

describe("while intake is paused", () => {
  it("blocks start, retry and continue with a reason, but not cancel", async () => {
    const onModeChanged = vi.fn();
    const paused = { intakePaused: true, onModeChanged };
    const start = await show("RECEIVED", [], paused);
    await click("Start attempt");
    button("Cancel task…");
    await click("Check again");
    expect(onModeChanged).toHaveBeenCalledOnce();
    start.unmount();
    const retry = await show("FAILED", [attempt(1, "EXECUTION_FAILED")], paused);
    await click("Retry");
    expect(document.body.textContent).toContain("Task intake is paused, so the Controller refuses this for now.");
    retry.unmount();
    await show("RUNNING", [attempt(1, "RUNNING")], paused);
    fireEvent.change(screen.getByLabelText("Continue this attempt"), { target: { value: "go on" } });
    await click("Send continuation");
    fireEvent.keyDown(screen.getByLabelText("Continue this attempt"), { key: "Enter", ctrlKey: true });
    expect(posts()).toHaveLength(0);
    await click("Cancel attempt 1…");
    await click("Yes, cancel attempt 1");
    expect(posts()).toHaveLength(1);
  });

  it("reads the mode again when a request is refused for it", async () => {
    const onModeChanged = vi.fn();
    await show("FAILED", [attempt(1, "EXECUTION_FAILED")], { onModeChanged });
    await click("Retry");
    queue.reply("POST", `${path}/retry`, { error: "intake_paused" }, 503);
    await flush();
    expect(onModeChanged).toHaveBeenCalledOnce();
    expect(notices()).toEqual([expect.stringContaining("warning: Task intake is paused by the operator.")]);
    button("Retry");
  });
});

describe("continue", () => {
  const field = () => screen.getByLabelText("Continue this attempt") as HTMLTextAreaElement;
  const type = (value: string) => fireEvent.change(field(), { target: { value } });
  const turn = (state: string) => ({ id: "t1", task_id: base.id, attempt_id: "attempt-1", idempotency_key: "k", state });
  const running = [attempt(1, "RUNNING")];

  it("lets the text be typed before the attempt runs, but does not send it", async () => {
    await show("DISPATCHED", [attempt(1, "CREATED")]);
    type("early");
    await click("Send continuation");
    expect(posts()).toHaveLength(0);
    expect(document.body.textContent).toContain("Instructions can be sent once the attempt is running.");
    expect(field().value).toBe("early");
  });

  it("submits with Ctrl+Enter, but not during composition", async () => {
    await show("RUNNING", running);
    type("go on");
    fireEvent.keyDown(field(), { key: "Enter", ctrlKey: true, isComposing: true });
    fireEvent.keyDown(field(), { key: "Enter" });
    expect(posts()).toHaveLength(0);
    fireEvent.keyDown(field(), { key: "Enter", ctrlKey: true });
    expect(posts()).toHaveLength(1);
  });

  it("goes to the empty field instead of sending nothing", async () => {
    await show("RUNNING", running);
    await click("Send continuation");
    expect(posts()).toHaveLength(0);
    expect(document.activeElement).toBe(field());
  });

  it.each([
    ["DELIVERED", 200, "success: Delivered to attempt 1.", "", false],
    ["PENDING", 202, "pending: Accepted for attempt 1, not delivered yet.", "go on", true],
    ["REJECTED", 200, "danger: Refused: attempt 1 did not receive this instruction", "go on", false],
    ["UNKNOWN", 202, "unknown: No confirmation: attempt 1 ", "go on", true],
    ["PARKED", 202, "pending: Attempt 1Continuation status: PARKED.", "go on", true],
  ])("shows %s in its own words", async (state, status, notice, draft, held) => {
    await show("RUNNING", running);
    type("go on");
    await click("Send continuation");
    queue.reply("POST", `${path}/turns`, turn(state), status);
    await flush();
    await answer("RUNNING", running);
    expect(notices()).toEqual([expect.stringContaining(notice)]);
    expect(field().value).toBe(draft);
    expect(field().readOnly).toBe(held);
  });

  it("checks a lost instruction with the identical request, also after the attempt has ended", async () => {
    await show("RUNNING", running);
    type("go on");
    await click("Send continuation");
    await lose("/turns");
    await answer("FAILED", [attempt(1, "EXECUTION_FAILED")]);
    expect(field().readOnly).toBe(true);
    await click("Check the same instruction");
    expect(posts()[1].body).toBe(posts()[0].body);
    queue.reply("POST", `${path}/turns`, turn("DELIVERED"));
    await flush();
    expect(screen.queryByLabelText("Continue this attempt")).toBeNull();
    expect(notices()).toEqual([expect.stringContaining("success: Delivered to attempt 1.")]);
    expect(pendingContinuationFor(base.id)).toBeUndefined();
  });

  it.each([
    ["DELIVERED", "success: Delivered to attempt 1.", ""],
    ["REJECTED", "danger: Refused: attempt 1", "go on"],
  ])("keeps an accepted instruction until a check answers %s, also after the attempt has ended", async (state, notice, draft) => {
    await show("RUNNING", running);
    type("go on");
    await click("Send continuation");
    queue.reply("POST", `${path}/turns`, turn("PENDING"), 202);
    await flush();
    await answer("FAILED", [attempt(1, "EXECUTION_FAILED")]);
    expect(notices()).toEqual([expect.stringContaining("pending: Accepted for attempt 1, not delivered yet.")]);
    expect(field().readOnly).toBe(true);
    noButton("Send continuation");
    await click("Check the same instruction");
    expect(posts()[1].body).toBe(posts()[0].body);
    queue.reply("POST", `${path}/turns`, turn(state), 202);
    await flush();
    expect(notices()).toEqual([expect.stringContaining(notice)]);
    noButton("Check the same instruction");
    expect(pendingContinuationFor(base.id)?.draft ?? "").toBe(draft);
  });

  it("shows a result once: the end of the attempt neither scrolls to it nor speaks it again", async () => {
    await show("RUNNING", [attempt(1, "RUNNING")]);
    fireEvent.change(screen.getByLabelText("Continue this attempt"), { target: { value: "go on" } });
    await click("Send continuation");
    queue.reply("POST", posts()[0].url, { state: "DELIVERED" });
    await flush();
    expect(screen.getByRole("status").textContent).toContain("Delivered to attempt 1.");
    await answer("SUCCEEDED", [attempt(1, "COMPLETED")]);
    expect(screen.queryByLabelText("Continue this attempt")).toBeNull();
    expect(notices()).toContain("success: Delivered to attempt 1.");
    expect(screen.queryByRole("status")).toBeNull();
  });

  it("keeps a refused text on screen, and gives a changed one a new key", async () => {
    await show("RUNNING", running);
    type("go on");
    await click("Send continuation");
    queue.reply("POST", `${path}/turns`, { error: "conflict" }, 409);
    await flush();
    await answer("RUNNING", running);
    expect(notices()).toEqual([expect.stringContaining("danger: Refused")]);
    type("go on differently");
    await click("Send continuation");
    const [first, second] = posts().map((request) => JSON.parse(request.body!));
    expect(second.idempotency_key).not.toBe(first.idempotency_key);
  });

  it("puts a text that is too large on its field", async () => {
    await show("RUNNING", running);
    type("long");
    await click("Send continuation");
    queue.reply("POST", `${path}/turns`, { error: "large" }, 413);
    await flush();
    expect(field().getAttribute("aria-invalid")).toBe("true");
    expect(document.activeElement).toBe(field());
    expect(field().value).toBe("long");
  });

  it("is hidden for an UNKNOWN attempt", async () => {
    await show("RUNNING", [attempt(1, "UNKNOWN")]);
    expect(screen.queryByLabelText("Continue this attempt")).toBeNull();
  });
});

describe("the verdict card", () => {
  it("has no mutation control in read-only mode, and hands a failed task to Hermes", async () => {
    await show("FAILED", [attempt(1, "EXECUTION_FAILED")], { readOnly: true });
    for (const name of ["Retry", "Start attempt", /^Cancel/, "Send continuation"]) noButton(name);
    expect(screen.queryByRole("textbox")).toBeNull();
    expect(document.querySelector(".verdict")!.textContent).toContain("task-x-retry-1");
    expect(document.querySelector(".verdict")!.textContent).toContain("Hermes Kanban schedules retries");
  });

  it("explains a blocked task without a command", async () => {
    await show("BLOCKED", [attempt(1, "EXECUTION_FAILED")], { readOnly: true });
    expect(document.body.textContent).toContain("a blocked task gets no retry command");
    expect(document.body.textContent).not.toContain("-retry-1");
  });

  it("shows the hold and the ids for an UNKNOWN attempt, and no retry command", async () => {
    await show("FAILED", [attempt(1, "UNKNOWN")], { readOnly: true });
    const card = screen.getByRole("region", { name: "Current state and next step" });
    expect(card.getAttribute("data-tone")).toBe("unknown");
    expect(card.textContent).toContain("Attempt 1: outcome unknown. Do not retry.");
    expect(card.textContent).toContain("task-x");
    button("Copy: Attempt 1");
    expect(document.body.textContent).not.toContain("-retry-1");
  });

  it("shows the notice of a new task and announces a change of state", async () => {
    const view = render(<AnnouncerProvider>{panel({ initialNotice: { key: "console.created" }, refreshToken: 0 })}</AnnouncerProvider>);
    await flush();
    await answer("RECEIVED", []);
    expect(screen.getByRole("status").textContent).toContain("Task created.");
    expect(document.activeElement).toBe(document.body);
    expect(document.querySelector("[data-announcer=polite]")!.textContent).toBe("");
    view.rerender(<AnnouncerProvider>{panel({ initialNotice: { key: "console.created" }, refreshToken: 1 })}</AnnouncerProvider>);
    await flush();
    await answer("RUNNING", [attempt(1, "RUNNING")]);
    expect(document.querySelector("[data-announcer=polite]")!.textContent).toBe("Task state: Running");
  });
});

describe("a loaded task that is no longer found", () => {
  const outside = <button type="button">Outside</button>;
  const page = (refreshToken: number) => <AnnouncerProvider>{panel({ refreshToken })}{outside}</AnnouncerProvider>;

  it.each([["inside the task", true], ["elsewhere", false]])("is announced once, with the focus %s", async (_name, inside) => {
    const view = render(page(0));
    await flush();
    await answer("RUNNING", [attempt(1, "RUNNING")]);
    const focused = inside ? screen.getByLabelText("Continue this attempt") : button("Outside");
    act(() => focused.focus());
    const announced: (string | null)[] = [];
    const observer = new MutationObserver((records) => records.forEach((record) => record.addedNodes.forEach((node) => announced.push(node.textContent))));
    observer.observe(document.querySelector("[data-announcer=polite]")!, { childList: true });
    for (const refreshToken of [1, 2]) {
      view.rerender(page(refreshToken));
      await flush();
      queue.reply("GET", path, {}, 404);
      await flush();
      await advance(6_000);
    }
    observer.disconnect();
    expect(announced).toEqual(["Task not found"]);
    expect(document.activeElement).toBe(inside ? screen.getByRole("heading", { name: "Task not found" }) : button("Outside"));
  });
});

describe("sections", () => {
  const openSections = () => [...document.querySelectorAll<HTMLDetailsElement>("details.section")].filter((node) => node.open).map((node) => node.id);

  it("follow the verdict; all are open on a wide page", async () => {
    await show("FAILED", [attempt(1, "COMPLETED")]);
    expect(openSections()).toEqual(["task-attempts", "task-diff", "task-conversation", "task-events", "task-facts"]);
    expect(document.querySelector("[style]")).toBeNull();
  });

  it("open only the first one on a narrow page, never the diff, and keep the reader's choice", async () => {
    stubMatchMedia(false);
    const first = await show("SUCCEEDED", [attempt(1, "COMPLETED")], { headingLevel: 1, taskID: base.id });
    expect(screen.getByRole("heading", { level: 1 }).textContent).toBe("Acted task");
    expect(openSections()).toEqual([]);
    const facts = document.getElementById("task-facts") as HTMLDetailsElement;
    facts.open = true;
    fireEvent(facts, new Event("toggle"));
    first.unmount();
    await show("FAILED", [attempt(1, "EXECUTION_FAILED")]);
    expect(openSections()).toEqual(["task-attempts", "task-facts"]);
  });

  it("show the newest five messages in time order and the rest on request", async () => {
    render(panel());
    await flush();
    const messages = Array.from({ length: 7 }, (_, i) => ({ id: `m${i}`, role: i ? "user" : "robot", body: `body ${i}`, created_at: "2026-12-07T00:00:00Z" }));
    queue.reply("GET", `${path}/messages`, { messages });
    await answer("SUCCEEDED", []);
    const bodies = () => [...document.querySelectorAll(".conversation__message .user-text")].map((node) => node.textContent);
    expect(bodies()).toEqual(["body 2", "body 3", "body 4", "body 5", "body 6"]);
    await click("Show 2 earlier");
    expect(bodies()[0]).toBe("body 0");
    expect(document.activeElement?.textContent).toContain("robot");
  });
});

// An instruction whose reply was lost, and an attempt that replaced its own.
describe("an unconfirmed instruction of a replaced attempt", () => {
  const field = () => screen.getByLabelText("Continue this attempt") as HTMLTextAreaElement;
  const type = (value: string) => fireEvent.change(field(), { target: { value } });
  const turn = (state: string) => ({ id: "t1", task_id: base.id, attempt_id: "attempt-1", idempotency_key: "k", state });
  const turns = () => posts().filter((request) => request.url === `${path}/turns`);
  const running = [attempt(1, "RUNNING")];
  const replaced = [attempt(1, "CANCELLED"), attempt(2, "RUNNING")];
  const title = (number: number) => `Unconfirmed instruction for attempt ${number}`;
  const body = (number: number, latest: number) => `No confirmation: attempt ${number} may or may not have received this instruction. Attempt ${latest} is now the latest.`;
  const check = (number = 1) => `Check the instruction for attempt ${number}`;
  const block = (number = 1) => screen.queryByText(title(number))?.closest(".notice") ?? null;
  const spoken = () => document.querySelector("[data-announcer=polite]")!.textContent;
  const conversation = () => document.getElementById("task-conversation") as HTMLDetailsElement;
  const speaking = (props: Partial<TaskDetailProps> = {}) => <AnnouncerProvider>{panel(props)}</AnnouncerProvider>;

  async function sendAndLose(text = "go on") {
    type(text);
    await click("Send continuation");
    await lose("/turns");
  }
  async function cancelAndRetry() {
    await click("Cancel attempt 1…");
    await click("Yes, cancel attempt 1");
    queue.reply("POST", `${path}/cancellations`, cancelReply("CANCELLED", "SETTLED", "DONE"));
    await flush();
    await answer("CANCELLED", [attempt(1, "CANCELLED")]);
    await click("Retry");
    queue.reply("POST", `${path}/retry`, { task: { ...base, state: "RUNNING" }, attempt: attempt(2, "RUNNING") }, 201);
    await flush();
    await answer("RUNNING", replaced);
  }
  // The state after a lost send, with attempt 2 seen by a read.
  async function park(props: Partial<TaskDetailProps> = {}) {
    const view = await show("RUNNING", running, props);
    await sendAndLose();
    await answer("RUNNING", replaced);
    return view;
  }
  async function checkAnswered(state: string, status = 202) {
    await click(check());
    queue.reply("POST", `${path}/turns`, state ? turn(state) : { error: "no" }, status);
    await flush();
    await answer("RUNNING", replaced);
  }

  it("is set aside after a cancel and a retry, and the form writes to the new attempt", async () => {
    await show("RUNNING", running);
    await sendAndLose();
    await answer("RUNNING", running);
    expect(notices()).toEqual([expect.stringContaining("unknown: No confirmation: attempt 1 may or may not have received the instruction.")]);
    await cancelAndRetry();
    expect(block()!.getAttribute("data-tone")).toBe("unknown");
    expect(block()!.textContent).toContain(body(1, 2));
    expect(block()!.textContent).toContain("go on");
    expect(field().value).toBe("");
    expect(field().readOnly).toBe(false);
    type("now this");
    await click("Send continuation");
    const [first, second] = turns().map((request) => JSON.parse(request.body!));
    expect(second).toMatchObject({ attempt_id: "attempt-2", body: "now this" });
    expect(second.idempotency_key).not.toBe(first.idempotency_key);
    queue.reply("POST", `${path}/turns`, { ...turn("DELIVERED"), attempt_id: "attempt-2" });
    await flush();
    expect(block()).toBeTruthy();
    expect(pendingContinuationFor(base.id)?.parked).toHaveLength(1);
    expect(notices()).toContain("success: Delivered to attempt 2.");
  });

  it("is checked with the identical request and nothing else", async () => {
    await park();
    await click(check());
    expect(turns()).toHaveLength(2);
    expect(turns()[1].body).toBe(turns()[0].body);
    expect(JSON.parse(turns()[1].body!)).toMatchObject({ attempt_id: "attempt-1", body: "go on" });
    expect(posts()).toHaveLength(2);
    // Under way: a second click sends nothing, and the form is not the one sending.
    expect(button(check()).getAttribute("aria-busy")).toBe("true");
    await click(check());
    expect(turns()).toHaveLength(2);
    button("Send continuation");
  });

  it.each([
    ["UNKNOWN", "unknown: The Controller's record for attempt 1 says the delivery outcome is unknown.", true],
    ["PENDING", "pending: Accepted for attempt 1, not delivered yet.", false],
    ["LATER", "pending: Attempt 1Continuation status: LATER.", false],
  ])("stays set aside when the check answers %s", async (state, text, focused) => {
    await park();
    await checkAnswered(state);
    expect(block()!.textContent).toContain(body(1, 2));
    expect(notices()).toHaveLength(2);
    expect(notices()[1]).toBe(text);
    expect(document.activeElement?.classList.contains("notice")).toBe(focused);
    expect(field().value).toBe("");
    expect(field().readOnly).toBe(false);
    expect(document.querySelector('.notice[data-tone="success"], .notice[data-tone="danger"]')).toBeNull();
    await click(check());
    expect(turns()[2].body).toBe(turns()[0].body);
  });

  it("stays set aside when the check is lost", async () => {
    await park();
    await checkAnswered("", 503);
    expect(notices()).toEqual([expect.stringContaining(title(1)), expect.stringMatching(/^unknown: No confirmation: attempt 1 .*503 unavailable$/)]);
    expect(document.activeElement?.classList.contains("notice")).toBe(true);
    expect(field().value).toBe("");
    button(check());
  });

  it("leaves with a delivery, and does not touch a draft with the identical text", async () => {
    await park();
    type("go on");
    button(check()).focus();
    await checkAnswered("DELIVERED", 200);
    expect(block()).toBeNull();
    expect(notices()).toEqual(["success: Delivered to attempt 1."]);
    expect(field().value).toBe("go on");
    expect(field().readOnly).toBe(false);
    expect(pendingContinuationFor(base.id)).toEqual({ draft: "go on" });
    // Its button is gone, the focus is not.
    expect(document.activeElement).not.toBe(document.body);
  });

  it.each([
    ["REJECTED", 200, "danger: Refused: attempt 1 did not receive this instruction, although the conversation may still list it."],
    ["", 409, "danger: Refused: attempt 1 did not receive this instruction, although the conversation may still list it.409 conflict"],
    ["", 404, "danger: Attempt 1The requested task was not found.404 not-found"],
    ["", 413, "danger: Attempt 1"],
  ])("leaves with a refusal (%s %s), and the text is not put into the form", async (state, status, text) => {
    await park();
    await checkAnswered(state, status);
    expect(block()).toBeNull();
    expect(notices()).toEqual([expect.stringContaining(text)]);
    expect(document.activeElement?.classList.contains("notice")).toBe(true);
    expect(field().value).toBe("");
    expect(pendingContinuationFor(base.id)).toBeUndefined();
  });

  it.each([
    ["access_session_required", 401, false],
    ["intake_paused", 503, true],
    ["rate_limited", 429, false],
  ])("stays when the refusal %s says nothing about the request", async (error, status, modeRead) => {
    const onModeChanged = vi.fn();
    await park({ onModeChanged });
    await click(check());
    queue.reply("POST", `${path}/turns`, { error }, status);
    await flush();
    expect(block()).toBeTruthy();
    expect(notices()).toHaveLength(2);
    expect(onModeChanged).toHaveBeenCalledTimes(modeRead ? 1 : 0);
    expect(field().value).toBe("");
    // The stored record can still be read.
    await click(check());
    expect(turns()).toHaveLength(3);
    expect(turns()[2].body).toBe(turns()[0].body);
  });

  it("still holds the form when a check of its request is rate limited", async () => {
    await show("RUNNING", running);
    await sendAndLose();
    await answer("RUNNING", running);
    await click("Check the same instruction");
    queue.reply("POST", `${path}/turns`, { error: "rate_limited" }, 429);
    await flush();
    expect(field().readOnly).toBe(true);
    expect(field().value).toBe("go on");
    expect(notices()).toEqual([expect.stringContaining("429 request")]);
    await click("Check the same instruction");
    expect(turns()[2].body).toBe(turns()[0].body);
  });

  it.each([
    ["intake_paused", 503],
    ["rate_limited", 429],
  ])("stays when it was set aside during its first send, which was then refused with %s", async (error, status) => {
    const view = await show("RUNNING", running, { refreshToken: 0 });
    type("go on");
    await click("Send continuation");
    view.rerender(panel({ refreshToken: 1 }));
    await flush();
    await answer("RUNNING", replaced);
    queue.reply("POST", `${path}/turns`, { error }, status);
    await flush();
    expect(block()).toBeTruthy();
    expect(pendingContinuationFor(base.id)?.parked).toHaveLength(1);
  });

  it.each([["DELIVERED"], ["REJECTED"]])("leaves another request alone when one of two is settled as %s", async (state) => {
    await park();
    await sendAndLose("second");
    const three = [attempt(1, "CANCELLED"), attempt(2, "CANCELLED"), attempt(3, "RUNNING")];
    await answer("RUNNING", three);
    const second = pendingContinuationFor(base.id)!.parked![1];
    await click(check(1));
    queue.reply("POST", `${path}/turns`, turn(state));
    await flush();
    await answer("RUNNING", three);
    expect(block(1)).toBeNull();
    expect(block(2)!.textContent).toContain("second");
    expect(pendingContinuationFor(base.id)?.parked).toEqual([second]);
    await click(check(2));
    expect(turns()[3].body).toBe(turns()[1].body);
  });

  it.each([
    ["rate_limited", 429, "lost"],
    ["rate_limited", 429, "UNKNOWN"],
    ["intake_paused", 503, "lost"],
    ["intake_paused", 503, "UNKNOWN"],
    ["access_session_required", 401, "lost"],
    ["conflict", 409, "lost"],
  ])("is made of a request that was refused with %s (%s) and sent again, when the second answer is %s", async (error, status, second) => {
    const view = await show("RUNNING", running, { refreshToken: 0 });
    type("go on");
    await click("Send continuation");
    queue.reply("POST", `${path}/turns`, { error }, status);
    await flush();
    await answer("RUNNING", running);
    expect(field().readOnly).toBe(false);
    await click("Send continuation");
    if (second === "lost") await lose("/turns");
    else queue.reply("POST", `${path}/turns`, turn(second), 202);
    await flush();
    await answer("RUNNING", running);
    expect(field().readOnly).toBe(true);
    noButton("Send continuation");
    // The next refusal is no longer the first answer.
    await click("Check the same instruction");
    queue.reply("POST", `${path}/turns`, { error: "rate_limited" }, 429);
    await flush();
    expect(field().readOnly).toBe(true);
    view.rerender(panel({ refreshToken: 1 }));
    await flush();
    await answer("RUNNING", replaced);
    expect(block()!.textContent).toContain("go on");
    await click(check());
    expect(turns()).toHaveLength(4);
    expect(new Set(turns().map((request) => request.body)).size).toBe(1);
  });

  it("is not settled by a late refusal of one request while another one was lost", async () => {
    const first = await show("RUNNING", running);
    type("go on");
    await click("Send continuation");
    const [sent] = queue.pending("POST", `${path}/turns`);
    first.unmount();
    await show("RUNNING", running);
    await click("Check the same instruction");
    queue.pending("POST", `${path}/turns`)[1].reject(new TypeError("offline"));
    await flush();
    sent.resolve(new Response(JSON.stringify({ error: "rate_limited" }), { status: 429 }));
    await flush();
    expect(field().readOnly).toBe(true);
    await answer("RUNNING", replaced);
    expect(block()).toBeTruthy();
  });

  it("is made of a request that was accepted but not delivered", async () => {
    await show("RUNNING", running);
    type("go on");
    await click("Send continuation");
    queue.reply("POST", `${path}/turns`, turn("PENDING"), 202);
    await flush();
    await answer("RUNNING", replaced);
    expect(block()!.textContent).toContain("go on");
    expect(field().value).toBe("");
    await click(check());
    expect(turns()[1].body).toBe(turns()[0].body);
  });

  it("is not made of a request that was answered REJECTED", async () => {
    await show("RUNNING", running);
    type("go on");
    await click("Send continuation");
    queue.reply("POST", `${path}/turns`, turn("REJECTED"));
    await flush();
    await answer("RUNNING", running);
    await cancelAndRetry();
    expect(block()).toBeNull();
    expect(pendingContinuationFor(base.id)?.parked).toBeUndefined();
    expect(field().value).toBe("go on");
    expect(field().readOnly).toBe(false);
  });

  it("keeps the result of a check when the form sends something later", async () => {
    await park();
    await checkAnswered("REJECTED", 200);
    type("next");
    await click("Send continuation");
    queue.reply("POST", `${path}/turns`, { ...turn("DELIVERED"), attempt_id: "attempt-2" });
    await flush();
    expect(notices()).toEqual([expect.stringContaining("danger: Refused: attempt 1"), "success: Delivered to attempt 2."]);
  });

  it("is not set aside while its attempt is the latest one, also after that attempt has ended", async () => {
    await show("RUNNING", running);
    await sendAndLose();
    for (const [state, attempts] of [["RUNNING", running], ["CANCELLED", [attempt(1, "CANCELLED")]], ["RUNNING", [attempt(2, "RUNNING")]]] as const) {
      await answer(state, [...attempts]);
      expect(block()).toBeNull();
      expect(field().readOnly).toBe(true);
      expect(field().value).toBe("go on");
      noButton("Send continuation");
      button("Check the same instruction");
      expect(pendingContinuationFor(base.id)?.parked).toBeUndefined();
      await click("Check the same instruction");
      expect(turns().every((request) => request.body === turns()[0].body)).toBe(true);
      await lose("/turns");
    }
  });

  it("explains a locked form after a task switch, without focus or a live role", async () => {
    const view = await show("RUNNING", running);
    await sendAndLose();
    await answer("RUNNING", running);
    view.rerender(panel({ taskID: "task-y" }));
    await flush();
    view.rerender(panel({ refreshToken: 1 }));
    await flush();
    await answer("RUNNING", running);
    expect(field().readOnly).toBe(true);
    expect(notices()).toEqual(["unknown: No confirmation: attempt 1 may or may not have received the instruction. Checking sends the same request again."]);
    const notice = document.querySelector(".notice")!;
    expect(notice.closest("[role=status], [role=alert], [aria-live]")).toBeNull();
    expect(document.activeElement).toBe(document.body);
    view.rerender(panel({ refreshToken: 2 }));
    await flush();
    await answer("RUNNING", running);
    expect(document.querySelector(".notice")).toBe(notice);
  });

  it("does not call the first send unconfirmed while it is under way", async () => {
    await show("RUNNING", running);
    type("go on");
    await click("Send continuation");
    expect(notices()).toEqual([]);
  });

  it("is still set aside after a task switch, and is not announced again", async () => {
    const view = render(speaking());
    await flush();
    await answer("RUNNING", running);
    await sendAndLose();
    await answer("RUNNING", replaced);
    view.unmount();
    render(speaking());
    await flush();
    await answer("RUNNING", replaced);
    expect(block()!.textContent).toContain(body(1, 2));
    expect(block()!.closest("[role=status], [role=alert], [aria-live]")).toBeNull();
    expect(spoken()).toBe("");
    expect(document.activeElement).toBe(document.body);
  });

  it("is announced once when it is set aside, and the focus stays in the form", async () => {
    const view = render(speaking({ refreshToken: 0 }));
    await flush();
    await answer("RUNNING", running);
    await sendAndLose();
    await answer("RUNNING", running);
    field().focus();
    const focused = field();
    const announced = vi.fn();
    const observer = new MutationObserver((records) => records.forEach((record) => record.addedNodes.forEach((node) => announced(node.textContent))));
    observer.observe(document.querySelector("[data-announcer=polite]")!, { childList: true });
    for (const refreshToken of [1, 2]) {
      view.rerender(speaking({ refreshToken }));
      await flush();
      await answer("RUNNING", replaced);
      await advance(6_000);
    }
    expect(announced.mock.calls.filter(([text]) => text === title(1))).toHaveLength(1);
    observer.disconnect();
    expect(document.activeElement).toBe(focused);
    expect(field()).toBe(focused);
  });

  it("does not drop the focus when the form goes away with it", async () => {
    await show("RUNNING", running);
    await sendAndLose();
    button("Check the same instruction").focus();
    await answer("RUNNING", [attempt(1, "CANCELLED"), attempt(2, "UNKNOWN")]);
    expect(screen.queryByLabelText("Continue this attempt")).toBeNull();
    // The block does not need the form.
    expect(block()).toBeTruthy();
    expect(conversation().contains(document.activeElement)).toBe(true);
  });

  it("is unlocked and removed without a user action by a reply for a panel that has gone", async () => {
    const first = await show("RUNNING", running);
    type("go on");
    await click("Send continuation");
    first.unmount();
    await show("RUNNING", running);
    expect(field().readOnly).toBe(true);
    queue.reply("POST", `${path}/turns`, turn("DELIVERED"));
    await flush();
    expect(field().readOnly).toBe(false);
    expect(field().value).toBe("");
    expect(notices()).toEqual([]);
    expect(pendingContinuationFor(base.id)).toBeUndefined();
  });

  it.each([
    ["PENDING", true, "Check the same instruction"],
    ["REJECTED", false, "Send continuation"],
  ])("after a late %s for a panel that has gone, holds the form: %s", async (state, held, submit) => {
    const first = await show("RUNNING", running);
    type("go on");
    await click("Send continuation");
    first.unmount();
    await show("RUNNING", running);
    expect(field().readOnly).toBe(true);
    queue.reply("POST", `${path}/turns`, turn(state));
    await flush();
    expect(field().readOnly).toBe(held);
    expect(field().value).toBe("go on");
    button(submit);
  });

  it("says that a late delivery removed the block, and keeps the focus and the open section", async () => {
    stubMatchMedia(false);
    const first = await show("RUNNING", running);
    type("go on");
    await click("Send continuation");
    first.unmount();
    await show("FAILED", [attempt(1, "CANCELLED"), attempt(2, "EXECUTION_FAILED")]);
    button(check()).focus();
    queue.reply("POST", `${path}/turns`, turn("DELIVERED"));
    await flush();
    expect(block()).toBeNull();
    expect(notices()).toEqual(["success: Delivered to attempt 1."]);
    expect(document.querySelector(".notice")!.closest("[role=status]")).toBeTruthy();
    expect(conversation().open).toBe(true);
    // An empty element is not displayed and could not take the focus.
    expect(document.activeElement).toBe(document.querySelector(".conversation__requests"));
    expect(document.activeElement!.childElementCount).toBe(1);
  });

  it("withdraws the result of a lost check when a late delivery settles the request", async () => {
    const first = await show("RUNNING", running);
    type("go on");
    await click("Send continuation");
    const [sent] = queue.pending("POST", `${path}/turns`);
    first.unmount();
    await show("RUNNING", replaced);
    await click(check());
    queue.pending("POST", `${path}/turns`)[1].reject(new TypeError("offline"));
    await flush();
    expect(notices()[1]).toContain("unknown: No confirmation: attempt 1");
    sent.resolve(new Response(JSON.stringify(turn("DELIVERED")), { status: 200 }));
    await flush();
    expect(notices()).toEqual(["success: Delivered to attempt 1."]);
  });

  it("does not bring back the result of a lost check that was settled while the task was not found", async () => {
    const first = await show("RUNNING", running);
    type("go on");
    await click("Send continuation");
    const [sent] = queue.pending("POST", `${path}/turns`);
    first.unmount();
    const view = await show("RUNNING", replaced, { refreshToken: 0 });
    await click(check());
    queue.pending("POST", `${path}/turns`)[1].reject(new TypeError("offline"));
    await flush();
    queue.reply("GET", path, {}, 404);
    await flush();
    sent.resolve(new Response(JSON.stringify(turn("DELIVERED")), { status: 200 }));
    await flush();
    await answer("RUNNING", replaced);
    view.rerender(panel({ refreshToken: 1 }));
    await flush();
    await answer("RUNNING", replaced);
    expect(field().value).toBe("");
    expect(notices()).toEqual([]);
  });

  it("is removed from the list by a late delivery, but stays with any other late reply", async () => {
    for (const [state, left] of [["REJECTED", 1], ["PENDING", 1], ["DELIVERED", 0]] as const) {
      resetPendingContinuations();
      const first = await show("RUNNING", running);
      type("go on");
      await click("Send continuation");
      first.unmount();
      const second = await show("RUNNING", replaced);
      expect(block()).toBeTruthy();
      type("go on");
      queue.reply("POST", `${path}/turns`, turn(state));
      await flush();
      expect(notices()).toEqual([left ? expect.stringContaining(title(1)) : "success: Delivered to attempt 1."]);
      expect(pendingContinuationFor(base.id)?.parked ?? []).toHaveLength(left);
      expect(field().value).toBe("go on");
      second.unmount();
    }
  });

  it("shows no unconfirmed result for a request that a late delivery has settled meanwhile", async () => {
    for (const attempts of [running, replaced]) {
      const first = await show("RUNNING", running);
      type("go on");
      await click("Send continuation");
      first.unmount();
      const second = await show("RUNNING", attempts);
      await click(attempts === running ? "Check the same instruction" : check());
      queue.reply("POST", `${path}/turns`, turn("DELIVERED"));
      await flush();
      await lose("/turns");
      expect(notices()).toEqual(attempts === running ? [] : ["success: Delivered to attempt 1."]);
      expect(field().readOnly).toBe(false);
      expect(field().value).toBe("");
      second.unmount();
    }
  });

  it("settles a request that was set aside while its own reply was under way", async () => {
    const view = await show("RUNNING", running, { refreshToken: 0 });
    type("go on");
    await click("Send continuation");
    view.rerender(panel({ refreshToken: 1 }));
    await flush();
    await answer("RUNNING", replaced);
    expect(block()).toBeTruthy();
    queue.reply("POST", `${path}/turns`, turn("PENDING"), 202);
    await flush();
    expect(notices()).toEqual([expect.stringContaining(title(1)), "pending: Accepted for attempt 1, not delivered yet."]);
    expect(field().value).toBe("");
  });

  it("has no control in read-only mode, and a reason while intake is paused", async () => {
    const view = await park();
    view.rerender(panel({ readOnly: true }));
    expect(block()!.textContent).toContain("go on");
    expect(block()!.querySelector("button")).toBeNull();
    noButton(/instruction/);
    expect(screen.queryByRole("textbox")).toBeNull();
    view.rerender(panel({ intakePaused: true }));
    expect(button(check()).getAttribute("aria-disabled")).toBe("true");
    expect(document.getElementById(button(check()).getAttribute("aria-describedby")!)!.textContent).toBe("Task intake is paused, so the Controller refuses this for now.");
    await click(check());
    expect(turns()).toHaveLength(1);
  });

  it("opens the conversation of a narrow page, also in read-only mode", async () => {
    stubMatchMedia(false);
    const failed = [attempt(1, "CANCELLED"), attempt(2, "EXECUTION_FAILED")];
    savePendingContinuation(base.id, { draft: "go on", intent: { taskID: base.id, attemptID: "attempt-1", body: "go on", key: "k-1" } });
    const view = await show("FAILED", failed);
    expect(block()).toBeTruthy();
    expect(conversation().open).toBe(true);
    view.rerender(panel({ readOnly: true }));
    expect(conversation().open).toBe(true);
    view.rerender(panel());
    await click(check());
    queue.reply("POST", `${path}/turns`, turn("DELIVERED"));
    await flush();
    expect(block()).toBeNull();
    // The result is not hidden with it.
    expect(conversation().open).toBe(true);
  });

  it("shows two of them oldest first, without a duplicate id, and leaves Ctrl+Enter to the form", async () => {
    await park();
    await sendAndLose("second");
    await answer("RUNNING", [attempt(1, "CANCELLED"), attempt(2, "CANCELLED"), attempt(3, "RUNNING")]);
    expect(notices()).toEqual([expect.stringContaining(title(1)), expect.stringContaining(title(2))]);
    expect(block(1)!.textContent).toContain(body(1, 3));
    expect(block(2)!.textContent).toContain(body(2, 3));
    const ids = [...document.querySelectorAll("[id]")].map((node) => node.id);
    expect(new Set(ids).size).toBe(ids.length);
    fireEvent.keyDown(button(check(2)), { key: "Enter", ctrlKey: true });
    expect(turns()).toHaveLength(2);
    type("third");
    fireEvent.keyDown(field(), { key: "Enter", ctrlKey: true });
    await flush();
    expect(JSON.parse(turns()[2].body!)).toMatchObject({ attempt_id: "attempt-3", body: "third" });
    await lose("/turns");
    await click(check(2));
    expect(turns()[3].body).toBe(turns()[1].body);
    expect(pendingContinuationFor(base.id)?.parked?.map((intent) => intent.body)).toEqual(["go on", "second"]);
  });
});
