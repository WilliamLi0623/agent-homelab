// @vitest-environment jsdom
// Where the shell goes and where focus ends up. The task view is a stand-in
// for the seam in contracts.ts: its own content has its own tests.
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { createElement } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../App";
import { DETAIL_HEADING_ID, type TaskDetailProps } from "../contracts";
import { installBrowserFakes, stubMatchMedia, type FetchQueue } from "../test/harness";
import type { Task, TaskState } from "../types";

const detail = vi.hoisted(() => ({ props: undefined as TaskDetailProps | undefined, opened: [] as string[] }));
vi.mock("../components/TaskDetail", () => ({
  default: function TaskDetailStub(props: TaskDetailProps) {
    detail.props = props;
    if (detail.opened.at(-1) !== props.taskID) detail.opened.push(props.taskID);
    return createElement("div", null, createElement(`h${props.headingLevel ?? 2}`, { id: DETAIL_HEADING_ID, tabIndex: -1 }, props.seed?.objective ?? props.taskID));
  },
}));

const task = (id: string, state: TaskState, extra: Partial<Task> = {}): Task => ({ id, repository: "owner/alpha", base_ref: "main", objective: `Objective ${id}`, execution_class: "worker", state, ...extra });
// As the Controller sends them: oldest first. Newest first the list reads
// c (failed), b (blocked), r (running), a (failed).
const tasks = [task("a", "FAILED"), task("r", "RUNNING"), task("b", "BLOCKED"), task("c", "FAILED")];
const status = { controller: "ok", tasks: 4, intake_paused: false, read_only: true };

let queue: FetchQueue;
beforeEach(() => {
  detail.props = undefined;
  detail.opened = [];
  localStorage.clear();
  queue = installBrowserFakes();
  document.documentElement.scrollTop = 0;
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
async function open({ hash = "", wide = false, list = true, writable = false } = {}) {
  window.history.replaceState(null, "", hash || "/");
  const media = stubMatchMedia(wide);
  render(<App />);
  await flush();
  queue.reply("GET", "/ui/api/status", { ...status, read_only: !writable });
  if (list) queue.reply("GET", "/ui/api/tasks", { tasks });
  await flush();
  return media;
}
const row = (id: string) => document.querySelector<HTMLElement>(`[data-row="${id}"]`)!;
const listPane = () => document.querySelector<HTMLElement>(".list-pane")!;
const heading = () => document.getElementById(DETAIL_HEADING_ID);
const back = () => fireEvent.click(screen.getByRole("button", { name: "All tasks" }));

describe("a narrow page", () => {
  it("shows a deep-linked task before the list answers, without moving focus", async () => {
    await open({ hash: "#task=b", list: false });
    expect(heading()?.textContent).toBe("b");
    expect(detail.props).toMatchObject({ taskID: "b", readOnly: true, headingLevel: 1, seed: undefined });
    expect(listPane().hidden).toBe(true);
    expect(document.activeElement).toBe(document.body);
    expect(screen.queryByRole("button", { name: /^Next to check/ })).toBeNull();
    queue.reply("GET", "/ui/api/tasks", { tasks });
    await flush();
    expect(heading()?.textContent).toBe("Objective b");
    expect(screen.getByRole("button", { name: "Next to check (2)" })).toBeTruthy();
    expect(document.title).toBe("Blocked · Objective b");
  });

  it("selects nothing for an empty hash", async () => {
    await open();
    expect(listPane().hidden).toBe(false);
    expect(heading()).toBeNull();
    expect(document.querySelector("[aria-current]")).toBeNull();
    expect(window.location.hash).toBe("");
    expect(screen.getByRole("heading", { level: 1 }).textContent).toBe("Tasks");
    expect(screen.queryByRole("link", { name: "Skip to task details" })).toBeNull();
  });

  it("opens a row as a history entry and comes back to it, its filters and the scroll position", async () => {
    await open({ hash: "#state=attention" });
    const entries = window.history.length;
    document.documentElement.scrollTop = 340;
    fireEvent.click(row("b"));
    await flush();
    expect(window.location.hash).toBe("#task=b&state=attention");
    expect(window.history.length).toBe(entries + 1);
    expect(document.activeElement).toBe(heading());
    expect(document.documentElement.scrollTop).toBe(0);
    expect(listPane().hidden).toBe(true);

    back();
    // A second tap before the browser went back does nothing.
    back();
    await waitFor(() => expect(listPane().hidden).toBe(false));
    expect(window.location.hash).toBe("#state=attention");
    expect(document.activeElement).toBe(row("b"));
    expect(document.documentElement.scrollTop).toBe(340);
    expect(heading()).toBeNull();
  });

  it("handles the browser's own Back like the button", async () => {
    await open();
    fireEvent.click(row("c"));
    await flush();
    act(() => window.history.back());
    await waitFor(() => expect(listPane().hidden).toBe(false));
    expect(document.activeElement).toBe(row("c"));
  });

  it.each([["", ""], ["#state=attention", "attention"]])("goes back to the list when the page was entered through a plain anchor (filter %s)", async (hash, filter) => {
    await open({ hash: "#main-content" });
    if (filter) fireEvent.click(document.querySelector<HTMLElement>(`[data-state="${filter}"]`) ?? screen.getByRole("button", { name: /^Needs attention/ }));
    await flush();
    fireEvent.click(row("b"));
    await flush();
    act(() => window.history.back());
    await waitFor(() => expect(listPane().hidden).toBe(false));
    expect(window.location.hash).toBe(hash);
    expect(document.activeElement).toBe(row("b"));
    act(() => window.history.forward());
    await waitFor(() => expect(listPane().hidden).toBe(true));
    expect(heading()?.textContent).toBe("Objective b");
  });

  it("stays on the site when a deep link goes back, and focuses the list heading", async () => {
    await open({ hash: "#task=b&repo=owner%2Falpha" });
    const entries = window.history.length;
    back();
    await flush();
    expect(window.history.length).toBe(entries);
    expect(window.location.hash).toBe("#repo=owner%2Falpha");
    expect(listPane().hidden).toBe(false);
    expect(document.activeElement?.id).toBe("page-title");
  });

  it("walks the attention tasks with Next to check, and Back still returns to the list", async () => {
    await open();
    fireEvent.click(row("c"));
    await flush();
    const entries = window.history.length;
    fireEvent.click(screen.getByRole("button", { name: "Next to check (2)" }));
    await flush();
    expect(window.location.hash).toBe("#task=b");
    expect(heading()?.textContent).toBe("Objective b");
    expect(document.activeElement).toBe(heading());
    // The running task needs nobody and is passed over; the list wraps.
    fireEvent.click(screen.getByRole("button", { name: "Next to check (2)" }));
    await flush();
    expect(window.location.hash).toBe("#task=a");
    fireEvent.click(screen.getByRole("button", { name: "Next to check (2)" }));
    await flush();
    expect(window.location.hash).toBe("#task=c");
    expect(window.history.length).toBe(entries);
    back();
    await waitFor(() => expect(listPane().hidden).toBe(false));
    expect(window.location.hash).toBe("");
  });

  it("moves only focus with j and k, and ignores them while a task fills the page", async () => {
    await open();
    fireEvent.keyDown(document.body, { key: "j" });
    expect(document.activeElement).toBe(row("c"));
    fireEvent.keyDown(document.activeElement!, { key: "j" });
    fireEvent.keyDown(document.activeElement!, { key: "ArrowDown" });
    expect(document.activeElement).toBe(row("a"));
    expect(detail.opened).toEqual([]);
    fireEvent.click(row("a"));
    await flush();
    for (const key of ["j", "/"]) expect(fireEvent.keyDown(document.body, { key })).toBe(true);
    expect(detail.opened).toEqual(["a"]);
  });

  it("opens the filter disclosure for the search shortcut", async () => {
    await open();
    const toggle = screen.getByRole("button", { name: "Search and filter" });
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    fireEvent.keyDown(document.body, { key: "/" });
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    expect(document.activeElement).toBe(screen.getByLabelText("Search"));
    fireEvent.change(document.activeElement!, { target: { value: "objective" } });
    expect(toggle.textContent).toBe("1 filter on");
  });

  it("does not steal a click that asks for another tab", async () => {
    await open();
    const event = new MouseEvent("click", { bubbles: true, cancelable: true, ctrlKey: true });
    // jsdom would report the navigation it cannot do.
    row("c").addEventListener("click", (native) => { expect(native.defaultPrevented).toBe(false); });
    window.addEventListener("click", (native) => native.preventDefault(), { once: true });
    row("c").dispatchEvent(event);
    await flush();
    expect(row("c").getAttribute("href")).toBe("#task=c");
    expect(listPane().hidden).toBe(false);
    expect(detail.opened).toEqual([]);
  });

  it("opens the new-task form as a view and leaves it with Back", async () => {
    await open({ writable: true });
    fireEvent.click(screen.getByRole("button", { name: "New task" }));
    await flush();
    expect(window.location.hash).toBe("#view=new");
    expect(document.activeElement).toBe(screen.getByRole("heading", { level: 1, name: "New task" }));
    fireEvent.change(screen.getByLabelText("Objective"), { target: { value: "a draft" } });
    // Escape would hide the draft: it does nothing here.
    fireEvent.keyDown(screen.getByLabelText("Objective"), { key: "Escape" });
    back();
    await waitFor(() => expect(listPane().hidden).toBe(false));
    expect(document.activeElement?.id).toBe("page-title");
    fireEvent.click(screen.getByRole("button", { name: "New task" }));
    await flush();
    expect((screen.getByLabelText("Objective") as HTMLTextAreaElement).value).toBe("a draft");
  });
});

describe("a wide page", () => {
  it("opens the first task that needs attention once, and no later poll changes the selection", async () => {
    vi.useFakeTimers();
    await open({ wide: true });
    expect(window.location.hash).toBe("#task=c");
    expect(detail.props).toMatchObject({ taskID: "c", headingLevel: 2 });
    expect(document.activeElement).toBe(document.body);
    act(() => { vi.advanceTimersByTime(15_000); });
    await flush();
    queue.reply("GET", "/ui/api/tasks", { tasks: [...tasks, task("d", "BLOCKED")] });
    await flush();
    expect(row("d")).toBeTruthy();
    expect(detail.opened).toEqual(["c"]);
  });

  it("keeps a task the list does not have: same hash, no other task, and All tasks leads out", async () => {
    await open({ hash: "#task=gone", wide: true });
    expect(window.location.hash).toBe("#task=gone");
    expect(detail.opened).toEqual(["gone"]);
    expect(document.querySelector('[aria-current="true"]')).toBeNull();
    act(() => detail.props!.onShowList!());
    await flush();
    expect(window.location.hash).toBe("");
    expect(document.activeElement?.id).toBe("page-title");
    expect(detail.opened).toEqual(["gone"]);
  });

  it("keeps focus on the clicked row, says which task is shown and scrolls to its top", async () => {
    await open({ wide: true });
    row("r").focus();
    document.documentElement.scrollTop = 900;
    fireEvent.click(row("r"));
    await flush();
    expect(document.activeElement).toBe(row("r"));
    expect(document.documentElement.scrollTop).toBe(0);
    expect(document.querySelector('[data-announcer="polite"]')?.textContent).toBe("Showing Objective r. Running.");
  });

  it("loads only the last task of a held-down key", async () => {
    vi.useFakeTimers();
    await open({ wide: true });
    row("c").focus();
    fireEvent.keyDown(row("c"), { key: "ArrowDown", repeat: true });
    fireEvent.keyDown(row("b"), { key: "ArrowDown", repeat: true });
    fireEvent.keyDown(row("a"), { key: "ArrowDown", repeat: true });
    expect(document.activeElement).toBe(row("r"));
    act(() => { vi.advanceTimersByTime(149); });
    expect(detail.opened).toEqual(["c"]);
    act(() => { vi.advanceTimersByTime(1); });
    expect(detail.opened).toEqual(["c", "r"]);
    // The same for j and k without focus in the list.
    row("r").blur();
    for (let i = 0; i < 2; i++) fireEvent.keyDown(document.body, { key: "k", repeat: true });
    act(() => { vi.advanceTimersByTime(150); });
    expect(detail.opened).toEqual(["c", "r", "b"]);
    expect(document.activeElement).toBe(document.body);
  });

  it("lets the form win over the task and returns to the task when it closes", async () => {
    await open({ hash: "#task=b&view=new", wide: true, writable: true });
    expect(screen.getByRole("heading", { level: 2, name: "New task" })).toBeTruthy();
    expect(heading()?.closest("[hidden]")).not.toBeNull();
    expect(document.activeElement).toBe(document.body);
    fireEvent.click(screen.getByRole("button", { name: "Close" }));
    await flush();
    expect(window.location.hash).toBe("#task=b");
    expect(document.activeElement).toBe(heading());
  });

  it("ignores the form view on a read-only console", async () => {
    await open({ hash: "#task=b&view=new", wide: true });
    expect(screen.queryByLabelText("Objective")).toBeNull();
    expect(heading()?.closest("[hidden]")).toBeNull();
  });

  it("offers a skip link to the task that leaves the hash alone", async () => {
    await open({ hash: "#task=b", wide: true });
    expect(fireEvent.click(screen.getByRole("link", { name: "Skip to task details" }))).toBe(false);
    expect(document.activeElement).toBe(heading());
    expect(window.location.hash).toBe("#task=b");
  });

  it("moves focus to the visible heading when the list is hidden by a resize", async () => {
    const media = await open({ hash: "#task=b", wide: true });
    row("b").focus();
    act(() => media.set(false));
    expect(listPane().hidden).toBe(true);
    expect(document.activeElement).toBe(heading());
  });

  it("keeps focus on a row that a poll moves to another group, and takes none back", async () => {
    await open({ hash: "#task=b", wide: true });
    row("r").focus();
    const before = row("r");
    const poll = async (state: TaskState) => {
      act(() => { document.dispatchEvent(new Event("visibilitychange")); });
      queue.reply("GET", "/ui/api/tasks", { tasks: tasks.map((item) => (item.id === "r" ? { ...item, state } : item)) });
      await flush();
    };
    await poll("SUCCEEDED");
    expect(row("r")).not.toBe(before);
    expect(document.activeElement).toBe(row("r"));
    fireEvent.keyDown(row("r"), { key: "Home" });
    expect(document.activeElement).toBe(row("c"));
    row("r").focus();
    row("r").blur();
    await poll("RUNNING");
    expect(document.activeElement).toBe(document.body);
  });

  it("moves focus to the fold that takes the focused row in, and to a remaining row when it leaves the list", async () => {
    vi.useFakeTimers();
    window.history.replaceState(null, "", "#task=b&state=attention");
    stubMatchMedia(true);
    render(<App />);
    await flush();
    queue.reply("GET", "/ui/api/status", status);
    const nearlyOld = task("a", "FAILED", { created_at: new Date(Date.now() - 7 * 24 * 3_600_000 + 10_000).toISOString() });
    const listed = [nearlyOld, ...tasks.slice(1)];
    queue.reply("GET", "/ui/api/tasks", { tasks: listed });
    await flush();
    row("a").focus();
    act(() => { vi.advanceTimersByTime(60_000); });
    expect(row("a")).toBeNull();
    expect((document.activeElement as HTMLElement).textContent).toBe("1 created more than 7 days ago");
    row("c").focus();
    for (const request of queue.pending("GET", "/ui/api/tasks")) request.resolve(new Response(JSON.stringify({ tasks: listed.map((item) => (item.id === "c" ? { ...item, state: "SUCCEEDED" } : item)) })));
    await flush();
    expect(row("c")).toBeNull();
    expect(document.activeElement).toBe(row("b"));
  });

  it("shows a repository without tasks as the chosen one and clears the filters", async () => {
    await open({ hash: "#repo=owner%2Fnope&task=b", wide: true });
    expect((screen.getByLabelText("Filter by repository") as HTMLSelectElement).value).toBe("owner/nope");
    expect(screen.getByRole("option", { name: "owner/nope (no tasks loaded)" })).toBeTruthy();
    expect(screen.getByText("The open task is not in this filtered list.")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Clear filters" }));
    await flush();
    expect(window.location.hash).toBe("#task=b");
    expect(document.querySelectorAll("[data-row]")).toHaveLength(4);
    expect(document.activeElement).toBe(screen.getByLabelText("Search"));
  });
});
