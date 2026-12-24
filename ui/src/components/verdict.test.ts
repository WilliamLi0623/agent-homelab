import { describe, expect, it } from "vitest";
import type { AttemptDiff, Task, TaskAttempt, TaskState } from "../types";
import { latestOf, taskVerdict, type VerdictKind } from "./verdict";

const task = (state: TaskState): Task => ({ id: "task-v", repository: "owner/repo", base_ref: "main", objective: "Objective", execution_class: "worker", state });
const attempt = (number: number, state: string, rest: Partial<TaskAttempt> = {}): TaskAttempt => ({ id: `attempt-${number}`, number, model_profile: "worker", state, ...rest });
const diff = (pull_request_url?: string) => ({ pull_request_url }) as AttemptDiff;

describe("taskVerdict", () => {
  it.each<[TaskState, VerdictKind, string]>([
    ["RECEIVED", "waiting", "pending"],
    ["PLANNED", "waiting", "pending"],
    ["WAITING_FOR_CAPACITY", "waiting", "pending"],
    ["QUEUED", "waiting", "pending"],
    ["DISPATCHED", "running", "active"],
    ["RUNNING", "running", "active"],
    ["VALIDATING", "finishing", "active"],
    ["PUBLISHING", "finishing", "active"],
    ["SUCCEEDED", "succeeded", "success"],
    ["FAILED", "failed", "danger"],
    ["BLOCKED", "blocked", "warning"],
    ["CANCELLED", "cancelled", "pending"],
  ])("reads %s as %s", (state, kind, tone) => {
    expect(taskVerdict(task(state), [])).toMatchObject({ kind, tone });
    // An unknown attempt outranks every task state, and no reason is claimed.
    expect(taskVerdict(task(state), [attempt(1, "UNKNOWN"), attempt(2, "RUNNING")])).toMatchObject({ kind: "unknown", tone: "unknown", attempt: { number: 1 }, reasons: [], published: false });
  });

  it("does not let an earlier COMPLETED attempt finish a running task", () => {
    expect(taskVerdict(task("RUNNING"), [attempt(1, "COMPLETED"), attempt(2, "RUNNING")], diff("https://example.invalid/pull/1"))).toMatchObject({ kind: "running", attempt: { number: 2 }, published: false });
  });

  it("treats an unlisted state as waiting", () => {
    expect(taskVerdict(task("PAUSED" as TaskState), []).kind).toBe("waiting");
  });

  it("takes the reasons from the highest attempt number", () => {
    const attempts = [attempt(2, "EXECUTION_FAILED", { failure_code: "setup_failed", failure_detail: "source.fetch/git_exit:128" }), attempt(1, "EXECUTION_FAILED", { failure_code: "execution_failed" })];
    expect(latestOf(attempts)?.number).toBe(2);
    expect(taskVerdict(task("FAILED"), attempts).reasons).toEqual([
      { label: { key: "failure.code.setup_failed" }, code: "setup_failed" },
      { parts: { stage: { key: "failure.stage.sourceFetch" }, cause: { key: "failure.cause.gitExit", params: { code: "128" } } }, code: "source.fetch/git_exit:128" },
    ]);
  });

  it("falls back to the attempt state, then to the missing attempt, and keeps unlisted codes raw", () => {
    expect(taskVerdict(task("FAILED"), [attempt(1, "PROVIDER_FAILED")]).reasons).toEqual([{ label: { key: "state.attempt.PROVIDER_FAILED" }, code: "PROVIDER_FAILED" }]);
    expect(taskVerdict(task("CANCELLED"), []).reasons).toEqual([{ label: { key: "detail.reason.noAttempt" }, code: "" }]);
    expect(taskVerdict(task("FAILED"), [attempt(1, "EXECUTION_FAILED", { failure_code: "new_code", failure_detail: "odd" })]).reasons).toEqual([{ label: undefined, code: "new_code" }, { parts: undefined, code: "odd" }]);
  });

  it("calls a task published only for an https pull request", () => {
    const done = [attempt(1, "COMPLETED")];
    expect(taskVerdict(task("SUCCEEDED"), done, diff("https://example.invalid/pull/1")).published).toBe(true);
    for (const url of [undefined, "", "http://example.invalid/pull/1", "javascript:alert(1)", "nonsense"]) expect(taskVerdict(task("SUCCEEDED"), done, diff(url)).published).toBe(false);
  });
});
