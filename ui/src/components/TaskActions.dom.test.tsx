// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { TaskDetailProps } from "../contracts";
import { installBrowserFakes, stubMatchMedia, type FetchQueue } from "../test/harness";
import { AnnouncerProvider } from "../ui/Announcer";
import TaskDetail, { pendingContinuationFor, resetPendingContinuations } from "./TaskDetail";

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
    ["PENDING", 202, "pending: Accepted, not delivered yet.", "go on", false],
    ["REJECTED", 200, "danger: Refused: the attempt did not receive this instruction", "go on", false],
    ["UNKNOWN", 202, "unknown: No confirmation", "go on", true],
    ["PARKED", 202, "pending: Continuation status: PARKED.", "go on", true],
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
