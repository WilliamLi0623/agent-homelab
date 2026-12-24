// @vitest-environment jsdom
// What the shell says about its data: loading, empty, failed, old and unknown
// are different things. The task view is a stand-in for contracts.ts.
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { createElement } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../App";
import { DETAIL_HEADING_ID, type TaskDetailProps } from "../contracts";
import { installBrowserFakes, type FetchQueue } from "../test/harness";
import type { Task, TaskState } from "../types";

const detail = vi.hoisted(() => ({ props: undefined as TaskDetailProps | undefined }));
vi.mock("../components/TaskDetail", () => ({
  default: function TaskDetailStub(props: TaskDetailProps) {
    detail.props = props;
    return createElement("h2", { id: DETAIL_HEADING_ID, tabIndex: -1 }, props.seed?.objective ?? props.taskID);
  },
}));

const TASKS = "/ui/api/tasks";
const STATUS = "/ui/api/status";
const task = (id: string, state: TaskState, extra: Partial<Task> = {}): Task => ({ id, repository: "owner/alpha", base_ref: "main", objective: `Objective ${id}`, execution_class: "worker", state, ...extra });
const status = { controller: "ok", tasks: 1, intake_paused: false, read_only: true };
const expired = { error: "access_session_required" };

let queue: FetchQueue;
beforeEach(() => {
  vi.useFakeTimers();
  detail.props = undefined;
  localStorage.clear();
  queue = installBrowserFakes();
});
afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  window.history.replaceState(null, "", "/");
});

async function flush() {
  await act(async () => { for (let i = 0; i < 6; i++) await Promise.resolve(); });
}
async function advance(ms: number) {
  await act(async () => { await vi.advanceTimersByTimeAsync(ms); });
}
async function reply(url: string, value: unknown, code = 200, method = "GET") {
  queue.reply(method, url, value, code);
  await flush();
}
async function open(uiStatus: unknown = status, tasks: Task[] = [task("t-1", "FAILED")]) {
  render(<App />);
  await flush();
  await reply(STATUS, uiStatus);
  await reply(TASKS, { tasks });
}
const text = () => document.body.textContent ?? "";
const chips = () => screen.getAllByRole("button", { pressed: undefined }).filter((el) => el.classList.contains("chip")).map((el) => el.textContent);
const row = (id: string) => document.querySelector<HTMLElement>(`[data-row="${id}"]`);
const reloads = () => screen.queryAllByRole("button", { name: "Reload page" });

describe("reading the list", () => {
  it("shows neither an empty text nor a zero while loading or beside an error, and recovers by itself", async () => {
    render(<App />);
    await flush();
    expect(screen.getByText("Loading tasks…")).toBeTruthy();
    const dashes = ["Needs attention –", "In progress –", "Finished –", "All states –"];
    expect(chips()).toEqual(dashes);
    await reply(TASKS, {}, 503);
    const alert = screen.getByRole("alert");
    expect(alert.textContent).toContain("Tasks could not be loaded");
    expect(alert.textContent).toContain("503 unavailable");
    expect(screen.getAllByRole("button", { name: "Try again" })).toHaveLength(1);
    expect(chips()).toEqual(dashes);
    expect(text()).not.toMatch(/No tasks|Nothing in the loaded list|match the current filters/);
    await advance(15_000);
    await reply(TASKS, { tasks: [] });
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.getByText(/No tasks recorded yet/)).toBeTruthy();
    expect(chips()).toEqual(["Needs attention 0", "In progress 0", "Finished 0", "All states 0"]);
  });

  it("changes one line after one failed poll, shows the bar after two, and announces the recovery", async () => {
    await open();
    expect(text()).toContain("Updated now");
    await advance(15_000);
    await reply(TASKS, {}, 503);
    expect(text()).toContain("Last check failed. Data from");
    expect(row("t-1")).toBeTruthy();
    expect(screen.queryByRole("region", { name: /Not live/ })).toBeNull();
    await advance(15_000);
    queue.take("GET", TASKS).reject(new TypeError("offline"));
    await flush();
    const bar = screen.getByRole("region", { name: "Not live: the Controller cannot be reached" });
    expect(bar.textContent).toContain("Everything below is from");
    expect(row("t-1")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    await reply(TASKS, { tasks: [task("t-1", "FAILED")] });
    expect(screen.queryByRole("region", { name: /Not live/ })).toBeNull();
    expect(document.querySelector('[data-announcer="polite"]')?.textContent).toBe("Not live: the Controller cannot be reached Up to date again.");
    expect(text()).not.toContain("Last check failed");
  });

  it("reports an expired sign-in within one poll, with one Reload button, and a later 503 does not replace it", async () => {
    await open();
    await advance(15_000);
    await reply(TASKS, expired, 401);
    expect(screen.getByRole("region", { name: "Your sign-in expired" })).toBeTruthy();
    expect(reloads()).toHaveLength(1);
    await advance(15_000);
    await reply(TASKS, {}, 503);
    expect(screen.getByRole("region", { name: "Your sign-in expired" })).toBeTruthy();
    expect(reloads()).toHaveLength(1);
    await advance(15_000);
    await reply(TASKS, { tasks: [task("t-1", "FAILED")] });
    expect(reloads()).toHaveLength(0);
  });

  it("shows one Reload button when only the open task could be read", async () => {
    window.history.replaceState(null, "", "#task=t-1");
    render(<App />);
    await flush();
    act(() => detail.props!.onHealth!({ source: "detail", type: "success", at: Date.now() }));
    await reply(TASKS, expired, 401);
    expect(screen.getByText("Tasks could not be loaded")).toBeTruthy();
    expect(reloads()).toHaveLength(1);
  });

  it("does not let an older poll turn back a row that the task view has just read", async () => {
    await open(status, [task("t-1", "RUNNING")]);
    await advance(15_000);
    act(() => detail.props!.onTaskChanged(task("t-1", "SUCCEEDED")));
    expect(row("t-1")!.textContent).toContain("Succeeded");
    await reply(TASKS, { tasks: [task("t-1", "RUNNING")] });
    expect(row("t-1")!.textContent).toContain("Succeeded");
    expect(detail.props!.listState).toBe("SUCCEEDED");
    // The next poll started later and counts again.
    await advance(15_000);
    await reply(TASKS, { tasks: [task("t-1", "RUNNING")] });
    expect(detail.props!.listState).toBe("RUNNING");
  });

  it("drops a slow poll that a newer one has overtaken", async () => {
    await open(status, [task("t-1", "RUNNING")]);
    await advance(30_000);
    const [slow, fast] = queue.pending("GET", TASKS);
    fast.resolve(new Response(JSON.stringify({ tasks: [task("t-1", "SUCCEEDED")] })));
    await flush();
    slow.resolve(new Response("{}", { status: 503 }));
    await flush();
    expect(row("t-1")!.textContent).toContain("Succeeded");
    expect(text()).not.toContain("Last check failed");
  });

  it("names the reason of a stopped task and how many running tasks were checked; a failed check is silent", async () => {
    await open(status, [task("t-3", "RUNNING"), task("t-2", "RUNNING"), task("t-1", "FAILED"), task("t-0", "BLOCKED")]);
    expect(text()).toContain("Checked 0 of 2 running tasks");
    await advance(600);
    // t-0 is the open task: its own view reads the attempts.
    await reply(`${TASKS}/t-1/attempts`, { attempts: [{ id: "a", number: 1, model_profile: "worker", state: "EXECUTION_FAILED", failure_code: "setup_failed", failure_detail: "source.fetch/git_exit:128" }] });
    expect(row("t-1")!.textContent).toContain("Git exited with code 128");
    await reply(`${TASKS}/t-2/attempts`, { attempts: [{ id: "a", number: 1, model_profile: "worker", state: "UNKNOWN" }] });
    expect(row("t-2")!.textContent).toContain("Attempt outcome unknown");
    expect(row("t-2")!.closest("section")!.getAttribute("aria-labelledby")).toBe("task-group-attention");
    expect(chips()).toEqual(["Needs attention 3", "In progress 1", "Finished 0", "All states 4"]);
    await reply(`${TASKS}/t-3/attempts`, {}, 503);
    expect(text()).toContain("Checked 1 of 2 running tasks");
    expect(text()).not.toContain("Last check failed");
    expect(screen.queryByRole("region", { name: /Not live/ })).toBeNull();
  });

  it("labels a retried task and folds old failures, which still count", async () => {
    const long = "2020-01-01T00:00:00Z";
    await open(status, [task("t-old", "FAILED", { created_at: long }), task("t-done", "FAILED", { idempotency_key: "card-1", created_at: long }), task("t-2", "BLOCKED", { idempotency_key: "card-1-retry-1", created_at: long })]);
    expect(row("t-done")!.textContent).toContain("Already retried");
    expect(chips()).toEqual(["Needs attention 2", "In progress 0", "Finished 1", "All states 3"]);
    expect(row("t-old")).toBeNull();
    const fold = screen.getByText("1 created more than 7 days ago").closest("details")!;
    fold.open = true;
    await flush();
    fireEvent(fold, new Event("toggle"));
    expect(row("t-old")).toBeTruthy();
  });
});

describe("mode and intake", () => {
  it("retries the status with every list tick until it answers, then once a minute", async () => {
    render(<App />);
    await flush();
    await reply(STATUS, {}, 503);
    await reply(TASKS, { tasks: [] });
    const asked = () => queue.requests.filter((request) => request.url === STATUS).length;
    expect(screen.getByText("Read-only (not confirmed)")).toBeTruthy();
    expect(screen.getByText(/mode could not be read/)).toBeTruthy();
    await advance(15_000);
    expect(asked()).toBe(2);
    expect(screen.queryByRole("button", { name: "New task" })).toBeNull();
    await reply(STATUS, { ...status, read_only: false, toolchains: ["go"] });
    expect(screen.getByRole("button", { name: "New task" })).toBeTruthy();
    expect(screen.queryByText(/^Read-only(?: \(|$)/)).toBeNull();
    await advance(45_000);
    expect(asked()).toBe(2);
    await advance(15_000);
    expect(asked()).toBe(3);
    // The mode follows the server without a page load.
    await reply(STATUS, { ...status, intake_paused: true });
    expect(screen.queryByRole("button", { name: "New task" })).toBeNull();
    expect(screen.getByText("Read-only")).toBeTruthy();
    expect(screen.getByText("Intake paused")).toBeTruthy();
  });

  it("stays read-only when the status does not say read_only: false", async () => {
    await open({ controller: "ok", tasks: 0, intake_paused: false });
    expect(screen.queryByRole("button", { name: "New task" })).toBeNull();
    expect(detail.props!.readOnly).toBe(true);
  });

  it("reads the status again when the task view reports a changed mode", async () => {
    await open({ ...status, read_only: false });
    expect(queue.pending("GET", STATUS)).toHaveLength(0);
    act(() => { detail.props!.onModeChanged!(); });
    await reply(STATUS, { ...status, intake_paused: true });
    expect(detail.props).toMatchObject({ readOnly: true, intakePaused: true });
  });
});

describe("creating a task", () => {
  const objective = () => screen.getByLabelText("Objective") as HTMLTextAreaElement;
  const submitButton = () => screen.getByRole("button", { name: "Submit task" });
  const posts = () => queue.requests.filter((request) => request.method === "POST");
  async function openForm(uiStatus: unknown = { ...status, read_only: false }) {
    await open(uiStatus);
    fireEvent.click(screen.getByRole("button", { name: "New task" }));
    await flush();
    await reply(STATUS, uiStatus);
    fireEvent.change(screen.getByLabelText("Repository"), { target: { value: "owner/repo" } });
    fireEvent.change(objective(), { target: { value: "do it" } });
  }
  const before = (a: Element, b: Element) => Boolean(a.compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING);
  const focusedNotice = () => document.activeElement!.closest(".notice")!;

  it("opens the created task with its notice and focus on its heading", async () => {
    await openForm();
    fireEvent.click(submitButton());
    fireEvent.click(screen.getByRole("button", { name: "Submitting…" }));
    await flush();
    expect(posts()).toHaveLength(1);
    await reply(TASKS, { task: task("t-new", "RECEIVED") }, 201, "POST");
    expect(window.location.hash).toBe("#task=t-new");
    expect(row("t-new")!.getAttribute("aria-current")).toBe("true");
    expect(detail.props).toMatchObject({ taskID: "t-new", initialNotice: { key: "console.created" } });
    expect(document.activeElement?.id).toBe(DETAIL_HEADING_ID);
    // A list read that started before the create cannot remove the row.
    await advance(15_000);
    await reply(TASKS, { tasks: [task("t-1", "FAILED"), task("t-new", "RECEIVED")] });
    fireEvent.click(row("t-1")!);
    await flush();
    expect(detail.props!.initialNotice).toBeUndefined();
    // Old news by then: the task may have been started since.
    fireEvent.click(row("t-new")!);
    await flush();
    expect(detail.props).toMatchObject({ taskID: "t-new" });
    expect(detail.props!.initialNotice).toBeUndefined();
  });

  it("shows a refusal between the form and its button, focused, and keeps the text", async () => {
    await openForm();
    fireEvent.click(submitButton());
    await flush();
    await reply(TASKS, { error: "upstream says no" }, 400, "POST");
    expect(focusedNotice().textContent).toContain("Not submitted");
    expect(focusedNotice().textContent).toContain("400 request");
    expect(focusedNotice().getAttribute("data-tone")).toBe("danger");
    expect(text()).not.toContain("upstream says no");
    expect(before(objective(), focusedNotice()) && before(focusedNotice(), submitButton())).toBe(true);
    expect(objective().value).toBe("do it");
  });

  it("puts a request that is too large on the field", async () => {
    await openForm();
    fireEvent.click(submitButton());
    await flush();
    await reply(TASKS, {}, 413, "POST");
    expect(document.activeElement).toBe(objective());
    expect(objective().getAttribute("aria-invalid")).toBe("true");
    expect(document.querySelector(".new-task .notice")).toBeNull();
  });

  it("calls a lost reply unconfirmed, never a success, and says when an edit makes it a new request", async () => {
    await openForm();
    fireEvent.click(submitButton());
    await flush();
    queue.take("POST", TASKS).reject(new TypeError("Failed to fetch"));
    await flush();
    expect(focusedNotice().getAttribute("data-tone")).toBe("unknown");
    expect(focusedNotice().textContent).toContain("Not confirmed: the task may already exist");
    expect(text()).not.toContain("this is now a new request");
    fireEvent.change(objective(), { target: { value: "do it differently" } });
    expect(document.getElementById(objective().getAttribute("aria-describedby")!)?.textContent).toContain("this is now a new request");
    fireEvent.change(objective(), { target: { value: "do it" } });
    expect(text()).not.toContain("this is now a new request");
  });

  it("brings the form back when a submission fails after it was closed", async () => {
    await openForm();
    fireEvent.click(submitButton());
    await flush();
    fireEvent.click(screen.getByRole("button", { name: "Close" }));
    await flush();
    expect(screen.queryByLabelText("Objective")).toBeNull();
    queue.take("POST", TASKS).reject(new TypeError("Failed to fetch"));
    await flush();
    expect(text()).toContain("Not confirmed: the task may already exist");
    expect(objective().value).toBe("do it");
  });

  it("does not submit while intake is paused, keeps the draft and can check again", async () => {
    const paused = { ...status, read_only: false, intake_paused: true };
    await openForm(paused);
    expect(submitButton().getAttribute("aria-disabled")).toBe("true");
    fireEvent.click(submitButton());
    fireEvent.submit(objective().form!);
    fireEvent.keyDown(objective(), { key: "Enter", ctrlKey: true });
    await flush();
    expect(posts()).toHaveLength(0);
    screen.getByRole("button", { name: "Check again" }).focus();
    fireEvent.click(screen.getByRole("button", { name: "Check again" }));
    await reply(STATUS, { ...paused, intake_paused: false });
    expect(submitButton().getAttribute("aria-disabled")).toBeNull();
    expect(document.activeElement).toBe(submitButton());
    expect(objective().value).toBe("do it");
  });

  it("learns about a pause from the refusal itself", async () => {
    await openForm();
    fireEvent.click(submitButton());
    await flush();
    await reply(TASKS, { error: "intake_paused" }, 503, "POST");
    expect(focusedNotice().getAttribute("data-tone")).toBe("warning");
    expect(text()).not.toContain("may already exist");
    const notice = document.activeElement;
    await reply(STATUS, { ...status, read_only: false, intake_paused: true });
    expect(document.activeElement).toBe(notice);
    expect(notice!.textContent).toContain("Your text is kept while this page is open");
    fireEvent.click(screen.getByRole("button", { name: "Check again" }));
    await reply(STATUS, { ...status, read_only: false });
    expect(document.querySelector(".new-task .notice")).toBeNull();
  });

  it("submits with Ctrl+Enter, but not with the Enter of an input method", async () => {
    await openForm();
    fireEvent.keyDown(objective(), { key: "Enter", ctrlKey: true, isComposing: true });
    expect(fireEvent.keyDown(objective(), { key: "Enter" })).toBe(true);
    await flush();
    expect(posts()).toHaveLength(0);
    fireEvent.keyDown(objective(), { key: "Enter", metaKey: true });
    await flush();
    expect(posts()).toHaveLength(1);
  });
});

describe("the search field and the shortcut switch", () => {
  const search = () => screen.getByLabelText("Search") as HTMLInputElement;

  it("clears, then leaves with Escape, but leaves an input method its Escape", async () => {
    await open();
    search().focus();
    fireEvent.change(search(), { target: { value: "ob" } });
    fireEvent.keyDown(search(), { key: "Escape", isComposing: true });
    fireEvent.keyDown(search(), { key: "Escape", keyCode: 229 });
    expect(search().value).toBe("ob");
    fireEvent.keyDown(search(), { key: "Escape" });
    expect(search().value).toBe("");
    expect(document.activeElement).toBe(search());
    fireEvent.keyDown(search(), { key: "Escape" });
    expect(document.activeElement).toBe(document.body);
  });

  it("announces the number of matches 500 ms after the last change", async () => {
    await open();
    const spoken = () => document.querySelector('[data-announcer="polite"]')?.textContent;
    fireEvent.change(search(), { target: { value: "ob" } });
    await advance(400);
    fireEvent.change(search(), { target: { value: "nothing like this" } });
    await advance(400);
    expect(spoken()).toBe("");
    await advance(100);
    expect(spoken()).toBe("0 tasks match");
  });

  it("switches the single-character keys off and remembers it", async () => {
    await open();
    fireEvent.click(screen.getByRole("checkbox", { name: "Single-key shortcuts" }));
    expect(fireEvent.keyDown(document.body, { key: "/" })).toBe(true);
    expect(document.activeElement).toBe(document.body);
    expect(localStorage.getItem("homelab.ui.shortcuts")).toBe("off");
    cleanup();
    await open();
    expect((screen.getByRole("checkbox", { name: "Single-key shortcuts" }) as HTMLInputElement).checked).toBe(false);
    expect(fireEvent.keyDown(document.body, { key: "j" })).toBe(true);
  });
});
