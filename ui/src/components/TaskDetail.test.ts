import { afterEach, describe, expect, it, vi } from "vitest";
import { continuationIntentFor, formatCancellationNotice, formatHistoricalAttemptProfile } from "./TaskDetail";
import type { ContinuationIntent } from "./TaskDetail";
import { continueTask } from "../api/controller";
import { createTranslator } from "../i18n/translate";
const t = createTranslator("en");
afterEach(() => vi.unstubAllGlobals());

describe("historical attempt profile", () => {
  it("keeps the persisted profile visible as read-only metadata", () => {
    expect(formatHistoricalAttemptProfile("openai-primary")).toBe("openai-primary");
    expect(formatHistoricalAttemptProfile("muse-spark-1.3-contributor")).toBe("muse-spark-1.3-contributor");
  });
});

describe("cancellation status", () => {
  const cancellation = { id: "cancel-old", task_id: "task-one", attempt_id: "attempt-old", outcome: "CANCELLED" as const, state: "SETTLED" as const, cleanup_state: "PENDING" as const };
  it("identifies the original attempt instead of claiming the current task stopped", () => {
    const notice = t.message(formatCancellationNotice(cancellation, false));
    expect(notice).toContain("Attempt attempt-old");
    expect(notice).toContain("cleanup is pending");
  });
  it("does not describe accepted cancellation as a stopped worker", () => {
    expect(t.message(formatCancellationNotice({ ...cancellation, state: "REQUESTED" }, true))).toContain("not yet confirmed stopped");
  });
  it("names a cold request and keeps the raw attempt id in every locale", () => {
    expect(formatCancellationNotice({ ...cancellation, attempt_id: undefined, cleanup_state: "DONE" }, false)).toEqual({ key: "cancel.cold.cleaned" });
    for (const locale of ["zh-CN", "zh-TW", "ja", "ko"] as const) {
      expect(createTranslator(locale).message(formatCancellationNotice(cancellation, true))).toContain("attempt-old");
    }
  });
});

describe("cancellation notice", () => {
  const cancellation = { attempt_id: "attempt-old", cleanup_state: "DONE" as const };
  it("names the attempt by number once it is loaded, and by its raw id until then", () => {
    expect(formatCancellationNotice(cancellation, false, [{ id: "attempt-old", number: 2 }])).toEqual({ key: "cancel.attempt.cleaned", params: { id: 2 } });
    expect(formatCancellationNotice(cancellation, false, [{ id: "attempt-new", number: 3 }])).toEqual({ key: "cancel.attempt.cleaned", params: { id: "attempt-old" } });
  });
});

describe("continuation retry identity", () => {
  it("reuses the same key after a lost reply and changes it for an explicit new draft or attempt", async () => {
    const fetchMock = vi.fn().mockRejectedValueOnce(new Error("reply lost")).mockResolvedValue(new Response(JSON.stringify({ id: "turn-one", task_id: "task-one", attempt_id: "attempt-one", state: "UNKNOWN" }), { status: 202 }));
    vi.stubGlobal("fetch", fetchMock);
    let current: ContinuationIntent | undefined;
    async function send() {
      current = continuationIntentFor(current, "task-one", "attempt-one", "same draft");
      return continueTask(current.taskID, current.attemptID, current.body, current.key);
    }
    await expect(send()).rejects.toThrow("reply lost");
    const original = current!;
    await expect(send()).resolves.toMatchObject({ state: "UNKNOWN" });
    expect(current).toBe(original);
    expect(fetchMock.mock.calls[0][1].body).toBe(fetchMock.mock.calls[1][1].body);
    expect(continuationIntentFor(current, "task-one", "attempt-one", "changed draft").key).not.toBe(original.key);
    expect(continuationIntentFor(current, "task-one", "attempt-two", "same draft").key).not.toBe(original.key);
    // A confirmed delivery ends the component-held intent. A subsequent send
    // of the same text is then a deliberately new operation.
    expect(continuationIntentFor(undefined, "task-one", "attempt-one", "same draft").key).not.toBe(original.key);
  });
});
