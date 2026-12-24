// @vitest-environment jsdom
import { act, cleanup, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { FetchQueue, installBrowserFakes } from "../test/harness";
import type { Task, TaskState } from "../types";
import { useAttemptPeek } from "./useAttemptPeek";

const task = (id: string, state: TaskState): Task => ({ id, repository: "owner/repo", base_ref: "main", objective: id, execution_class: "worker", state });
const many = (count: number, state: TaskState) => Array.from({ length: count }, (_, index) => task(`${state}-${index}`, state));
const url = (id: string) => `/ui/api/tasks/${id}/attempts`;
const failed = { attempts: [{ id: "a-1", number: 1, model_profile: "worker", state: "EXECUTION_FAILED", failure_code: "setup_failed" }] };
const unknown = { attempts: [{ id: "a-1", number: 1, model_profile: "worker", state: "UNKNOWN" }] };

let queue: FetchQueue;
function setVisibility(value: "visible" | "hidden") {
  Object.defineProperty(document, "visibilityState", { configurable: true, value });
}
beforeEach(() => {
  vi.useFakeTimers();
  queue = installBrowserFakes();
});
afterEach(() => {
  cleanup();
  setVisibility("visible");
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

interface Props { tasks: Task[]; enabled?: boolean; skipID?: string }
function peek(initialProps: Props) {
  return renderHook((props: Props) => useAttemptPeek({ enabled: true, ...props }), { initialProps });
}
async function advance(ms: number) {
  await act(async () => { await vi.advanceTimersByTimeAsync(ms); });
}
const open = () => queue.requests.filter((request) => !request.settled);
async function answerAll(value: unknown) {
  for (let guard = 0; open().length && guard < 100; guard++) {
    expect(open().length).toBeLessThanOrEqual(2);
    queue.reply("GET", open()[0].url, value);
    await advance(0);
  }
}

describe("useAttemptPeek", () => {
  it("waits for the list to settle, then reads two at a time and at most 12 of each kind", async () => {
    const tasks = [...many(10, "FAILED"), ...many(10, "BLOCKED"), ...many(15, "RUNNING"), ...many(3, "SUCCEEDED"), ...many(3, "QUEUED")];
    const { result } = peek({ tasks });
    await advance(599);
    expect(queue.requests).toHaveLength(0);
    await advance(1);
    expect(open()).toHaveLength(2);
    await answerAll(failed);
    const read = queue.requests.map((request) => request.url);
    expect(read).toEqual([...many(10, "FAILED"), ...many(2, "BLOCKED"), ...many(12, "RUNNING")].map((item) => url(item.id)));
    expect(result.current.peeks.get("FAILED-0")).toMatchObject({ hasUnknown: false, failureCode: "setup_failed" });
    expect(result.current.checked).toEqual({ done: 12, total: 15 });
  });

  it("keeps an answer per id and state, and reads a running task again after a minute", async () => {
    const tasks = [task("t-f", "FAILED"), task("t-r", "RUNNING")];
    const { result, rerender } = peek({ tasks });
    await advance(600);
    await answerAll(unknown);
    expect(queue.requests).toHaveLength(2);
    expect(result.current.peeks.get("t-r")?.hasUnknown).toBe(true);

    rerender({ tasks: tasks.slice() });
    await advance(600);
    expect(queue.requests).toHaveLength(2);

    await advance(60_000);
    rerender({ tasks: tasks.slice() });
    await advance(600);
    expect(queue.requests.slice(2).map((request) => request.url)).toEqual([url("t-r")]);
    await answerAll(failed);

    // Another state: what was read no longer describes the task.
    rerender({ tasks: [task("t-f", "RUNNING"), task("t-r", "RUNNING")] });
    expect(result.current.peeks.has("t-f")).toBe(false);
    await advance(600);
    expect(open().map((request) => request.url)).toEqual([url("t-f")]);
  });

  it("skips the open task and learns from it instead, for the state it had", async () => {
    const { result, rerender } = peek({ tasks: [task("t-1", "FAILED"), task("t-2", "FAILED")], skipID: "t-1" });
    await advance(600);
    expect(open().map((request) => request.url)).toEqual([url("t-2")]);
    act(() => result.current.learn("t-1", [{ id: "a", number: 1, model_profile: "worker", state: "UNKNOWN" }]));
    expect(result.current.peeks.get("t-1")?.hasUnknown).toBe(true);
    rerender({ tasks: [task("t-1", "SUCCEEDED"), task("t-2", "FAILED")], skipID: "t-1" });
    expect(result.current.peeks.has("t-1")).toBe(false);
  });

  it("stops the cycle at the first 503, 401 or network error and starts again with the next list", async () => {
    const tasks = many(6, "FAILED");
    const { result, rerender } = peek({ tasks });
    const failures: (() => void)[] = [
      () => queue.reply("GET", open()[0].url, {}, 503),
      () => queue.reply("GET", open()[0].url, {}, 401),
      () => queue.take("GET", open()[0].url).reject(new TypeError("offline")),
    ];
    for (const fail of failures) {
      const before = queue.requests.length;
      rerender({ tasks: tasks.slice() });
      await advance(600);
      expect(queue.requests).toHaveLength(before + 2);
      fail();
      await advance(0);
      queue.reply("GET", open()[0].url, {}, 503);
      await advance(5_000);
      expect(queue.requests).toHaveLength(before + 2);
    }
    expect(result.current.peeks.size).toBe(0);
  });

  it("goes on after a 404 and does not ask for that task again at once", async () => {
    const tasks = many(3, "FAILED");
    const { rerender } = peek({ tasks });
    await advance(600);
    queue.reply("GET", url("FAILED-0"), {}, 404);
    await advance(0);
    await answerAll(failed);
    expect(queue.requests).toHaveLength(3);
    rerender({ tasks: tasks.slice() });
    await advance(600);
    expect(queue.requests).toHaveLength(3);
  });

  it("reads nothing while disabled or while the page is hidden, and nothing after unmount", async () => {
    const tasks = many(4, "FAILED");
    const { rerender, unmount } = peek({ tasks, enabled: false });
    await advance(5_000);
    expect(queue.requests).toHaveLength(0);
    setVisibility("hidden");
    rerender({ tasks, enabled: true });
    await advance(5_000);
    expect(queue.requests).toHaveLength(0);
    setVisibility("visible");
    rerender({ tasks: tasks.slice(), enabled: true });
    await advance(600);
    expect(open()).toHaveLength(2);
    unmount();
    queue.reply("GET", url("FAILED-0"), failed);
    await advance(5_000);
    expect(queue.requests).toHaveLength(2);
  });
});
