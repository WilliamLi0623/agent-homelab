import { safeSession } from "../ui/storage";
import type { RecoveryRecord, StoredApproval } from "./types";

// What a reload in the same tab needs to interrupt a running turn and to
// answer its approval requests. Never what is being approved: no command,
// directory, reason or path, and no conversation text or draft.
const PREFIX = "homelab.codex.v1:";
const MAX_BYTES = 8 * 1024;
const MAX_APPROVALS = 8;
const DECISIONS = ["accept", "decline", "cancel"];

const sizeOf = (text: string) => new TextEncoder().encode(text).byteLength;

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

// Built from an allow-list, for writing as well as for reading: a field that
// is not named here cannot reach storage or the page.
function storedApproval(value: unknown): StoredApproval | undefined {
  if (!isRecord(value) || typeof value.id !== "string" || !value.id) return undefined;
  if (value.kind !== "command" && value.kind !== "fileChange") return undefined;
  if (!Array.isArray(value.decisions)) return undefined;
  const offered = value.decisions;
  const decisions = DECISIONS.filter((decision) => offered.includes(decision));
  return decisions.length ? { id: value.id, kind: value.kind, decisions } : undefined;
}

function storedApprovals(value: unknown): StoredApproval[] {
  if (!Array.isArray(value)) return [];
  return value.map(storedApproval).filter((approval) => approval !== undefined).slice(0, MAX_APPROVALS);
}

export function readRecovery(id: string): RecoveryRecord | undefined {
  const text = safeSession.get(PREFIX + id);
  if (text === undefined) return undefined;
  let value: unknown;
  try {
    value = sizeOf(text) <= MAX_BYTES ? JSON.parse(text) : undefined;
  } catch {
    value = undefined;
  }
  if (!isRecord(value) || typeof value.turnID !== "string" || !value.turnID) {
    clearRecovery(id);
    return undefined;
  }
  return { turnID: value.turnID, approvals: storedApprovals(value.approvals) };
}

export function writeRecovery(id: string, value: RecoveryRecord): void {
  const { turnID } = value;
  const candidates: RecoveryRecord[] = [{ turnID, approvals: storedApprovals(value.approvals) }, { turnID, approvals: [] }];
  // Without its approvals a long record still lets the turn be interrupted.
  const text = candidates.map((record) => JSON.stringify(record)).find((item) => sizeOf(item) <= MAX_BYTES);
  if (text === undefined) clearRecovery(id);
  else safeSession.set(PREFIX + id, text);
}

export function clearRecovery(id: string): void {
  safeSession.remove(PREFIX + id);
}
