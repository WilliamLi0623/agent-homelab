// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import App from "./App";
import { installBrowserFakes } from "./test/harness";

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

    fill("owner/repo", "first objective");
    submit();
    await flush();
    queue.take("POST", "/ui/api/tasks").reject(new TypeError("Failed to fetch"));
    await flush();
    expect(screen.getByRole("alert").textContent).toContain("outcome is unknown");

    submit();
    await flush();
    const posts = () => queue.requests.filter((request) => request.method === "POST");
    expect(posts()).toHaveLength(2);
    const firstKey = JSON.parse(posts()[0].body!).idempotency_key;
    expect(JSON.parse(posts()[1].body!).idempotency_key).toBe(firstKey);
    posts()[1].resolve(new Response(JSON.stringify({ task: { id: "task-1", repository: "owner/repo", base_ref: "main", objective: "first objective", execution_class: "worker", state: "RECEIVED" } }), { status: 201 }));
    await flush();

    // A confirmed success ends the intent: the same content again is a new task.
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

  it("shows newest tasks first, honors #task= deep links, and does not clobber hash on nav click", async () => {
    window.history.replaceState(null, "", "#task=task-old");
    const queue = installBrowserFakes();
    render(<App />);
    await flush();
    queue.reply("GET", "/ui/api/status", { controller: "ok", tasks: 2, intake_paused: true, read_only: true });
    queue.reply("GET", "/ui/api/tasks", { tasks: [oldest, newest] });
    await flush();

    const rows = screen.getAllByRole("button").filter((el) => el.classList.contains("task-row"));
    expect(rows.map((row) => row.textContent)).toEqual([
      expect.stringContaining("New task"),
      expect.stringContaining("Old task"),
    ]);
    expect(rows[1].getAttribute("aria-current")).toBe("true");
    expect(screen.getByText("Intake paused")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "Tasks" }));
    expect(window.location.hash).toContain("task=task-old");
  });

  it("keeps write controls hidden when getUIStatus fails (fail-closed)", async () => {
    const queue = installBrowserFakes();
    render(<App />);
    await flush();
    queue.take("GET", "/ui/api/status").reject(new TypeError("offline"));
    queue.reply("GET", "/ui/api/tasks", { tasks: [oldest] });
    await flush();

    expect(screen.queryByRole("button", { name: "Submit task" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Cancel" })).toBeNull();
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
    expect(screen.queryByText("Old task")).toBeNull();
    expect(screen.getByText("New task")).toBeTruthy();
    expect(window.location.hash).toContain("repo=owner%2Fbeta");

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

    fireEvent.click(screen.getByRole("button", { name: /Old task/ }));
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
    const oldRow = screen.getByRole("button", { name: /Old task/ });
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
    const rows = screen.getAllByRole("button").filter((el) => el.classList.contains("task-row"));
    expect(rows[1].getAttribute("aria-current")).toBe("true");

    fireEvent.keyDown(window, { key: "k" });
    await flush();
    expect(rows[0].getAttribute("aria-current")).toBe("true");

    fireEvent.keyDown(window, { key: "/" });
    expect(document.activeElement).toBe(screen.getByLabelText("Search"));
  });
});

describe("console state is kept by anchors, scrolling keys and polls", () => {
  const first = { id: "task-1", repository: "owner/alpha", base_ref: "main", objective: "First task", execution_class: "worker", state: "SUCCEEDED" };
  const second = { id: "task-2", repository: "owner/alpha", base_ref: "main", objective: "Second task", execution_class: "worker", state: "FAILED" };
  const status = { controller: "ok", tasks: 2, intake_paused: false, read_only: true };
  const row = (name: RegExp) => screen.getByRole("button", { name });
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
    for (const target of [document.body, document.querySelector(".task-detail-panel")!, screen.getByRole("button", { name: "Tasks" })]) {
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
    fill("owner/repo", "objective");
    submit();
    await flush();
    queue.take("POST", "/ui/api/tasks").reject(new TypeError("Failed to fetch"));
    await flush();
    act(() => { vi.advanceTimersByTime(15_000); });
    await flush();
    queue.reply("GET", "/ui/api/tasks", { tasks: [] });
    await flush();
    expect(screen.getByRole("alert").textContent).toContain("outcome is unknown");
  });
});
