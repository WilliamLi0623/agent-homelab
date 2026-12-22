export type TaskFilterState = "all" | "active" | "attention" | "done";

export interface HashState {
  task?: string;
  repo?: string;
  state?: TaskFilterState;
  q?: string;
  // The new-task view. Together with `task` it wins, and `task` is what closing
  // the form returns to.
  view?: "new";
}

const VALID_STATES = new Set<string>(["all", "active", "attention", "done"]);

const STATE_KEYS = ["task", "repo", "state", "q", "view"];

// True for an empty hash and for one that carries console state; false for a
// plain in-page anchor such as #main-content.
export function isStateHash(hash: string): boolean {
  const cleaned = hash.startsWith("#") ? hash.slice(1) : hash;
  if (!cleaned) return true;
  const params = new URLSearchParams(cleaned);
  return cleaned.includes("=") && STATE_KEYS.some((key) => params.has(key));
}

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
  if (params.get("view") === "new") out.view = "new";
  return out;
}

export function formatHash(state: HashState): string {
  const params = new URLSearchParams();
  if (state.task?.trim()) params.set("task", state.task.trim());
  if (state.repo?.trim()) params.set("repo", state.repo.trim());
  if (state.state && state.state !== "all") params.set("state", state.state);
  if (state.q?.trim()) params.set("q", state.q);
  if (state.view) params.set("view", state.view);
  const serialized = params.toString();
  return serialized ? `#${serialized}` : "";
}
