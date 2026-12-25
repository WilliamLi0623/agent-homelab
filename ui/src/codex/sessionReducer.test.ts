import { describe, expect, it } from "vitest";
import { followedSessions } from "./useSessionFeeds";
import { INITIAL_SESSIONS, recoveryRecordOf, reduceSessions, type SessionAction, type SessionsState } from "./sessionReducer";
import type { ApprovalRequest, RecoveryRecord, SessionNotice, SessionSummary } from "./types";

const summary = (id: string): SessionSummary => ({ id, provider: "openai", model: "model-a", effort: "high", mode: "normal", generation: 1, created_at: "2026-12-11T00:00:00Z" });
const run = (state: SessionsState, ...actions: SessionAction[]) => actions.reduce(reduceSessions, state);
const listed = (ids: string[], restored: Record<string, RecoveryRecord> = {}): SessionAction => ({ type: "sessions", sessions: ids.map(summary), restored, at: 5 });
const start = (...ids: string[]) => run(INITIAL_SESSIONS, listed(ids));
const notice = (value: SessionNotice, id = "a"): SessionAction => ({ type: "notice", id, notice: value, at: 10 });
const turn = (type: "turn/started" | "turn/completed", turnID: string, id = "a") => notice({ type, thread_id: id, turn_id: turnID, status: "" }, id);
const delta = (text: string, item = "i1", turnID = "t1") => notice({ type: "assistant_delta", thread_id: "a", turn_id: turnID, item_id: item, delta: text });
const request = (id: string, turnId = "t1"): ApprovalRequest => ({ id, method: "item/commandExecution/requestApproval", threadId: "a", turnId, itemId: "i", command: "go test", decisions: ["accept", "decline", "cancel"] });
const approval = (id: string, turnId = "t1", supported = true) => notice({ type: "approval", thread_id: "a", turn_id: turnId, approval: request(id, turnId), supported });
const send: SessionAction = { type: "send/started", id: "a", localID: "l1", text: "hello" };
const loading: SessionAction = { type: "history/loading", id: "a" };
const loaded = (...messages: [string, "user" | "assistant", string][]): SessionAction => ({ type: "history/loaded", id: "a", history: { truncated: false, messages: messages.map(([id, role, text]) => ({ id, role, text })) } });

describe("drafts and sends", () => {
  it("keeps one draft per session and clears only that of the sender", () => {
    const state = run(start("a", "b"), { type: "draft", id: "a", text: "for a" }, { type: "draft", id: "b", text: "for b" }, { type: "send/started", id: "a", localID: "l1", text: "for a" });
    expect(state.feeds.a.draft).toBe("");
    expect(state.feeds.b.draft).toBe("for b");
    expect(state.feeds.b.turn.kind).toBe("idle");
  });

  it("puts a refused text back before what was typed since, and unlocks", () => {
    const { a } = run(start("a"), send, { type: "draft", id: "a", text: "next" }, { type: "send/refused", id: "a", localID: "l1", text: "hello", messageKey: "error.tooLarge" }).feeds;
    expect(a).toMatchObject({ draft: "hello\nnext", refused: "error.tooLarge", turn: { kind: "idle" }, entries: [] });
  });

  it("unlocks an unknown send only after a history read that began later", () => {
    let state = run(start("a"), loading, send, { type: "send/unknown", id: "a", localID: "l1" });
    expect(state.feeds.a.entries[0].state).toBe("unknown");
    // This read began before the send: it proves nothing about it.
    state = run(state, loaded(), { type: "unlock", id: "a" });
    expect(state.feeds.a.turn).toEqual({ kind: "unknown", reloaded: false });
    state = run(state, loading, { type: "history/failed", id: "a", error: { status: 502, messageKey: "error.session.unavailable", errorClass: "unavailable" } }, { type: "unlock", id: "a" });
    expect(state.feeds.a.turn).toEqual({ kind: "unknown", reloaded: false });
    state = run(state, loading, loaded());
    expect(state.feeds.a.turn).toEqual({ kind: "unknown", reloaded: true });
    state = run(state, { type: "unlock", id: "a" });
    expect(state.feeds.a).toMatchObject({ turn: { kind: "idle" }, mayBeStuck: true });
    expect(run(state, send, { type: "send/accepted", id: "a", localID: "l1", turnID: "t2" }).feeds.a.mayBeStuck).toBe(false);
  });

  it("lets turn/started clear the lock, in either order", () => {
    expect(run(start("a"), send, { type: "send/unknown", id: "a", localID: "l1" }, turn("turn/started", "t1")).feeds.a.turn).toEqual({ kind: "active", turnID: "t1" });
    expect(run(start("a"), send, turn("turn/started", "t1"), { type: "send/unknown", id: "a", localID: "l1" }).feeds.a).toMatchObject({ turn: { kind: "active" }, entries: [{ state: "sent" }] });
  });

  it("gives the unknown message to the turn that starts, and shows it once", () => {
    const state = run(start("a"), send, { type: "send/unknown", id: "a", localID: "l1" }, turn("turn/started", "t1"));
    expect(state.feeds.a.entries).toEqual([{ id: "l1", role: "user", body: "hello", turnID: "t1", state: "sent" }]);
    const ended = run(state, turn("turn/completed", "t1"));
    expect(ended.feeds.a.entries[0].state).toBe("complete");
    // The first history read that succeeds.
    expect(run(ended, loading, loaded(["h1", "user", "hello"])).feeds.a.entries.map(({ id }) => id)).toEqual(["h1"]);
  });

  const again = { ...send, localID: "l2", text: "again" };
  const unknown = (localID: string): SessionAction => ({ type: "send/unknown", id: "a", localID });
  // The user unlocked after the first message, which is still unknown.
  const unlocked = () => run(start("a"), send, unknown("l1"), loading, loaded(), { type: "unlock", id: "a" });

  it("gives a turn to neither of two unknown messages it may belong to", () => {
    // The late start of the first one: the service refused the second.
    const state = run(unlocked(), again, unknown("l2"), turn("turn/started", "t1"));
    expect(state.feeds.a.turn).toEqual({ kind: "active", turnID: "t1" });
    for (const { entries } of [state.feeds.a, run(state, turn("turn/completed", "t1")).feeds.a]) {
      expect(entries.map(({ id, state: shown, turnID }) => [id, shown, turnID])).toEqual([["l1", "unknown", undefined], ["l2", "unknown", undefined]]);
    }
  });

  it("lets the reply settle a message sent after an unlock, not a turn that starts before it", () => {
    const late = run(unlocked(), again, turn("turn/started", "t1"));
    expect(late.feeds.a).toMatchObject({ turn: { kind: "active", turnID: "t1" }, entries: [{ id: "l1", state: "unknown" }, { id: "l2", state: "sending" }] });
    const lost = run(late, unknown("l2"), turn("turn/completed", "t1")).feeds.a;
    expect(lost.turn.kind).toBe("idle");
    expect(lost.entries).toMatchObject([{ id: "l1", state: "unknown" }, { id: "l2", state: "unknown" }]);
    const accepted: SessionAction = { type: "send/accepted", id: "a", localID: "l2", turnID: "t1" };
    expect(run(late, accepted).feeds.a.entries[1]).toMatchObject({ state: "sent", turnID: "t1" });
    expect(run(late, turn("turn/completed", "t1"), accepted).feeds.a).toMatchObject({ turn: { kind: "idle" }, entries: [{ state: "unknown" }, { state: "complete" }] });
  });

  it("gives no turn to an unknown message after an unlock", () => {
    const state = run(unlocked(), turn("turn/started", "t8"), turn("turn/completed", "t8"));
    expect(state.feeds.a.entries).toEqual([{ id: "l1", role: "user", body: "hello", state: "unknown" }]);
    // The first turn has cleared the doubt about the service, not about the message.
    expect(run(state, turn("turn/started", "t9"), turn("turn/completed", "t9")).feeds.a.entries).toEqual(state.feeds.a.entries);
  });

  it("leaves an earlier unknown message alone when a later one starts its turn", () => {
    const state = run(unlocked(), again, { type: "send/accepted", id: "a", localID: "l2", turnID: "t2" }, turn("turn/completed", "t2"), { ...send, localID: "l3", text: "third" }, unknown("l3"));
    expect(run(state, turn("turn/started", "t3")).feeds.a.entries).toMatchObject([{ id: "l1", state: "unknown" }, { id: "l2", state: "complete" }, { id: "l3", state: "sent", turnID: "t3" }]);
    // Also when a history read has already replaced the later one.
    const { entries } = run(state, loading, loaded(["h3", "user", "third"]), turn("turn/started", "t3")).feeds.a;
    expect(entries.find(({ id }) => id === "l1")).toMatchObject({ state: "unknown" });
    expect(entries.some(({ id }) => id === "l3")).toBe(false);
  });

  it("gives a message no turn that was known before it was sent", () => {
    const recovered = run(INITIAL_SESSIONS, listed(["a"], { a: { turnID: "t0", approvals: [] } }), loading, loaded(), { type: "unlock", id: "a" }, send);
    expect(run(recovered, unknown("l1"), turn("turn/started", "t0")).feeds.a.entries).toMatchObject([{ state: "unknown" }]);
    expect(run(recovered, turn("turn/started", "t0"), unknown("l1")).feeds.a.entries).toMatchObject([{ state: "unknown" }]);
  });

  it("gives the unknown message its turn also when an approval of that turn came first", () => {
    expect(run(start("a"), send, unknown("l1"), approval("r1"), turn("turn/started", "t1")).feeds.a.entries).toMatchObject([{ state: "sent", turnID: "t1" }]);
  });

  // Every new stream reports the running turn. It may be another tab's.
  const repeated = (turnID: string) => notice({ type: "turn/started", thread_id: "a", turn_id: turnID, status: "inProgress", replayed: true });

  it("settles no message by a running turn that a new stream repeats, and locks again after it", () => {
    for (const state of [run(start("a"), send, unknown("l1"), repeated("t1")), run(start("a"), send, repeated("t1"), unknown("l1"))]) {
      expect(state.feeds.a).toMatchObject({ turn: { kind: "active", turnID: "t1" }, entries: [{ id: "l1", state: "unknown" }] });
      const ended = run(state, turn("turn/completed", "t1"));
      expect(ended.feeds.a).toMatchObject({ turn: { kind: "unknown", reloaded: false }, entries: [{ id: "l1", state: "unknown" }] });
      expect(ended.feeds.a.entries[0].turnID).toBeUndefined();
      // Nor by a turn that starts after it.
      const next = run(ended, turn("turn/started", "t2"), turn("turn/completed", "t2")).feeds.a;
      expect(next).toMatchObject({ turn: { kind: "unknown" }, entries: [{ state: "unknown" }] });
      const checked = run(ended, loading, loaded(), { type: "unlock", id: "a" });
      expect(checked.feeds.a.turn).toEqual({ kind: "idle" });
      expect(run(checked, turn("turn/started", "t3"), turn("turn/completed", "t3")).feeds.a.turn).toEqual({ kind: "idle" });
    }
  });

  it("still lets the reply settle a message after a repeated turn", () => {
    const waiting = run(start("a"), send, repeated("t1"));
    expect(waiting.feeds.a.entries[0].state).toBe("sending");
    const accepted = (turnID: string): SessionAction => ({ type: "send/accepted", id: "a", localID: "l1", turnID });
    const own = run(waiting, accepted("t1"));
    expect(own.feeds.a).toMatchObject({ turn: { kind: "active", turnID: "t1" }, entries: [{ state: "sent", turnID: "t1" }] });
    expect(run(own, turn("turn/completed", "t1")).feeds.a).toMatchObject({ turn: { kind: "idle" }, entries: [{ state: "complete" }] });
    const ended = run(waiting, turn("turn/completed", "t1"));
    expect(ended.feeds.a.turn).toEqual({ kind: "sending" });
    expect(run(ended, accepted("t1")).feeds.a).toMatchObject({ turn: { kind: "idle" }, entries: [{ state: "complete" }] });
    // The other tab's turn ended without this page seeing it.
    const later = run(waiting, accepted("t2"));
    expect(later.feeds.a).toMatchObject({ turn: { kind: "active", turnID: "t2" }, recordTurn: "t2" });
    expect(run(later, turn("turn/completed", "t2")).feeds.a.turn).toEqual({ kind: "idle" });
    const refused: SessionAction = { type: "send/refused", id: "a", localID: "l1", text: "hello", messageKey: "error.tooLarge" };
    expect(run(waiting, refused).feeds.a).toMatchObject({ turn: { kind: "active", turnID: "t1" }, entries: [], draft: "hello" });
    expect(run(waiting, refused, turn("turn/completed", "t1")).feeds.a.turn).toEqual({ kind: "idle" });
  });

  it("does not revive a turn that ended before its reply arrived", () => {
    const { a } = run(start("a"), send, turn("turn/started", "t1"), turn("turn/completed", "t1"), { type: "send/accepted", id: "a", localID: "l1", turnID: "t1" }).feeds;
    expect(a.turn.kind).toBe("idle");
    expect(a.entries[0].state).toBe("complete");
    expect(run(start("a"), send, turn("turn/completed", "t1"), { type: "send/accepted", id: "a", localID: "l1", turnID: "t1" }).feeds.a.turn.kind).toBe("idle");
  });
});

describe("history", () => {
  it("shows a sent message once after the history has it", () => {
    const { a } = run(start("a"), loading, loaded(["h1", "user", "hello"], ["h2", "assistant", "hi"]), send, { type: "send/accepted", id: "a", localID: "l1", turnID: "t1" }, delta("bye", "h4"), turn("turn/completed", "t1"), loading,
      loaded(["h1", "user", "hello"], ["h2", "assistant", "hi"], ["h3", "user", "hello"], ["h4", "assistant", "bye bye"])).feeds;
    expect(a.entries.map(({ id, body }) => [id, body])).toEqual([["h1", "hello"], ["h2", "hi"], ["h3", "hello"], ["h4", "bye bye"]]);
  });

  it("ignores a replayed delta for a message that came whole from the history", () => {
    const state = run(start("a"), loading, loaded(["i1", "assistant", "hello"]), delta("hello"));
    expect(state.feeds.a.entries[0].body).toBe("hello");
    // Its turn is known to be writing: the delta is new text.
    expect(run(state, turn("turn/started", "t1"), delta(" world")).feeds.a.entries[0].body).toBe("hello world");
  });

  it("keeps each session's own status", () => {
    const { a, b } = run(start("a", "b"), loading, { type: "history/failed", id: "a", error: { status: 502, messageKey: "error.session.unavailable", errorClass: "unavailable" } }, { type: "history/loading", id: "b" }).feeds;
    expect([a.history, b.history]).toEqual(["failed", "loading"]);
  });
});

describe("approvals", () => {
  it("removes the cards of a turn that ended, and says so", () => {
    const { a } = run(start("a"), turn("turn/started", "t1"), approval("r1"), approval("r2"), turn("turn/completed", "t1")).feeds;
    expect(a.approvals).toEqual([]);
    expect(a.notices).toEqual([{ id: 1, message: { key: "session.approval.turnEnded" } }]);
    expect(recoveryRecordOf(a)).toBeUndefined();
    // Requests and events travel separately: this one came too late.
    expect(run({ ...INITIAL_SESSIONS, feeds: { a } }, approval("r3")).feeds.a).toMatchObject({ approvals: [], turn: { kind: "idle" } });
  });

  it("treats a turn that asks as running", () => {
    expect(run(start("a"), approval("r1", "t9")).feeds.a.turn).toEqual({ kind: "active", turnID: "t9" });
  });

  it("drops the card on 409 and keeps that message until it is dismissed", () => {
    let state = run(start("a"), turn("turn/started", "t1"), approval("r1"), approval("r2"), { type: "approval/conflict", id: "a", approvalID: "r1" }, turn("turn/completed", "t1"));
    expect(state.feeds.a.notices[1]).toEqual({ id: 1, message: { key: "session.approval.conflict" } });
    state = run(state, { type: "notice/dismissed", id: "a", noticeID: 1 });
    expect(state.feeds.a.notices).toEqual([{ id: 2, message: { key: "session.approval.turnEnded" } }]);
  });

  it("raises a repeated notice again, with a new id and in front", () => {
    const error = (message: string) => notice({ type: "stream_error", message });
    const first = run(start("a", "b"), error("one"), approval("r1", "t1", false));
    expect(first.feeds.a.notices).toEqual([
      { id: 2, message: { key: "session.approval.unsupported" } },
      { id: 1, message: { key: "error.session.stream", params: { detail: "one" } } },
    ]);
    const again = run(first, error("two"));
    expect(again.feeds.a.notices).toEqual([
      { id: 3, message: { key: "error.session.stream", params: { detail: "two" } } },
      { id: 2, message: { key: "session.approval.unsupported" } },
    ]);
    // A notice that stays is the same object: the dock tells them apart by it.
    expect(again.feeds.a.notices[1]).toBe(first.feeds.a.notices[0]);
    expect(again.feeds.b.notices).toEqual([]);
  });

  it("dismisses the named notice only, and never uses its id again", () => {
    const state = run(start("a"), approval("r1", "t1", false), { type: "approval/conflict", id: "a", approvalID: "x" }, { type: "approval/refused", id: "a", approvalID: "x", messageKey: "error.request" });
    const left = run(state, { type: "notice/dismissed", id: "a", noticeID: 2 });
    expect(left.feeds.a.notices.map(({ id }) => id)).toEqual([3, 1]);
    expect(run(left, { type: "notice/dismissed", id: "a", noticeID: 2 }).feeds.a.notices.map(({ id }) => id)).toEqual([3, 1]);
    const emptied = run(left, { type: "notice/dismissed", id: "a", noticeID: 3 }, { type: "notice/dismissed", id: "a", noticeID: 1 }, { type: "approval/conflict", id: "a", approvalID: "x" });
    expect(emptied.feeds.a.notices.map(({ id }) => id)).toEqual([4]);
  });

  it("gives equal results when React calls it twice", () => {
    const state = run(start("a"), turn("turn/started", "t1"), approval("r1"), approval("r2", "t1", false));
    const before = structuredClone(state.feeds.a.notices);
    for (const action of [turn("turn/completed", "t1"), approval("r3", "t1", false), { type: "notice/dismissed", id: "a", noticeID: 1 } as const]) {
      expect(reduceSessions(state, action)).toEqual(reduceSessions(state, action));
    }
    expect(state.feeds.a.notices).toEqual(before);
  });

  it("reports an unsupported request without counting it", () => {
    const { a } = run(start("a"), approval("r1", "t1", false)).feeds;
    expect(a.approvals).toEqual([]);
    expect(a.notices).toEqual([{ id: 1, message: { key: "session.approval.unsupported" } }]);
    expect(a.activity.map(({ label }) => label.key)).toEqual(["session.activity.approvalUnsupported"]);
  });
});

describe("recovery and the session list", () => {
  const record: RecoveryRecord = { turnID: "t1", approvals: [{ id: "r1", kind: "command", decisions: ["accept", "decline"] }] };

  it("restores a turn and its cards, and replaces a card when the request is replayed", () => {
    const state = run(INITIAL_SESSIONS, listed(["a"], { a: record }));
    expect(state.feeds.a.turn).toEqual({ kind: "recovered", turnID: "t1", reloaded: false });
    expect(state.feeds.a.approvals).toMatchObject([{ restored: true, approval: { id: "r1" }, shownAt: 5 }]);
    expect(recoveryRecordOf(state.feeds.a)).toEqual(record);
    const replayed = run(state, turn("turn/started", "t1"), approval("r1")).feeds.a;
    expect(replayed.approvals).toHaveLength(1);
    expect(replayed.approvals[0]).toMatchObject({ approval: { command: "go test" }, shownAt: 10 });
    expect(replayed.approvals[0].restored).toBeUndefined();
  });

  it("starts a new record when another turn starts", () => {
    const { a } = run(INITIAL_SESSIONS, listed(["a"], { a: record }), turn("turn/started", "t2")).feeds;
    expect(recoveryRecordOf(a)).toEqual({ turnID: "t2", approvals: [] });
  });

  it("marks a missing session as gone, keeps its draft and forgets its turn", () => {
    const state = run(start("a", "b"), turn("turn/started", "t1"), { type: "draft", id: "a", text: "kept" }, listed(["b"]));
    expect(state.feeds.a).toMatchObject({ gone: true, draft: "kept", turn: { kind: "idle" } });
    expect(recoveryRecordOf(state.feeds.a)).toBeUndefined();
    expect(state.summaries.a.id).toBe("a");
  });

  it("follows the open session and the three most recently opened running ones", () => {
    const ids = ["a", "b", "c", "d", "e", "f"];
    let state = start(...ids);
    for (const id of ["b", "c", "d", "e"]) state = run(state, { type: "opened", id }, turn("turn/started", "t1", id));
    state = run(state, { type: "opened", id: "a" });
    expect(followedSessions(state, "a")).toEqual(["a", "e", "d", "c"]);
    expect(followedSessions(state, undefined)).toEqual(["e", "d", "c"]);
    expect(followedSessions(state, "missing")).toHaveLength(3);
  });
});
