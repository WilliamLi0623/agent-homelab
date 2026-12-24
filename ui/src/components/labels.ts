import type { Message, MessageKey } from "../i18n/types";

// Machine codes from the Controller mapped to message keys. A code without an
// entry is shown raw; the raw code is always shown next to the label so
// operators can search for it.
export type StateKind = "task" | "attempt" | "continuation";

const stateKeys: Readonly<Record<StateKind, Readonly<Record<string, MessageKey>>>> = {
  task: {
    RECEIVED: "state.task.RECEIVED",
    PLANNED: "state.task.PLANNED",
    WAITING_FOR_CAPACITY: "state.task.WAITING_FOR_CAPACITY",
    QUEUED: "state.task.QUEUED",
    DISPATCHED: "state.task.DISPATCHED",
    RUNNING: "state.task.RUNNING",
    VALIDATING: "state.task.VALIDATING",
    PUBLISHING: "state.task.PUBLISHING",
    SUCCEEDED: "state.task.SUCCEEDED",
    FAILED: "state.task.FAILED",
    BLOCKED: "state.task.BLOCKED",
    CANCELLED: "state.task.CANCELLED",
  },
  attempt: {
    CREATED: "state.attempt.CREATED",
    STARTING: "state.attempt.STARTING",
    RUNNING: "state.attempt.RUNNING",
    PROVIDER_FAILED: "state.attempt.PROVIDER_FAILED",
    EXECUTION_FAILED: "state.attempt.EXECUTION_FAILED",
    VALIDATION_FAILED: "state.attempt.VALIDATION_FAILED",
    COMPLETED: "state.attempt.COMPLETED",
    CANCELLED: "state.attempt.CANCELLED",
    UNKNOWN: "state.attempt.UNKNOWN",
  },
  continuation: {
    PENDING: "state.continuation.PENDING",
    DELIVERED: "state.continuation.DELIVERED",
    REJECTED: "state.continuation.REJECTED",
    UNKNOWN: "state.continuation.UNKNOWN",
  },
};

export function stateKey(kind: StateKind, code: string): MessageKey | undefined {
  return Object.hasOwn(stateKeys[kind], code) ? stateKeys[kind][code] : undefined;
}

export function stateCodes(kind: StateKind): string[] {
  return Object.keys(stateKeys[kind]);
}

// How a state looks: colour, border and icon follow the tone. Unknown is its
// own tone, never a failure and never a success. A code without an entry is
// pending: nothing is claimed about it.
export type StateTone = "success" | "warning" | "danger" | "active" | "unknown" | "pending";

const stateTones: Readonly<Record<StateKind, Readonly<Record<string, StateTone>>>> = {
  task: {
    DISPATCHED: "active",
    RUNNING: "active",
    VALIDATING: "active",
    PUBLISHING: "active",
    SUCCEEDED: "success",
    FAILED: "danger",
    BLOCKED: "warning",
  },
  attempt: {
    STARTING: "active",
    RUNNING: "active",
    COMPLETED: "success",
    PROVIDER_FAILED: "danger",
    EXECUTION_FAILED: "danger",
    VALIDATION_FAILED: "danger",
    UNKNOWN: "unknown",
  },
  continuation: {
    DELIVERED: "success",
    REJECTED: "danger",
    UNKNOWN: "unknown",
  },
};

export function stateTone(kind: StateKind, code: string): StateTone {
  return Object.hasOwn(stateTones[kind], code) ? stateTones[kind][code] : "pending";
}

export const TERMINAL_TASK_STATES: ReadonlySet<string> = new Set(["SUCCEEDED", "FAILED", "BLOCKED", "CANCELLED"]);
export const TERMINAL_ATTEMPT_STATES: ReadonlySet<string> = new Set(["COMPLETED", "PROVIDER_FAILED", "EXECUTION_FAILED", "VALIDATION_FAILED", "CANCELLED"]);
export const ACTIVE_TASK_STATES: ReadonlySet<string> = new Set(["RECEIVED", "PLANNED", "WAITING_FOR_CAPACITY", "QUEUED", "DISPATCHED", "RUNNING", "VALIDATING", "PUBLISHING"]);

const roleKeys: Readonly<Record<string, MessageKey>> = {
  user: "detail.role.user",
  assistant: "detail.role.assistant",
  system: "detail.role.system",
};

// The author of a task message. An unlisted role is shown raw.
export function roleKey(role: string): MessageKey | undefined {
  return Object.hasOwn(roleKeys, role) ? roleKeys[role] : undefined;
}

const failureCodeKeys: Readonly<Record<string, MessageKey>> = {
  setup_failed: "failure.code.setup_failed",
  execution_failed: "failure.code.execution_failed",
  validation_failed: "failure.code.validation_failed",
  cancelled: "failure.code.cancelled",
  outcome_unknown: "failure.code.outcome_unknown",
};

export function failureCodeKey(code: string): MessageKey | undefined {
  return Object.hasOwn(failureCodeKeys, code) ? failureCodeKeys[code] : undefined;
}

// The setup stages and causes of failure_detail ("stage/cause"), as listed by
// the worker protocol's setup-detail vocabulary.
const stageKeys: Readonly<Record<string, MessageKey>> = {
  tools: "failure.stage.tools",
  workspace: "failure.stage.workspace",
  home: "failure.stage.codexHome",
  route: "failure.stage.route",
  "source.policy": "failure.stage.sourcePolicy",
  "source.scratch": "failure.stage.sourceScratch",
  "source.fetch": "failure.stage.sourceFetch",
  "source.verify": "failure.stage.sourceVerify",
  "source.resolve": "failure.stage.sourceResolve",
  "source.budget": "failure.stage.sourceBudget",
  "source.checkout": "failure.stage.sourceCheckout",
  "codex.login": "failure.stage.codexLogin",
  "codex.app_server": "failure.stage.codexAppServer",
  internal: "failure.stage.internalStage",
};

const causeKeys: Readonly<Record<string, MessageKey>> = {
  timeout: "failure.cause.timeout",
  cancelled: "failure.cause.cancelled",
  resource_limit: "failure.cause.resourceLimit",
  output_limit: "failure.cause.outputLimit",
  cleanup_unknown: "failure.cause.cleanupUnknown",
  denied: "failure.cause.denied",
  not_found: "failure.cause.notFound",
  invalid: "failure.cause.invalid",
  unavailable: "failure.cause.unavailable",
  internal: "failure.cause.internalError",
};

function causeMessage(cause: string): Message | undefined {
  const tool = /^tool_unsupported:([a-z][a-z0-9_-]{0,31})$/.exec(cause);
  if (tool) return { key: "failure.cause.toolUnsupported", params: { tool: tool[1] } };
  const exit = /^git_exit:([1-9][0-9]{0,2})$/.exec(cause);
  if (exit) return { key: "failure.cause.gitExit", params: { code: exit[1] } };
  return Object.hasOwn(causeKeys, cause) ? { key: causeKeys[cause] } : undefined;
}

// Both parts must be known; otherwise only the raw detail is shown.
export function failureDetailMessages(detail: string): { stage: Message; cause: Message } | undefined {
  const slash = detail.indexOf("/");
  if (slash <= 0) return undefined;
  const stage = detail.slice(0, slash);
  const cause = causeMessage(detail.slice(slash + 1));
  if (!Object.hasOwn(stageKeys, stage) || !cause) return undefined;
  return { stage: { key: stageKeys[stage] }, cause };
}
