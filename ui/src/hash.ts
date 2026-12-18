export type TaskFilterState = "all" | "active" | "attention" | "done";

export interface HashState {
  task?: string;
  repo?: string;
  state?: TaskFilterState;
  q?: string;
}

const VALID_STATES = new Set<string>(["all", "active", "attention", "done"]);

export function parseHash(hash: string): HashState {
  const cleaned = hash.startsWith("#") ? hash.slice(1) : hash;
  if (!cleaned || !cleaned.includes("=")) return {};
  const params = new URLSearchParams(cleaned);
  const out: HashState = {};
  const task = params.get("task")?.trim();
  const repo = params.get("repo")?.trim();
  const state = params.get("state")?.trim();
  const q = params.get("q");
  if (task) out.task = task;
  if (repo) out.repo = repo;
  if (state && VALID_STATES.has(state)) out.state = state as TaskFilterState;
  if (q && q.trim()) out.q = q;
  return out;
}

export function formatHash(state: HashState): string {
  const params = new URLSearchParams();
  if (state.task?.trim()) params.set("task", state.task.trim());
  if (state.repo?.trim()) params.set("repo", state.repo.trim());
  if (state.state && state.state !== "all") params.set("state", state.state);
  if (state.q?.trim()) params.set("q", state.q);
  const serialized = params.toString();
  return serialized ? `#${serialized}` : "";
}
