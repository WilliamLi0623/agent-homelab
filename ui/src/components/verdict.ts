import type { Message } from "../i18n/types";
import type { AttemptDiff, Task, TaskAttempt } from "../types";
import { failureCodeKey, failureDetailMessages, stateKey, stateTone, type StateTone } from "./labels";
import { safeHTTPSURL } from "./publishCommand";

export type VerdictKind = "unknown" | "failed" | "blocked" | "cancelled" | "succeeded" | "finishing" | "running" | "waiting";

export interface VerdictReason {
  label?: Message;
  // The setup stage and cause of a failure detail, translated separately.
  parts?: { stage: Message; cause: Message };
  // The raw token operators search for; empty when there is none.
  code: string;
}

export interface Verdict {
  kind: VerdictKind;
  tone: StateTone;
  // The attempt the verdict is about: the unknown one, else the latest.
  attempt?: TaskAttempt;
  reasons: VerdictReason[];
  published: boolean;
}

const kinds: Readonly<Record<string, VerdictKind>> = {
  FAILED: "failed",
  BLOCKED: "blocked",
  CANCELLED: "cancelled",
  SUCCEEDED: "succeeded",
  VALIDATING: "finishing",
  PUBLISHING: "finishing",
  RUNNING: "running",
  DISPATCHED: "running",
};

export function latestOf(attempts: readonly TaskAttempt[]): TaskAttempt | undefined {
  return attempts.reduce<TaskAttempt | undefined>((latest, item) => !latest || item.number > latest.number ? item : latest, undefined);
}

export function failureReasons(attempt: TaskAttempt): VerdictReason[] {
  if (!attempt.failure_code) return [];
  const key = failureCodeKey(attempt.failure_code);
  const reasons: VerdictReason[] = [{ label: key && { key }, code: attempt.failure_code }];
  if (attempt.failure_detail) reasons.push({ parts: failureDetailMessages(attempt.failure_detail), code: attempt.failure_detail });
  return reasons;
}

function stopReasons(attempt: TaskAttempt | undefined): VerdictReason[] {
  if (!attempt) return [{ label: { key: "detail.reason.noAttempt" }, code: "" }];
  if (attempt.failure_code) return failureReasons(attempt);
  const key = stateKey("attempt", attempt.state);
  return [{ label: key && { key }, code: attempt.state }];
}

// An UNKNOWN attempt comes first: its outcome must be reconciled whatever the
// task says. Otherwise the task state alone decides, so an earlier COMPLETED
// attempt never makes an active task look finished.
export function taskVerdict(task: Task, attempts: readonly TaskAttempt[], diff?: AttemptDiff): Verdict {
  const unknown = latestOf(attempts.filter((item) => item.state === "UNKNOWN"));
  if (unknown) return { kind: "unknown", tone: "unknown", attempt: unknown, reasons: [], published: false };
  const kind = Object.hasOwn(kinds, task.state) ? kinds[task.state] : "waiting";
  const attempt = latestOf(attempts);
  return {
    kind,
    tone: stateTone("task", task.state),
    attempt,
    reasons: kind === "failed" || kind === "blocked" || kind === "cancelled" ? stopReasons(attempt) : [],
    published: kind === "succeeded" && safeHTTPSURL(diff?.pull_request_url) !== undefined,
  };
}
