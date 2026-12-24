import type { UIErrorLike } from "./errors";

// One health value per page, fed by every read. Pure: the caller passes the
// time. Priority: expired, denied, outage, late, ok, checking.
export type HealthSource = "list" | "detail" | "status";
export type HealthEvent = { source: HealthSource; at: number } & ({ type: "success" } | { type: "failure"; error: UIErrorLike });

export interface SourceHealth {
  readonly lastSuccess?: number;
  readonly failures: number;
  readonly firstFailureAt?: number;
  readonly error?: UIErrorLike;
}
export interface HealthState {
  readonly list: SourceHealth;
  readonly detail: SourceHealth;
  readonly status: SourceHealth;
  readonly blocked?: { readonly kind: "expired" | "denied"; readonly source: HealthSource; readonly error: UIErrorLike };
}
export type PageHealth = { kind: "checking" | "ok" | "late" | "outage" | "expired" | "denied"; asOf?: number; error?: UIErrorLike };

export const OUTAGE_AFTER_MS = 30_000;

const untouched: SourceHealth = { failures: 0 };
export const INITIAL_HEALTH: HealthState = { list: untouched, detail: untouched, status: untouched };

function blockedKind(error: UIErrorLike): "expired" | "denied" | undefined {
  if (error.errorClass === "access-session") return "expired";
  if (error.errorClass === "auth" || error.errorClass === "upstream-auth") return "denied";
  return undefined;
}

export function reduceHealth(state: HealthState, event: HealthEvent): HealthState {
  if (event.type === "success") {
    return { ...state, [event.source]: { lastSuccess: event.at, failures: 0 }, blocked: undefined };
  }
  const kind = blockedKind(event.error);
  if (kind) {
    if (state.blocked?.kind === "expired" && kind === "denied") return state;
    return { ...state, blocked: { kind, source: event.source, error: event.error } };
  }
  // The answer to the detail read is that the task does not exist for this
  // page. Something answered, and no later read of that task would end the
  // streak, so the bar would outlive the outage. This narrows the rule of the
  // UI spec that not-found never feeds health: it still starts and lengthens no
  // streak, and it is no success, so the time of the data stays.
  if (event.error.errorClass === "not-found" && event.source === "detail") {
    return { ...state, detail: { lastSuccess: state.detail.lastSuccess, failures: 0 } };
  }
  // Every other class describes one request, not the connection. The mode read
  // has its own chip and never reports an outage.
  if (event.error.errorClass !== "unavailable" || event.source === "status") return state;
  const previous = state[event.source];
  return {
    ...state,
    [event.source]: { ...previous, failures: previous.failures + 1, firstFailureAt: previous.firstFailureAt ?? event.at, error: event.error },
  };
}

const DATA_SOURCES = ["list", "detail"] as const;

export function pageHealth(state: HealthState, now: number): PageHealth {
  if (state.blocked) {
    const { kind, source, error } = state.blocked;
    const known = DATA_SOURCES.map((item) => state[item].lastSuccess).filter((at) => at !== undefined);
    const own = source === "status" ? undefined : state[source].lastSuccess;
    return { kind, asOf: own ?? (known.length ? Math.min(...known) : undefined), error };
  }
  const failing = DATA_SOURCES.map((item) => state[item]).filter((item) => item.failures > 0);
  const out = failing.filter((item) => item.failures >= 2 || now - (item.firstFailureAt ?? now) >= OUTAGE_AFTER_MS);
  // With both sources out, the older data decides what the bar may claim. A
  // source that never answered has its own error in its region.
  const oldest = (items: SourceHealth[]) => items.slice().sort((a, b) => (a.lastSuccess ?? Infinity) - (b.lastSuccess ?? Infinity))[0];
  const worst = oldest(out) ?? oldest(failing);
  if (worst) return { kind: out.length ? "outage" : "late", asOf: worst.lastSuccess, error: worst.error };
  const answered = DATA_SOURCES.some((item) => state[item].lastSuccess !== undefined);
  return { kind: answered ? "ok" : "checking", asOf: oldest(DATA_SOURCES.map((item) => state[item])).lastSuccess };
}
