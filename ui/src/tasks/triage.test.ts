import { describe, expect, it } from "vitest";
import { stateCodes } from "../components/labels";
import type { Task, TaskAttempt, TaskState } from "../types";
import { attentionAfter, groupOf, groupSize, groupTasks, isRetried, toPeek, type AttemptPeek } from "./triage";

const DAY = 24 * 60 * 60 * 1000;
const now = Date.parse("2026-12-23T12:00:00Z");
const none: ReadonlySet<string> = new Set();

function task(id: string, state: TaskState, extra: Partial<Task> = {}): Task {
  return { id, repository: "owner/alpha", base_ref: "main", objective: `Objective ${id}`, execution_class: "worker", state, created_at: new Date(now - DAY).toISOString(), ...extra };
}
const attempt = (number: number, state: string, extra: Partial<TaskAttempt> = {}): TaskAttempt => ({ id: `a-${number}`, number, model_profile: "worker", state, ...extra });
const unknown: AttemptPeek = { hasUnknown: true };
const old = { created_at: new Date(now - 8 * DAY).toISOString() };

describe("groups", () => {
  it("puts every state in exactly one group", () => {
    const expected: Record<string, string> = {
      RECEIVED: "active", PLANNED: "active", WAITING_FOR_CAPACITY: "active", QUEUED: "active", DISPATCHED: "active", RUNNING: "active", VALIDATING: "active", PUBLISHING: "active",
      SUCCEEDED: "done", CANCELLED: "done", FAILED: "attention", BLOCKED: "attention",
    };
    expect(Object.fromEntries(stateCodes("task").map((state) => [state, groupOf(task("t", state as TaskState), undefined, false)]))).toEqual(expected);
  });

  it("adds up to the total and keeps the given order", () => {
    const tasks = stateCodes("task").map((state, index) => task(`t-${index}`, state as TaskState, index % 2 ? old : {}));
    const groups = groupTasks(tasks, new Map([["t-5", unknown]]), { now, changedIDs: none });
    expect(groups.map((group) => group.id)).toEqual(["attention", "active", "done"]);
    expect(groups.reduce((sum, group) => sum + groupSize(group), 0)).toBe(tasks.length);
    for (const group of groups) {
      const positions = group.tasks.map((item) => tasks.indexOf(item));
      expect(positions).toEqual(positions.slice().sort((a, b) => a - b));
    }
  });

  it("treats a task with an unknown attempt as attention, whatever its state", () => {
    expect(groupOf(task("t", "RUNNING"), unknown, false)).toBe("attention");
    expect(groupOf(task("t", "FAILED"), unknown, true)).toBe("attention");
  });
});

describe("the retried rule", () => {
  const failed = task("t-1", "FAILED", { idempotency_key: "card-7" });
  it("needs the exact derived key in the same repository", () => {
    expect(isRetried(failed, [failed, task("t-2", "RUNNING", { idempotency_key: "card-7-retry-1" })])).toBe(true);
    expect(isRetried(failed, [failed, task("t-2", "RUNNING", { idempotency_key: "card-7-retry-1", repository: "owner/beta" })])).toBe(false);
    expect(isRetried(failed, [failed, task("t-2", "RUNNING", { idempotency_key: "card-7-retry-2" })])).toBe(false);
    expect(isRetried(failed, [failed, task("t-2", "RUNNING", { objective: failed.objective })])).toBe(false);
  });

  it("counts retries up and falls back to the task id", () => {
    expect(isRetried(task("t-1", "FAILED", { idempotency_key: "card-7-retry-1" }), [task("t-2", "RUNNING", { idempotency_key: "card-7-retry-2" })])).toBe(true);
    expect(isRetried(task("t-1", "FAILED"), [task("t-2", "RUNNING", { idempotency_key: "t-1-retry-1" })])).toBe(true);
  });

  it("moves the old task to Finished, unless an attempt is unknown", () => {
    const tasks = [task("t-2", "RUNNING", { idempotency_key: "card-7-retry-1" }), failed];
    expect(groupTasks(tasks, new Map(), { now, changedIDs: none })[2].tasks).toEqual([failed]);
    expect(groupTasks(tasks, new Map([["t-1", unknown]]), { now, changedIDs: none })[0].tasks).toEqual([failed]);
  });
});

describe("the fold of old failures", () => {
  const folded = (item: Task, options: { selectedID?: string; changedIDs?: ReadonlySet<string>; peek?: AttemptPeek } = {}) =>
    groupTasks([item], new Map(options.peek ? [[item.id, options.peek]] : []), { now, selectedID: options.selectedID, changedIDs: options.changedIDs ?? none })[0].older.length === 1;

  it("folds only a FAILED task created more than 7 days ago", () => {
    expect(folded(task("t", "FAILED", old))).toBe(true);
    expect(folded(task("t", "FAILED", { created_at: new Date(now - 7 * DAY).toISOString() }))).toBe(false);
    expect(folded(task("t", "FAILED", { created_at: undefined }))).toBe(false);
    expect(folded(task("t", "FAILED", { created_at: "not a date" }))).toBe(false);
  });

  it("never folds a blocked, unknown, selected or just changed task", () => {
    expect(folded(task("t", "BLOCKED", old))).toBe(false);
    expect(folded(task("t", "FAILED", old), { peek: unknown })).toBe(false);
    expect(folded(task("t", "RUNNING", old), { peek: unknown })).toBe(false);
    expect(folded(task("t", "FAILED", old), { selectedID: "t" })).toBe(false);
    expect(folded(task("t", "FAILED", old), { changedIDs: new Set(["t"]) })).toBe(false);
  });
});

describe("Next to check", () => {
  it("follows the list after the open task, wraps, and reaches folded tasks without going back and forth", () => {
    const tasks = [task("a", "FAILED"), task("r", "RUNNING"), task("b", "BLOCKED"), task("o1", "FAILED", old), task("o2", "FAILED", old)];
    const next = (openID?: string) => attentionAfter(tasks, groupTasks(tasks, new Map(), { now, selectedID: openID, changedIDs: none }), openID);
    expect(next()).toEqual(["a", "b", "o1", "o2"]);
    expect(next("b")).toEqual(["o1", "o2", "a"]);
    expect(next("r")).toEqual(["b", "o1", "o2", "a"]);
    let open = "a";
    const visited = Array.from({ length: 4 }, () => (open = next(open)[0]));
    expect(visited).toEqual(["b", "o1", "o2", "a"]);
  });
});

describe("toPeek", () => {
  it("takes the reason from the highest attempt number and the unknown flag from any", () => {
    expect(toPeek([attempt(2, "EXECUTION_FAILED", { failure_code: "setup_failed", failure_detail: "source.fetch/git_exit:128" }), attempt(1, "UNKNOWN")])).toEqual({ hasUnknown: true, attemptState: "EXECUTION_FAILED", failureCode: "setup_failed", failureDetail: "source.fetch/git_exit:128" });
    expect(toPeek([])).toEqual({ hasUnknown: false });
  });
});
