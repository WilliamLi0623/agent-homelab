import { ACTIVE_TASK_STATES } from "../components/labels";
import { deriveRetryIdempotencyKey } from "../components/publishCommand";
import type { Task, TaskAttempt } from "../types";

// The only definition of the three groups. The chip counts, the list and
// "Next to check" all come from here.

// What the list knows about a task's attempts: the task list itself has no
// attempt state and no failure code.
export interface AttemptPeek {
  hasUnknown: boolean;
  attemptState?: string;
  failureCode?: string;
  failureDetail?: string;
}

export interface TaskGroup {
  id: "attention" | "active" | "done";
  tasks: Task[];
  // Attention only: old failures behind a fold. They still count.
  older: Task[];
}

const OLDER_THAN_MS = 7 * 24 * 60 * 60 * 1000;
const GROUP_IDS = ["attention", "active", "done"] as const;

export function toPeek(attempts: TaskAttempt[]): AttemptPeek {
  const latest = attempts.reduce<TaskAttempt | undefined>((best, item) => (!best || item.number > best.number ? item : best), undefined);
  return {
    hasUnknown: attempts.some((attempt) => attempt.state === "UNKNOWN"),
    attemptState: latest?.state,
    failureCode: latest?.failure_code,
    failureDetail: latest?.failure_detail,
  };
}

const identity = (repository: string, key: string) => JSON.stringify([repository, key]);
const retryIdentity = (task: Task) => identity(task.repository, deriveRetryIdempotencyKey(task.idempotency_key?.trim() || task.id));

function keysOf(tasks: Task[]): ReadonlySet<string> {
  return new Set(tasks.flatMap((task) => (task.idempotency_key?.trim() ? [identity(task.repository, task.idempotency_key.trim())] : [])));
}

// Exact, not a guess: the retry card carries the key derived from this task's
// key, in the same repository. A similar title proves nothing.
export function isRetried(task: Task, tasks: Task[]): boolean {
  return keysOf(tasks).has(retryIdentity(task));
}

export function retriedIDs(tasks: Task[]): ReadonlySet<string> {
  const keys = keysOf(tasks);
  return new Set(tasks.filter((task) => keys.has(retryIdentity(task))).map((task) => task.id));
}

export function groupOf(task: Task, peek: AttemptPeek | undefined, retried: boolean): TaskGroup["id"] {
  if (peek?.hasUnknown) return "attention";
  if ((task.state === "FAILED" || task.state === "BLOCKED") && !retried) return "attention";
  return ACTIVE_TASK_STATES.has(task.state) ? "active" : "done";
}

export interface GroupOptions {
  now: number;
  selectedID?: string;
  // Tasks whose state changed while this page was open: never folded.
  changedIDs: ReadonlySet<string>;
  // From retriedIDs() over every loaded task: the retry may be filtered out.
  retried?: ReadonlySet<string>;
}

// Always the three groups, in display order. Each task is in exactly one.
export function groupTasks(tasks: Task[], peeks: ReadonlyMap<string, AttemptPeek>, { now, selectedID, changedIDs, retried = retriedIDs(tasks) }: GroupOptions): TaskGroup[] {
  const groups = GROUP_IDS.map((id): TaskGroup => ({ id, tasks: [], older: [] }));
  for (const task of tasks) {
    const peek = peeks.get(task.id);
    const id = groupOf(task, peek, retried.has(task.id));
    const group = groups[GROUP_IDS.indexOf(id)];
    const createdAt = task.created_at ? Date.parse(task.created_at) : Number.NaN;
    const folded = id === "attention" && task.state === "FAILED" && !peek?.hasUnknown && task.id !== selectedID && !changedIDs.has(task.id) && now - createdAt > OLDER_THAN_MS;
    (folded ? group.older : group.tasks).push(task);
  }
  return groups;
}

export function matchesFilters(task: Task, { repo, query }: { repo: string; query: string }): boolean {
  if (repo && task.repository !== repo) return false;
  const text = query.trim().toLowerCase();
  return !text || [task.objective, task.repository, task.id, task.idempotency_key].some((value) => value?.toLowerCase().includes(text));
}

export function groupSize(group: TaskGroup | undefined): number {
  return group ? group.tasks.length + group.older.length : 0;
}

// The attention tasks to visit after the open one, wrapping. The order is that
// of `tasks`, not of the fold: opening a folded task takes it out of the fold,
// and an order that followed it would go back and forth between two tasks.
export function attentionAfter(tasks: Task[], groups: TaskGroup[], openID: string | undefined): string[] {
  const attention = groups.find((group) => group.id === "attention");
  const wanted = new Set([...(attention?.tasks ?? []), ...(attention?.older ?? [])].map((task) => task.id));
  const start = tasks.findIndex((task) => task.id === openID) + 1;
  return [...tasks.slice(start), ...tasks.slice(0, start)].map((task) => task.id).filter((id) => id !== openID && wanted.has(id));
}
