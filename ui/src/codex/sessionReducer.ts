import type { Message, MessageKey } from "../i18n/types";
import type { UIErrorLike } from "../ui/errors";
import type { SessionConnection } from "./api";
import { MAX_ENTRIES, mergeHistoryEntries, withoutConfirmed, type ConversationEntry } from "./history";
import type { InterruptState, PendingApproval, RecoveryRecord, SessionHistory, SessionNotice, SessionSummary, StoredApproval, TurnState } from "./types";

// Everything the page knows about each session, keyed by session id, so one
// session's draft, history status or approval can never show in another.

export interface ActivityEntry {
  id: string;
  label: Message;
  // An answer is itself translated text, so it cannot be a fixed parameter.
  decision?: string;
}

// One occurrence of a warning. The object stays the same until it is removed.
export interface QueuedNotice {
  id: number;
  message: Message;
}

export interface SessionFeed {
  entries: ConversationEntry[];
  history: "none" | "loading" | "ready" | "failed";
  historyError?: UIErrorLike;
  // Ids that a history read returned; undefined before the first one.
  readIDs?: ReadonlySet<string>;
  truncated: boolean;
  turn: TurnState;
  // Whether the history read under way began after the turn became uncertain.
  readCounts: boolean;
  // The local message that a turn in the state "unknown" is about. Older ones
  // may still be shown as unknown after an unlock.
  unknownEntry?: string;
  // The turn that was known when the last message was sent. It cannot be the
  // turn of that message, even when its start is reported again.
  turnBeforeSend?: string;
  // A new stream reported a running turn while a message waited for its reply or
  // had an unknown outcome. Nobody can tell whether the turn is that message's, so
  // from then on no start settles the message, and this state returns when the
  // turn ends. Only the reply or the user ends it.
  sendInDoubt?: "sending" | "unknown";
  // The turn the recovery record is about. It outlives an unlock, because only
  // the end of the turn or a newer turn settles it.
  recordTurn?: string;
  lastCompleted?: string;
  approvals: PendingApproval[];
  // Shown above the composer until dismissed, the newest first.
  notices: QueuedNotice[];
  // How many notices were ever raised; the id of the latest one.
  noticeCount: number;
  activity: ActivityEntry[];
  draft: string;
  refused?: MessageKey;
  // The user unlocked an uncertain send: a second failure means the service
  // has locked the session.
  mayBeStuck: boolean;
  unknownRouteAccepted: boolean;
  connection: "idle" | SessionConnection;
  retryAt?: number;
  gone: boolean;
}

export interface SessionsState {
  feeds: Readonly<Record<string, SessionFeed>>;
  // The last known description, kept for a session that is gone.
  summaries: Readonly<Record<string, SessionSummary>>;
  // The most recently opened first.
  opened: readonly string[];
}

export type SessionAction =
  | { type: "sessions"; sessions: SessionSummary[]; restored: Readonly<Record<string, RecoveryRecord>>; at: number }
  | { type: "created"; session: SessionSummary; turnID: string; prompt: string }
  | { type: "opened"; id: string }
  | { type: "gone"; id: string }
  | { type: "notice"; id: string; notice: SessionNotice; at: number }
  | { type: "connection"; id: string; connection: SessionFeed["connection"]; retryAt?: number }
  | { type: "history/loading"; id: string }
  | { type: "history/loaded"; id: string; history: SessionHistory }
  | { type: "history/failed"; id: string; error: UIErrorLike }
  | { type: "draft"; id: string; text: string }
  | { type: "send/started"; id: string; localID: string; text: string }
  | { type: "send/accepted"; id: string; localID: string; turnID: string }
  | { type: "send/refused"; id: string; localID: string; text: string; messageKey: MessageKey }
  | { type: "send/unknown"; id: string; localID: string }
  | { type: "unlock"; id: string }
  | { type: "route/accepted"; id: string }
  | { type: "interrupt"; id: string; turnID: string; state: InterruptState }
  | { type: "approval/sending"; id: string; approvalID: string; decision: string }
  | { type: "approval/answered"; id: string; approvalID: string; decision: string }
  | { type: "approval/conflict"; id: string; approvalID: string }
  | { type: "approval/unconfirmed"; id: string; approvalID: string }
  | { type: "approval/refused"; id: string; approvalID: string; messageKey: MessageKey }
  | { type: "notice/dismissed"; id: string; noticeID: number };

export const INITIAL_SESSIONS: SessionsState = { feeds: {}, summaries: {}, opened: [] };

const MAX_ACTIVITY = 12;

const EMPTY_FEED: SessionFeed = {
  entries: [], history: "none", truncated: false, turn: { kind: "idle" }, readCounts: false, approvals: [], notices: [], noticeCount: 0, activity: [],
  draft: "", mayBeStuck: false, unknownRouteAccepted: false, connection: "idle", gone: false,
};

// The kind of a supported request. The server's own free-form kind is not
// checked text and is not used.
export function approvalKind(pending: PendingApproval): StoredApproval["kind"] {
  if (pending.restored) return pending.approval.kind;
  return pending.approval.method === "item/fileChange/requestApproval" ? "fileChange" : "command";
}

// The turn that is known, or was known before a reload, to be running.
export function runningTurn(feed: SessionFeed): string | undefined {
  return feed.turn.kind === "active" || feed.turn.kind === "recovered" ? feed.turn.turnID : undefined;
}

// What recovery.ts may store for this session, field by field.
export function recoveryRecordOf(feed: SessionFeed): RecoveryRecord | undefined {
  const turnID = feed.recordTurn;
  if (turnID === undefined) return undefined;
  const own = feed.approvals.filter((pending) => pending.restored || pending.approval.turnId === turnID);
  return {
    turnID,
    approvals: own.slice(0, 8).map((pending) => ({ id: pending.approval.id, kind: approvalKind(pending), decisions: [...pending.approval.decisions] })),
  };
}

function withActivity(feed: SessionFeed, entry: ActivityEntry): ActivityEntry[] {
  return [...feed.activity.filter(({ id }) => id !== entry.id), entry].slice(-MAX_ACTIVITY);
}

// A repeat is news: it takes the place of the older notice of its kind, as a
// new entry, so the list cannot grow beyond one entry of each kind.
function withNotice(feed: SessionFeed, message: Message): Pick<SessionFeed, "notices" | "noticeCount"> {
  const id = feed.noticeCount + 1;
  return { notices: [{ id, message }, ...feed.notices.filter((notice) => notice.message.key !== message.key)], noticeCount: id };
}

function updateEntry(feed: SessionFeed, id: string, change: Partial<ConversationEntry>): ConversationEntry[] {
  return feed.entries.map((entry) => entry.id === id ? { ...entry, ...change } : entry);
}

function withDelta(feed: SessionFeed, notice: Extract<SessionNotice, { type: "assistant_delta" }>): SessionFeed {
  const { item_id: id, turn_id: turnID, delta } = notice;
  const index = feed.entries.findIndex((entry) => entry.role === "assistant" && entry.id === id);
  if (index < 0) return { ...feed, entries: [...feed.entries, { id, role: "assistant" as const, body: delta, turnID }].slice(-MAX_ENTRIES) };
  // The server buffers deltas while nobody listens. A message that came whole
  // from the history already contains them, unless its turn is still writing.
  if (feed.readIDs?.has(id) && !(feed.turn.kind === "active" && feed.turn.turnID === turnID)) return feed;
  return { ...feed, entries: feed.entries.map((entry, at) => at === index ? { ...entry, body: entry.body + delta, turnID } : entry) };
}

// A session has one turn at a time: a new one ends the approvals of the last.
// It also answers a send that waits for its reply or whose outcome was unknown,
// so that message is its own. After an unlock it may as well be the late start
// of the earlier message, and then no message is settled by it. Nor is one by a
// replayed start, which may be that of another tab's message.
function turnStarted(feed: SessionFeed, turnID: string, replayed = false): SessionFeed {
  const sameTurn = feed.recordTurn === turnID;
  const approvals = feed.approvals.filter((pending) => pending.restored ? sameTurn : pending.approval.turnId === turnID);
  const waiting = feed.turn.kind === "sending" || feed.turn.kind === "unknown" ? feed.turn.kind : undefined;
  const sendInDoubt = feed.sendInDoubt ?? (replayed ? waiting : undefined);
  const answersSend = !sendInDoubt && !feed.mayBeStuck && turnID !== feed.turnBeforeSend;
  const uncertain = feed.turn.kind === "unknown" ? feed.unknownEntry : undefined;
  return {
    ...feed,
    turn: feed.turn.kind === "active" && feed.turn.turnID === turnID ? feed.turn : { kind: "active", turnID },
    sendInDoubt,
    recordTurn: turnID,
    approvals,
    ...(approvals.length < feed.approvals.length && withNotice(feed, { key: "session.approval.turnEnded" })),
    mayBeStuck: false,
    entries: feed.entries.map((entry) => answersSend && (entry.state === "sending" || entry.id === uncertain) ? { ...entry, turnID, state: "sent" as const } : entry),
    activity: withActivity(feed, { id: `start-${turnID}`, label: { key: "session.activity.turnStarted" } }),
  };
}

function afterTurn({ sendInDoubt }: SessionFeed): TurnState {
  if (sendInDoubt === undefined) return { kind: "idle" };
  return sendInDoubt === "sending" ? { kind: "sending" } : { kind: "unknown", reloaded: false };
}

function turnCompleted(feed: SessionFeed, turnID: string, status: string): SessionFeed {
  const own = feed.recordTurn === turnID;
  const approvals = feed.approvals.filter((pending) => pending.restored ? !own : pending.approval.turnId !== turnID);
  return {
    ...feed,
    turn: runningTurn(feed) === turnID ? afterTurn(feed) : feed.turn,
    recordTurn: own ? undefined : feed.recordTurn,
    lastCompleted: turnID,
    approvals,
    ...(approvals.length < feed.approvals.length && withNotice(feed, { key: "session.approval.turnEnded" })),
    entries: feed.entries.map((entry) => entry.turnID === turnID ? { ...entry, state: "complete" as const } : entry),
    activity: withActivity(feed, { id: `complete-${turnID}`, label: status ? { key: "session.activity.turnCompletedStatus", params: { status } } : { key: "session.activity.turnCompleted" } }),
  };
}

function approvalArrived(before: SessionFeed, notice: Extract<SessionNotice, { type: "approval" }>, at: number): SessionFeed {
  const { approval } = notice;
  let feed = before;
  if (!notice.supported) {
    return {
      ...feed,
      ...withNotice(feed, { key: "session.approval.unsupported" }),
      activity: withActivity(feed, { id: `unsupported-${approval.id}`, label: { key: "session.activity.approvalUnsupported" } }),
    };
  }
  // Events and requests travel separately, so a request can come after the end
  // of its turn. Nothing waits for the answer then.
  if (feed.lastCompleted === approval.turnId) return { ...feed, ...withNotice(feed, { key: "session.approval.turnEnded" }) };
  // A turn that asks is running, also when its start was not seen here. Only
  // turn/started itself clears an uncertain send.
  if (feed.turn.kind !== "sending" && feed.turn.kind !== "unknown" && runningTurn(feed) !== approval.turnId) feed = turnStarted(feed, approval.turnId);
  const present = feed.approvals.find((pending) => pending.approval.id === approval.id);
  const arrived: PendingApproval = { approval, shownAt: at, ...(present?.answer ? { answer: present.answer } : {}) };
  return {
    ...feed,
    recordTurn: approval.turnId,
    approvals: present ? feed.approvals.map((pending) => pending === present ? arrived : pending) : [...feed.approvals, arrived],
    activity: withActivity(feed, { id: `requested-${approval.id}`, label: { key: "session.activity.approvalRequested" } }),
  };
}

function noticeReceived(feed: SessionFeed, notice: SessionNotice, at: number): SessionFeed {
  switch (notice.type) {
    case "assistant_delta": return withDelta(feed, notice);
    case "turn/started": return turnStarted(feed, notice.turn_id, notice.replayed);
    case "turn/completed": return turnCompleted(feed, notice.turn_id, notice.status);
    case "approval": return approvalArrived(feed, notice, at);
    case "stream_error": return { ...feed, ...withNotice(feed, { key: "error.session.stream", params: { detail: notice.message } }) };
  }
}

function historyLoaded(feed: SessionFeed, history: SessionHistory): SessionFeed {
  const live = withoutConfirmed(history.messages, feed.entries, feed.readIDs);
  const entries = mergeHistoryEntries(history.messages, live, feed.readIDs);
  const shown = new Set(entries.map(({ id }) => id));
  const readIDs = new Set([...(feed.readIDs ?? []), ...history.messages.map(({ id }) => id)].filter((id) => shown.has(id)));
  const uncertain = feed.turn.kind === "unknown" || feed.turn.kind === "recovered";
  return {
    ...feed, entries, readIDs, history: "ready", historyError: undefined, truncated: history.truncated, readCounts: false,
    turn: uncertain && feed.readCounts ? { ...feed.turn, reloaded: true } as TurnState : feed.turn,
  };
}

function withoutApproval(feed: SessionFeed, approvalID: string): PendingApproval[] {
  return feed.approvals.filter((pending) => pending.approval.id !== approvalID);
}

function withAnswer(feed: SessionFeed, approvalID: string, answer: PendingApproval["answer"]): PendingApproval[] {
  return feed.approvals.map((pending) => pending.approval.id === approvalID ? { ...pending, answer } : pending);
}

function markGone(feed: SessionFeed): SessionFeed {
  if (feed.gone) return feed;
  return { ...feed, gone: true, turn: { kind: "idle" }, sendInDoubt: undefined, recordTurn: undefined, approvals: [], connection: "idle", retryAt: undefined };
}

type FeedAction = Exclude<SessionAction, { type: "sessions" | "created" | "opened" }>;

function reduceFeed(feed: SessionFeed, action: FeedAction): SessionFeed {
  switch (action.type) {
    case "gone": return markGone(feed);
    case "notice": return noticeReceived(feed, action.notice, action.at);
    case "connection": return { ...feed, connection: action.connection, retryAt: action.retryAt };
    case "history/loading": return { ...feed, history: "loading", readCounts: feed.turn.kind === "unknown" || feed.turn.kind === "recovered" };
    case "history/loaded": return historyLoaded(feed, action.history);
    case "history/failed": return { ...feed, history: "failed", historyError: action.error, readCounts: false };
    case "draft": return { ...feed, draft: action.text };
    case "send/started": return {
      ...feed, draft: "", refused: undefined, turn: { kind: "sending" }, sendInDoubt: undefined, turnBeforeSend: feed.recordTurn, readCounts: false,
      entries: [...feed.entries, { id: action.localID, role: "user" as const, body: action.text, state: "sending" as const }].slice(-MAX_ENTRIES),
    };
    case "send/accepted": {
      // The stream may have reported the whole turn before this reply.
      const over = feed.lastCompleted === action.turnID;
      // The reply names the turn. A replayed one was another tab's if it differs.
      const waiting = feed.turn.kind === "sending" || (feed.sendInDoubt !== undefined && !over && runningTurn(feed) !== action.turnID);
      return {
        ...feed,
        mayBeStuck: false,
        sendInDoubt: undefined,
        turn: !waiting ? feed.turn : over ? { kind: "idle" } : { kind: "active", turnID: action.turnID },
        recordTurn: waiting && !over ? action.turnID : feed.recordTurn,
        entries: updateEntry(feed, action.localID, { turnID: action.turnID, state: over ? "complete" : "sent" }),
      };
    }
    case "send/refused": return {
      ...feed,
      turn: feed.turn.kind === "sending" ? { kind: "idle" } : feed.turn,
      sendInDoubt: undefined,
      entries: feed.entries.filter(({ id }) => id !== action.localID),
      draft: feed.draft ? `${action.text}\n${feed.draft}` : action.text,
      refused: action.messageKey,
    };
    case "send/unknown":
      // A turn started first. The outcome is known if the message got that turn.
      if (feed.turn.kind !== "sending") {
        const waiting = feed.entries.some(({ id, state }) => id === action.localID && state === "sending");
        if (!waiting) return feed;
        const doubt = feed.sendInDoubt && { sendInDoubt: "unknown" as const, unknownEntry: action.localID };
        return { ...feed, ...doubt, entries: updateEntry(feed, action.localID, { state: "unknown" }) };
      }
      return { ...feed, sendInDoubt: feed.sendInDoubt && "unknown", turn: { kind: "unknown", reloaded: false }, unknownEntry: action.localID, readCounts: false, entries: updateEntry(feed, action.localID, { state: "unknown" }) };
    case "unlock":
      if ((feed.turn.kind !== "unknown" && feed.turn.kind !== "recovered") || !feed.turn.reloaded) return feed;
      return { ...feed, turn: { kind: "idle" }, sendInDoubt: undefined, mayBeStuck: feed.turn.kind === "unknown" };
    case "route/accepted": return { ...feed, unknownRouteAccepted: true };
    case "interrupt": {
      const { turn } = feed;
      if ((turn.kind !== "active" && turn.kind !== "recovered") || turn.turnID !== action.turnID) return feed;
      return { ...feed, turn: { ...turn, interrupt: action.state } };
    }
    case "approval/sending": return { ...feed, approvals: withAnswer(feed, action.approvalID, { decision: action.decision, state: "sending" }) };
    case "approval/answered": return {
      ...feed,
      approvals: withoutApproval(feed, action.approvalID),
      activity: withActivity(feed, { id: `answered-${action.approvalID}`, label: { key: "session.activity.approvalAnswered" }, decision: action.decision }),
    };
    case "approval/conflict": return { ...feed, approvals: withoutApproval(feed, action.approvalID), ...withNotice(feed, { key: "session.approval.conflict" }) };
    case "approval/unconfirmed":
      // The request left while its answer was under way, so no card can say it.
      if (!feed.approvals.some((pending) => pending.approval.id === action.approvalID)) return { ...feed, ...withNotice(feed, { key: "session.approval.unconfirmed" }) };
      return {
        ...feed,
        approvals: feed.approvals.map((pending) => pending.approval.id === action.approvalID && pending.answer ? { ...pending, answer: { ...pending.answer, state: "unconfirmed" as const } } : pending),
      };
    case "approval/refused": return { ...feed, approvals: withAnswer(feed, action.approvalID, undefined), ...withNotice(feed, { key: action.messageKey }) };
    case "notice/dismissed": return { ...feed, notices: feed.notices.filter(({ id }) => id !== action.noticeID) };
  }
}

function listRead(state: SessionsState, { sessions, restored, at }: Extract<SessionAction, { type: "sessions" }>): SessionsState {
  const present = new Set(sessions.map(({ id }) => id));
  const feeds: Record<string, SessionFeed> = {};
  for (const [id, feed] of Object.entries(state.feeds)) feeds[id] = present.has(id) ? (feed.gone ? { ...feed, gone: false } : feed) : markGone(feed);
  for (const { id } of sessions) {
    if (feeds[id]) continue;
    const record = restored[id];
    feeds[id] = !record ? EMPTY_FEED : {
      ...EMPTY_FEED,
      turn: { kind: "recovered", turnID: record.turnID, reloaded: false },
      recordTurn: record.turnID,
      approvals: record.approvals.map((approval) => ({ approval, restored: true as const, shownAt: at })),
    };
  }
  return { ...state, feeds, summaries: { ...state.summaries, ...Object.fromEntries(sessions.map((session) => [session.id, session])) } };
}

export function reduceSessions(state: SessionsState, action: SessionAction): SessionsState {
  if (action.type === "sessions") return listRead(state, action);
  if (action.type === "opened") return state.opened[0] === action.id ? state : { ...state, opened: [action.id, ...state.opened.filter((id) => id !== action.id)] };
  if (action.type === "created") {
    const { session, turnID, prompt } = action;
    const feed: SessionFeed = {
      ...EMPTY_FEED,
      // Nothing older exists, so there is no history to wait for.
      history: "ready",
      readIDs: new Set(),
      entries: [{ id: turnID, role: "user", body: prompt, turnID, state: "sent" }],
      turn: { kind: "active", turnID },
      recordTurn: turnID,
    };
    return { ...state, feeds: { ...state.feeds, [session.id]: feed }, summaries: { ...state.summaries, [session.id]: session } };
  }
  const feed = state.feeds[action.id];
  if (!feed) return state;
  const next = reduceFeed(feed, action);
  return next === feed ? state : { ...state, feeds: { ...state.feeds, [action.id]: next } };
}
