export type TaskState =
  | "RECEIVED"
  | "PLANNED"
  | "WAITING_FOR_CAPACITY"
  | "QUEUED"
  | "DISPATCHED"
  | "RUNNING"
  | "VALIDATING"
  | "PUBLISHING"
  | "SUCCEEDED"
  | "FAILED"
  | "BLOCKED"
  | "CANCELLED";

export interface Task {
  id: string;
  repository: string;
  base_ref: string;
  objective: string;
  execution_class: string;
  state: TaskState;
  created_at?: string;
  idempotency_key?: string;
}

export interface TaskEvent {
  id: string;
  type: string;
  created_at: string;
}

export interface AttemptRoute {
  mode: string;
  generation: number;
  provider: string;
  model: string;
  reasoning_effort: string;
}

export interface TaskAttempt {
  id: string;
  number: number;
  model_profile: string;
  state: string;
  // Read-only worker failure tokens of the attempt's failed turn, for example
  // setup_failed and source.budget/tool_unsupported:git.
  failure_code?: string;
  failure_detail?: string;
  route?: AttemptRoute;
}

export type WorkerModelProfile = "worker" | "worker-strong";

export interface TaskMessage {
  id: string;
  role: string;
  body: string;
  created_at: string;
}

export interface ContinuationResult {
  id: string;
  task_id: string;
  attempt_id: string;
  idempotency_key: string;
  state: string;
  error_summary?: string;
}

export interface CreateTaskInput {
  repository: string;
  base_ref: string;
  objective: string;
  idempotency_key: string;
}

export interface UIStatus {
  controller: string;
  tasks: number;
  intake_paused: boolean;
  read_only: boolean;
  toolchains?: string[];
}

export interface AttemptDiff {
  task_id: string;
  attempt_id: string;
  custody_reference: string;
  branch: string;
  base_commit: string;
  commit_sha: string;
  stat: string;
  diff: string;
  truncated?: boolean;
  remote_state?: string;
  pull_request_url?: string;
}
