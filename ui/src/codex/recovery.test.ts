import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { clearRecovery, readRecovery, writeRecovery } from "./recovery";
import { INITIAL_SESSIONS, recoveryRecordOf, reduceSessions } from "./sessionReducer";
import type { ApprovalRequest, RecoveryRecord, SessionSummary } from "./types";

const KEY = "homelab.codex.v1:thread-1";
let stored: Map<string, string>;

beforeEach(() => {
  stored = new Map();
  vi.stubGlobal("sessionStorage", {
    getItem: (key: string) => stored.get(key) ?? null,
    setItem: (key: string, value: string) => { stored.set(key, value); },
    removeItem: (key: string) => { stored.delete(key); },
  });
});
afterEach(() => vi.unstubAllGlobals());

const record: RecoveryRecord = { turnID: "turn-1", approvals: [{ id: "a1", kind: "command", decisions: ["accept", "decline"] }] };

describe("recovery record", () => {
  it("returns what was written and forgets it when cleared", () => {
    writeRecovery("thread-1", record);
    expect(readRecovery("thread-1")).toEqual(record);
    expect(readRecovery("thread-2")).toBeUndefined();
    clearRecovery("thread-1");
    expect(stored.size).toBe(0);
  });

  it("stores ids, kind and decisions only, whatever the approval carried", () => {
    const session: SessionSummary = { id: "thread-1", provider: "openai", model: "model-a", effort: "high", mode: "normal", generation: 1, created_at: "2026-12-11T00:00:00Z" };
    const approval: ApprovalRequest = { id: "a1", method: "item/commandExecution/requestApproval", threadId: "thread-1", turnId: "turn-1", itemId: "item-secret", kind: "kind-secret", command: "command-secret", cwd: "cwd-secret", reason: "reason-secret", decisions: ["accept", "cancel"] };
    let state = reduceSessions(INITIAL_SESSIONS, { type: "sessions", sessions: [session], restored: {}, at: 0 });
    state = reduceSessions(state, { type: "send/started", id: "thread-1", localID: "l1", text: "message-secret" });
    state = reduceSessions(state, { type: "notice", id: "thread-1", at: 0, notice: { type: "turn/started", thread_id: "thread-1", turn_id: "turn-1", status: "" } });
    state = reduceSessions(state, { type: "draft", id: "thread-1", text: "draft-secret" });
    state = reduceSessions(state, { type: "notice", id: "thread-1", at: 0, notice: { type: "approval", thread_id: "thread-1", turn_id: "turn-1", approval, supported: true } });
    writeRecovery("thread-1", recoveryRecordOf(state.feeds["thread-1"])!);
    expect(JSON.parse(stored.get(KEY)!)).toEqual({ turnID: "turn-1", approvals: [{ id: "a1", kind: "command", decisions: ["accept", "cancel"] }] });
    // Also when a caller hands over the whole approval.
    writeRecovery("thread-1", { turnID: "turn-1", approvals: [{ ...approval, kind: "command" }] });
    expect(stored.get(KEY)).not.toContain("secret");
  });

  it.each([
    ["not JSON", "{"],
    ["not an object", "[]"],
    ["without a turn", JSON.stringify({ approvals: [] })],
    ["with an empty turn", JSON.stringify({ turnID: "", approvals: [] })],
    ["longer than 8 KiB", JSON.stringify({ turnID: "turn-1", approvals: [], more: "x".repeat(8 * 1024) })],
  ])("removes a value that is %s", (_name, text) => {
    stored.set(KEY, text);
    expect(readRecovery("thread-1")).toBeUndefined();
    expect(stored.has(KEY)).toBe(false);
  });

  it("drops malformed approvals and unknown fields", () => {
    stored.set(KEY, JSON.stringify({ turnID: "turn-1", command: "x", approvals: [null, { id: "", kind: "command", decisions: ["accept"] }, { id: "a", kind: "other", decisions: ["accept"] }, { id: "b", kind: "command", decisions: ["acceptForSession"] }, { id: "c", kind: "fileChange", decisions: ["cancel", "acceptForSession", 7], command: "x" }] }));
    expect(readRecovery("thread-1")).toEqual({ turnID: "turn-1", approvals: [{ id: "c", kind: "fileChange", decisions: ["cancel"] }] });
  });

  it("keeps at most eight approvals, and none when the record would be too long", () => {
    const many = (id: string) => Array.from({ length: 12 }, (_, index) => ({ id: `${id}${index}`, kind: "command" as const, decisions: ["decline"] }));
    writeRecovery("thread-1", { turnID: "turn-1", approvals: many("a") });
    expect(readRecovery("thread-1")?.approvals).toHaveLength(8);
    writeRecovery("thread-1", { turnID: "turn-1", approvals: many("a".repeat(2_000)) });
    expect(readRecovery("thread-1")).toEqual({ turnID: "turn-1", approvals: [] });
  });

  it("does nothing without storage", () => {
    vi.stubGlobal("sessionStorage", undefined);
    expect(() => writeRecovery("thread-1", record)).not.toThrow();
    expect(readRecovery("thread-1")).toBeUndefined();
    expect(() => clearRecovery("thread-1")).not.toThrow();
  });
});
