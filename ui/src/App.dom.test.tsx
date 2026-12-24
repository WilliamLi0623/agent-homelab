// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import App from "./App";
import { FakeEventSource, installBrowserFakes, jsonResponse } from "./test/harness";
import { resetPendingContinuations, pendingContinuationFor } from "./components/TaskDetail";
import type { Task, TaskState } from "./types";

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  window.history.replaceState(null, "", "/");
});

async function flush() {
  await act(async () => {
    for (let i = 0; i < 6; i++) await Promise.resolve();
  });
}

// The form is its own view: "New task" in the top bar opens it.
function openForm() {
  fireEvent.click(screen.getByRole("button", { name: "New task" }));
}

const taskRows = () => screen.getAllByRole("link").filter((el) => el.classList.contains("task-row"));

function fill(repository: string, objective: string) {
  fireEvent.change(screen.getByLabelText("Repository"), { target: { value: repository } });
  fireEvent.change(screen.getByLabelText("Objective"), { target: { value: objective } });
}

function submit() {
  fireEvent.click(screen.getByRole("button", { name: "Submit task" }));
}

describe("new task submission identity (F5)", () => {
  it("reuses one idempotency key for a resubmit after a lost reply, and a new key for new content", async () => {
    const queue = installBrowserFakes();
    render(<App />);
    await flush();
    queue.reply("GET", "/ui/api/status", { controller: "ok", tasks: 0, intake_paused: false, read_only: false });
    queue.reply("GET", "/ui/api/tasks", { tasks: [] });
    await flush();

    openForm();
    fill("owner/repo", "first objective");
    submit();
    await flush();
    queue.take("POST", "/ui/api/tasks").reject(new TypeError("Failed to fetch"));
    await flush();
    expect(document.activeElement?.textContent).toContain("outcome is unknown");

    submit();
    await flush();
    const posts = () => queue.requests.filter((request) => request.method === "POST");
    expect(posts()).toHaveLength(2);
    const firstKey = JSON.parse(posts()[0].body!).idempotency_key;
    expect(JSON.parse(posts()[1].body!).idempotency_key).toBe(firstKey);
    posts()[1].resolve(new Response(JSON.stringify({ task: { id: "task-1", repository: "owner/repo", base_ref: "main", objective: "first objective", execution_class: "worker", state: "RECEIVED" } }), { status: 201 }));
    await flush();

    // A confirmed success ends the intent: the same content again is a new task.
    openForm();
    fill("owner/repo", "first objective");
    submit();
    await flush();
    const thirdKey = JSON.parse(posts()[2].body!).idempotency_key;
    expect(thirdKey).not.toBe(firstKey);
    posts()[2].resolve(new Response("{}", { status: 502 }));
    await flush();

    // Changed content after a failure is a new submission.
    fill("owner/repo", "changed objective");
    submit();
    await flush();
    expect(JSON.parse(posts()[3].body!).idempotency_key).not.toBe(thirdKey);
  });
});

describe("task console Phase 1 list, hash, polling, and filters", () => {
  const oldest = { id: "task-old", repository: "owner/alpha", base_ref: "main", objective: "Old task", execution_class: "worker", state: "SUCCEEDED" };
  const newest = { id: "task-new", repository: "owner/beta", base_ref: "main", objective: "New task", execution_class: "worker", state: "FAILED" };

  it("shows newest tasks first, honors #task= deep links, and keeps the task in the hash when a control is used", async () => {
    window.history.replaceState(null, "", "#task=task-old");
    const queue = installBrowserFakes();
    render(<App />);
    await flush();
    queue.reply("GET", "/ui/api/status", { controller: "ok", tasks: 2, intake_paused: true, read_only: true });
    queue.reply("GET", "/ui/api/tasks", { tasks: [oldest, newest] });
    await flush();

    const rows = taskRows();
    expect(rows.map((row) => row.textContent)).toEqual([
      expect.stringContaining("New task"),
      expect.stringContaining("Old task"),
    ]);
    expect(rows[1].getAttribute("aria-current")).toBe("true");
    expect(screen.getByText("Intake paused")).toBeTruthy();

    // The old "Tasks" button is gone; what is left to press beside the list
    // keeps the open task in the URL.
    fireEvent.click(screen.getByRole("button", { name: /^Finished/ }));
    await flush();
    expect(window.location.hash).toBe("#task=task-old&state=done");
  });

  it("keeps write controls hidden when getUIStatus fails (fail-closed)", async () => {
    const queue = installBrowserFakes();
    render(<App />);
    await flush();
    queue.take("GET", "/ui/api/status").reject(new TypeError("offline"));
    queue.reply("GET", "/ui/api/tasks", { tasks: [oldest] });
    await flush();

    expect(taskRows()).toHaveLength(1);
    expect(screen.queryByRole("button", { name: "New task" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Submit task" })).toBeNull();
    expect(screen.queryByRole("button", { name: /^(?:Cancel|Retry|Start|Send)/ })).toBeNull();
    expect(screen.getByText("Read-only (not confirmed)")).toBeTruthy();
  });

  it("filters by repository, state group, and search query synced to URL hash", async () => {
    const queue = installBrowserFakes();
    render(<App />);
    await flush();
    queue.reply("GET", "/ui/api/status", { controller: "ok", tasks: 2, intake_paused: false, read_only: true });
    queue.reply("GET", "/ui/api/tasks", { tasks: [oldest, newest] });
    await flush();

    fireEvent.change(screen.getByLabelText("Filter by repository"), { target: { value: "owner/beta" } });
    await flush();
    expect(taskRows().map((row) => row.getAttribute("data-row"))).toEqual(["task-new"]);
    expect(window.location.hash).toContain("repo=owner%2Fbeta");
    expect(screen.getByText("1 of 2 tasks")).toBeTruthy();
    fireEvent.change(screen.getByLabelText("Filter by repository"), { target: { value: "" } });
    fireEvent.click(screen.getByRole("button", { name: /^Finished/ }));
    await flush();
    expect(taskRows().map((row) => row.getAttribute("data-row"))).toEqual(["task-old"]);
    expect(window.location.hash).toContain("state=done");

    fireEvent.change(screen.getByLabelText("Search"), { target: { value: "nonexistent" } });
    await flush();
    expect(screen.getByText("No tasks match the current filters.")).toBeTruthy();
  });

  it("polls listTasks when visible, skips when hidden, and preserves selected task", async () => {
    vi.useFakeTimers();
    const queue = installBrowserFakes();
    render(<App />);
    await flush();
    queue.reply("GET", "/ui/api/status", { controller: "ok", tasks: 2, intake_paused: false, read_only: true });
    queue.reply("GET", "/ui/api/tasks", { tasks: [oldest, newest] });
    await flush();

    fireEvent.click(screen.getByRole("link", { name: /Old task/ }));
    await flush();

    Object.defineProperty(document, "visibilityState", { configurable: true, value: "hidden" });
    vi.advanceTimersByTime(15_000);
    await flush();
    expect(queue.requests.filter((r) => r.method === "GET" && r.url === "/ui/api/tasks")).toHaveLength(1);

    Object.defineProperty(document, "visibilityState", { configurable: true, value: "visible" });
    vi.advanceTimersByTime(15_000);
    await flush();
    expect(queue.requests.filter((r) => r.method === "GET" && r.url === "/ui/api/tasks")).toHaveLength(2);
    const newerThird = { id: "task-3", repository: "owner/beta", base_ref: "main", objective: "Third task", execution_class: "worker", state: "RUNNING" };
    queue.reply("GET", "/ui/api/tasks", { tasks: [oldest, newest, newerThird] });
    await flush();

    expect(screen.getByText("Third task")).toBeTruthy();
    const oldRow = screen.getByRole("link", { name: /Old task/ });
    expect(oldRow.getAttribute("aria-current")).toBe("true");
  });

  it("supports / to focus search and j/k keyboard navigation across task rows", async () => {
    const queue = installBrowserFakes();
    render(<App />);
    await flush();
    queue.reply("GET", "/ui/api/status", { controller: "ok", tasks: 2, intake_paused: false, read_only: true });
    queue.reply("GET", "/ui/api/tasks", { tasks: [oldest, newest] });
    await flush();

    fireEvent.keyDown(window, { key: "j" });
    await flush();
    const rows = taskRows();
    expect(rows[1].getAttribute("aria-current")).toBe("true");

    fireEvent.keyDown(window, { key: "k" });
    await flush();
    expect(rows[0].getAttribute("aria-current")).toBe("true");

    fireEvent.keyDown(window, { key: "/" });
    expect(document.activeElement).toBe(screen.getByLabelText("Search"));

    // No single-character shortcut acts while a field has focus.
    fireEvent.keyDown(document.activeElement!, { key: "j" });
    await flush();
    expect(rows[0].getAttribute("aria-current")).toBe("true");
  });
});

describe("console state is kept by anchors, scrolling keys and polls", () => {
  const first = { id: "task-1", repository: "owner/alpha", base_ref: "main", objective: "First task", execution_class: "worker", state: "SUCCEEDED" };
  const second = { id: "task-2", repository: "owner/alpha", base_ref: "main", objective: "Second task", execution_class: "worker", state: "FAILED" };
  const status = { controller: "ok", tasks: 2, intake_paused: false, read_only: true };
  const row = (name: RegExp) => screen.getByRole("link", { name });
  const search = () => screen.getByLabelText("Search") as HTMLInputElement;

  async function open() {
    const queue = installBrowserFakes();
    render(<App />);
    await flush();
    queue.reply("GET", "/ui/api/status", status);
    queue.reply("GET", "/ui/api/tasks", { tasks: [first, second] });
    await flush();
    return queue;
  }

  it("ignores a plain anchor hash and restores the state hash, but honours an empty one", async () => {
    await open();
    fireEvent.click(row(/First task/));
    fireEvent.change(search(), { target: { value: "task" } });
    await flush();
    window.history.pushState(null, "", "#diff-file-0");
    fireEvent(window, new HashChangeEvent("hashchange"));
    await flush();
    expect(search().value).toBe("task");
    expect(row(/First task/).getAttribute("aria-current")).toBe("true");
    expect(window.location.hash).toBe("#task=task-1&q=task");

    window.history.pushState(null, "", "/");
    fireEvent(window, new HashChangeEvent("hashchange"));
    await flush();
    expect(search().value).toBe("");
  });

  it("moves focus with the skip link without touching the hash", async () => {
    await open();
    const before = window.location.hash;
    expect(before).toBe("#task=task-2");
    const allowed = fireEvent.click(screen.getByRole("link", { name: "Skip to main content" }));
    expect(allowed).toBe(false);
    expect(document.activeElement?.id).toBe("main-content");
    expect(window.location.hash).toBe(before);
  });

  it("leaves arrow keys alone outside the task list and moves selection and focus inside it", async () => {
    await open();
    for (const target of [document.body, document.querySelector(".detail-pane")!, screen.getByRole("button", { name: /^All states/ })]) {
      for (const key of ["ArrowDown", "ArrowUp"]) expect(fireEvent.keyDown(target, { key })).toBe(true);
    }
    expect(row(/Second task/).getAttribute("aria-current")).toBe("true");

    row(/Second task/).focus();
    expect(fireEvent.keyDown(row(/Second task/), { key: "ArrowDown" })).toBe(false);
    await flush();
    expect(row(/First task/).getAttribute("aria-current")).toBe("true");
    expect(document.activeElement).toBe(row(/First task/));

    fireEvent.keyDown(row(/First task/), { key: "ArrowUp" });
    await flush();
    expect(row(/Second task/).getAttribute("aria-current")).toBe("true");
    expect(document.activeElement).toBe(row(/Second task/));

    // j and k take focus along only when it is already in the list.
    fireEvent.keyDown(row(/Second task/), { key: "j" });
    await flush();
    expect(document.activeElement).toBe(row(/First task/));
    row(/First task/).blur();
    fireEvent.keyDown(document.body, { key: "k" });
    await flush();
    expect(row(/Second task/).getAttribute("aria-current")).toBe("true");
    expect(document.activeElement).toBe(document.body);
  });

  it("clears the list-load error when a later poll succeeds", async () => {
    vi.useFakeTimers();
    const queue = installBrowserFakes();
    render(<App />);
    await flush();
    queue.reply("GET", "/ui/api/status", status);
    queue.take("GET", "/ui/api/tasks").reject(new TypeError("offline"));
    await flush();
    expect(screen.getAllByRole("alert")).toHaveLength(1);
    act(() => { vi.advanceTimersByTime(15_000); });
    await flush();
    queue.reply("GET", "/ui/api/tasks", { tasks: [first] });
    await flush();
    expect(row(/First task/)).toBeTruthy();
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("keeps a task-creation error across a successful poll", async () => {
    vi.useFakeTimers();
    const queue = installBrowserFakes();
    render(<App />);
    await flush();
    queue.reply("GET", "/ui/api/status", { ...status, read_only: false });
    queue.reply("GET", "/ui/api/tasks", { tasks: [] });
    await flush();
    openForm();
    fill("owner/repo", "objective");
    submit();
    await flush();
    queue.take("POST", "/ui/api/tasks").reject(new TypeError("Failed to fetch"));
    await flush();
    act(() => { vi.advanceTimersByTime(15_000); });
    await flush();
    queue.reply("GET", "/ui/api/tasks", { tasks: [] });
    await flush();
    expect(screen.getByText(/outcome is unknown/).closest(".notice")?.getAttribute("data-tone")).toBe("unknown");
    expect((screen.getByLabelText("Objective") as HTMLTextAreaElement).value).toBe("objective");
  });
});

describe("one way to sign in again", () => {
  const expired = { error: "access_session_required" };
  const rows = [
    { id: "t-1", repository: "owner/repo", base_ref: "main", objective: "First", execution_class: "worker", state: "FAILED" },
  ];
  const reloads = () => screen.queryAllByRole("button", { name: "Reload page" });

  it("shows one Reload button when the open task could not be read but the list could", async () => {
    window.history.replaceState(null, "", "#task=t-1");
    const queue = installBrowserFakes();
    render(<App />);
    await flush();
    queue.reply("GET", "/ui/api/tasks", { tasks: rows });
    await flush();
    queue.reply("GET", "/ui/api/tasks/t-1", expired, 401);
    await flush();
    expect(screen.getByText("This task could not be loaded")).toBeTruthy();
    expect(screen.getByRole("region", { name: "Your sign-in expired" })).toBeTruthy();
    expect(reloads()).toHaveLength(1);
  });

  it("shows one Reload button when neither the list nor the open task could be read", async () => {
    window.history.replaceState(null, "", "#task=t-1");
    const queue = installBrowserFakes();
    render(<App />);
    await flush();
    queue.reply("GET", "/ui/api/tasks/t-1", expired, 401);
    await flush();
    expect(reloads()).toHaveLength(1);
    queue.reply("GET", "/ui/api/tasks", expired, 401);
    await flush();
    expect(screen.getByText("This task could not be loaded")).toBeTruthy();
    expect(screen.getByText("Tasks could not be loaded")).toBeTruthy();
    expect(reloads()).toHaveLength(1);
  });
});

// The whole page with its own reducer: what one read says about the others.
describe("a task that is not found", () => {
  const task = (id: string, state: TaskState = "SUCCEEDED"): Task => ({ id, repository: "owner/alpha", base_ref: "main", objective: `Objective ${id}`, execution_class: "worker", state });
  let listed: Task[];
  let codes: Record<string, number>;
  let posts: number;

  async function advance(ms: number) {
    for (let left = ms; left > 0; left -= 5_000) await act(async () => { await vi.advanceTimersByTimeAsync(Math.min(left, 5_000)); });
  }
  async function start(id: string) {
    vi.useFakeTimers();
    localStorage.clear();
    installBrowserFakes();
    listed = [task("z"), task("a"), task("b")];
    codes = {};
    posts = 0;
    vi.stubGlobal("fetch", vi.fn(async (input: string, init?: RequestInit) => {
      if (init?.method === "POST") posts += 1;
      const url = new URL(input, "http://example.invalid").pathname;
      if (url === "/ui/api/status") return jsonResponse({ controller: "ok", tasks: 3, intake_paused: false, read_only: false });
      if (url === "/ui/api/tasks") return jsonResponse({ tasks: listed }, codes.list);
      const [, id, section] = /^\/ui\/api\/tasks\/([^/]+)(?:\/(\w+))?/.exec(url)!;
      if (codes[id]) return jsonResponse({}, codes[id]);
      const found = listed.find((item) => item.id === id) ?? task(id);
      if (section === "attempts") return jsonResponse({ attempts: found.state === "RUNNING" ? [{ id: `${id}-1`, number: 1, model_profile: "worker", state: "RUNNING" }] : [] });
      return jsonResponse(section ? { [section]: [] } : { task: found });
    }));
    window.history.replaceState(null, "", `#task=${id}`);
    render(<App />);
    await advance(1);
  }
  async function select(id: string) {
    window.history.replaceState(null, "", `#task=${id}`);
    act(() => { window.dispatchEvent(new HashChangeEvent("hashchange")); });
    await advance(1);
  }
  const bar = () => screen.queryByRole("region", { name: /Not live/ });
  const heading = () => document.getElementById("detail-title")!.textContent;
  afterEach(() => resetPendingContinuations());

  it("ends the outage of the task that was open before it", async () => {
    await start("z");
    codes = { a: 503, b: 404 };
    await select("a");
    await select("b");
    expect(heading()).toBe("Task not found");
    for (let i = 0; i < 10; i++) {
      await advance(30_000);
      expect(bar()).toBeNull();
    }
    expect(posts).toBe(0);
  });

  it("replaces a loaded task, ends its outage, and shows it again after a later read", async () => {
    await start("a");
    codes = { a: 503 };
    listed = [task("z"), task("a", "FAILED"), task("b")];
    await advance(45_000);
    expect(bar()).toBeTruthy();
    codes = { a: 404 };
    await advance(5_000);
    expect(heading()).toBe("Task not found");
    for (let i = 0; i < 10; i++) {
      await advance(30_000);
      expect(bar()).toBeNull();
      expect(document.body.textContent).not.toContain("Final state");
    }
    expect(FakeEventSource.instances.every((source) => source.closed)).toBe(true);
    codes = {};
    listed = [task("z"), task("a", "BLOCKED"), task("b")];
    await advance(15_000);
    expect(heading()).toBe("Objective a");
    expect(posts).toBe(0);
  });

  it("leaves an outage of the list alone", async () => {
    await start("a");
    codes = { list: 503 };
    await advance(45_000);
    expect(bar()).toBeTruthy();
    codes = { list: 503, b: 404 };
    await select("b");
    await advance(60_000);
    expect(heading()).toBe("Task not found");
    expect(bar()).toBeTruthy();
  });

  it("keeps a typed instruction and shows it again with the task", async () => {
    await start("z");
    listed = [task("z"), task("a", "RUNNING"), task("b")];
    await advance(15_000);
    await select("a");
    fireEvent.change(screen.getByLabelText("Continue this attempt"), { target: { value: "typed" } });
    codes = { a: 404 };
    listed = [task("z"), task("a", "VALIDATING"), task("b")];
    await advance(15_000);
    expect(heading()).toBe("Task not found");
    expect(pendingContinuationFor("a")).toEqual({ draft: "typed" });
    codes = {};
    listed = [task("z"), task("a", "RUNNING"), task("b")];
    await advance(15_000);
    // The list agrees with the last read of the task: the page is refreshed.
    await select("b");
    await select("a");
    expect((screen.getByLabelText("Continue this attempt") as HTMLTextAreaElement).value).toBe("typed");
    expect(posts).toBe(0);
  });
});
