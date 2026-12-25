export type RouteMode = "normal" | "quota_fallback" | "unknown";

export interface RoutingStatus {
  mode: RouteMode;
  observed_mode: RouteMode;
  observed_at: string | null;
  generation: number;
  fresh: boolean;
  published: boolean;
  can_start: boolean;
  fallback_enabled: boolean;
}

export interface SessionSummary {
  id: string;
  provider: string;
  model: string;
  effort: string;
  mode: string;
  generation: number;
  created_at: string;
}

export interface HistoryMessage {
  id: string;
  role: "user" | "assistant";
  text: string;
  truncated?: boolean;
}

export interface SessionHistory {
  messages: HistoryMessage[];
  truncated: boolean;
}

export type SessionNotice =
  | { type: "assistant_delta"; thread_id: string; turn_id: string; item_id: string; delta: string }
  // replayed: the turn was already running when this stream was opened.
  | { type: "turn/started" | "turn/completed"; thread_id: string; turn_id: string; status: string; replayed?: true }
  | { type: "stream_error"; message: string }
  | { type: "approval"; thread_id: string; turn_id: string; approval: ApprovalRequest; supported: boolean; error?: string };

export interface ApprovalRequest {
  id: string;
  method: string;
  threadId: string;
  turnId: string;
  itemId: string;
  kind?: string;
  command?: string;
  cwd?: string;
  reason?: string;
  decisions: string[];
}

export type TurnState =
  | { kind: "idle" }
  | { kind: "sending" }
  | { kind: "active"; turnID: string; interrupt?: InterruptState }
  // reloaded: the history was read successfully since the outcome became unknown.
  | { kind: "unknown"; reloaded: boolean }
  // A turn that ran before a page reload and may still run.
  | { kind: "recovered"; turnID: string; reloaded: boolean; interrupt?: InterruptState };
export type InterruptState = "requested" | "unconfirmed";

// All that is stored of an approval: no command, directory, reason or path.
export interface StoredApproval {
  id: string;
  kind: "command" | "fileChange";
  decisions: string[];
}
export interface RecoveryRecord {
  turnID: string;
  approvals: StoredApproval[];
}

export type PendingApproval =
  & ({ approval: ApprovalRequest; restored?: undefined } | { approval: StoredApproval; restored: true })
  & { shownAt: number; answer?: { decision: string; state: "sending" | "unconfirmed" } };
