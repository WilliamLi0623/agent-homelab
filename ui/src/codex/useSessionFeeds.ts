import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, type Dispatch } from "react";
import { useAnnounce } from "../ui/Announcer";
import { asUIError, type UIErrorLike } from "../ui/errors";
import { approveAction, getSessionHistory, interruptTurn, SessionUIError, sendTurn, subscribeToSession, type SessionConnection, type SessionSubscription } from "./api";
import { clearRecovery, readRecovery, writeRecovery } from "./recovery";
import { recoveryRecordOf, runningTurn, type SessionAction, type SessionsState } from "./sessionReducer";
import type { PendingApproval, RecoveryRecord, SessionNotice, SessionSummary } from "./types";

// The browser allows six HTTP/1.1 connections per host; the page needs some
// for its requests.
const MAX_BACKGROUND_STREAMS = 3;
// Only these answers prove that a turn was not started or an approval not
// taken. Everything else, a network failure included, has an unknown outcome.
const REFUSED = new Set([400, 401, 403, 404, 413]);

const asError = (cause: unknown): UIErrorLike => asUIError(cause, "error.session.generic");

// The open session first, then those with a running turn, the most recently
// opened first. For the others the server keeps the turn events and approvals,
// and at most a queue of live text; the history has the text it drops.
export function followedSessions(state: SessionsState, selectedID: string | undefined): string[] {
  const rank = (id: string) => {
    const index = state.opened.indexOf(id);
    return index < 0 ? state.opened.length : index;
  };
  const background = Object.entries(state.feeds)
    .filter(([id, feed]) => id !== selectedID && !feed.gone && runningTurn(feed) !== undefined)
    .map(([id]) => id)
    .sort((a, b) => rank(a) - rank(b));
  const selected = selectedID !== undefined && state.feeds[selectedID] && !state.feeds[selectedID].gone ? [selectedID] : [];
  return [...selected, ...background.slice(0, MAX_BACKGROUND_STREAMS)];
}

interface SessionFeedsOptions {
  state: SessionsState;
  dispatch: Dispatch<SessionAction>;
  selectedID?: string;
  // The last list that was read; undefined before the first one.
  sessions?: SessionSummary[];
  // One list read: it finds an expired sign-in and a session that is gone.
  probe(): void;
}

export interface SessionFeeds {
  followed: string[];
  reloadHistory(id: string): void;
  reconnect(id: string): void;
  send(id: string, text: string): Promise<void>;
  interrupt(id: string, turnID: string): Promise<void>;
  respond(id: string, pending: PendingApproval, decision: string): Promise<void>;
}

// Streams, history reads, recovery and the requests of the open sessions.
// Nothing but the GET stream is ever repeated without the user.
export function useSessionFeeds({ state, dispatch, selectedID, sessions, probe }: SessionFeedsOptions): SessionFeeds {
  const announce = useAnnounce();
  const latest = useRef({ state, selectedID, probe });
  useLayoutEffect(() => { latest.current = { state, selectedID, probe }; });

  const report = useCallback((id: string, error: UIErrorLike) => {
    if (error.status === 404) dispatch({ type: "gone", id });
    if (error.errorClass === "access-session") latest.current.probe();
  }, [dispatch]);

  // Recovery: read once per session when it first appears, then kept equal to
  // what the feed says. Before the paint, so a listed session is never shown as
  // missing.
  useLayoutEffect(() => {
    if (!sessions) return;
    const restored: Record<string, RecoveryRecord> = {};
    for (const { id } of sessions) {
      const record = latest.current.state.feeds[id] ? undefined : readRecovery(id);
      if (record) restored[id] = record;
    }
    dispatch({ type: "sessions", sessions, restored, at: Date.now() });
  }, [dispatch, sessions]);
  const written = useRef(new Map<string, string>());
  useEffect(() => {
    for (const [id, feed] of Object.entries(state.feeds)) {
      const record = recoveryRecordOf(feed);
      const content = record ? JSON.stringify(record) : "";
      if ((written.current.get(id) ?? "") === content) continue;
      written.current.set(id, content);
      if (record) writeRecovery(id, record);
      else clearRecovery(id);
    }
  }, [state.feeds]);

  // History: only the newest read of a session counts.
  const loads = useRef(new Map<string, symbol>());
  const loadHistory = useCallback(async (id: string) => {
    const load = Symbol(id);
    loads.current.set(id, load);
    dispatch({ type: "history/loading", id });
    try {
      const history = await getSessionHistory(id);
      if (loads.current.get(id) !== load) return;
      dispatch({ type: "history/loaded", id, history });
    } catch (cause: unknown) {
      if (loads.current.get(id) !== load) return;
      const error = asError(cause);
      dispatch({ type: "history/failed", id, error });
      report(id, error);
    }
    loads.current.delete(id);
  }, [dispatch, report]);

  const selectedFeed = selectedID === undefined ? undefined : state.feeds[selectedID];
  const readable = selectedFeed !== undefined && !selectedFeed.gone;
  useEffect(() => {
    if (selectedID === undefined) return;
    dispatch({ type: "opened", id: selectedID });
    // A failed read is tried again when the session is opened again.
    const history = latest.current.state.feeds[selectedID]?.history;
    if (readable && (history === "none" || history === "failed") && !loads.current.has(selectedID)) void loadHistory(selectedID);
  }, [dispatch, loadHistory, readable, selectedID]);

  // Streams
  const replying = useRef(new Map<string, string>());
  const receive = useCallback((id: string, notice: SessionNotice) => {
    // Every new stream reports the end of the last turn again.
    if (notice.type === "turn/completed" && latest.current.state.feeds[id]?.lastCompleted === notice.turn_id) return;
    dispatch({ type: "notice", id, notice, at: Date.now() });
    const open = latest.current.selectedID === id;
    if (notice.type === "assistant_delta" && open && replying.current.get(id) !== notice.turn_id) {
      replying.current.set(id, notice.turn_id);
      announce({ key: "session.announce.replying" });
    }
    if (notice.type !== "turn/completed") return;
    if (open && replying.current.get(id) === notice.turn_id) announce({ key: "session.announce.replied" });
    // The saved history is the complete text of the turn.
    if (latest.current.state.feeds[id]?.history !== "none") void loadHistory(id);
  }, [announce, dispatch, loadHistory]);

  const streams = useRef(new Map<string, SessionSubscription>());
  const followed = useMemo(() => followedSessions(state, selectedID), [state, selectedID]);
  const followedKey = JSON.stringify(followed);
  useEffect(() => {
    const wanted = JSON.parse(followedKey) as string[];
    for (const [id, stream] of streams.current) {
      if (wanted.includes(id)) continue;
      stream.close();
      streams.current.delete(id);
      dispatch({ type: "connection", id, connection: "idle" });
    }
    for (const id of wanted) {
      if (streams.current.has(id)) continue;
      let last: SessionConnection | undefined;
      streams.current.set(id, subscribeToSession(id, (notice) => receive(id, notice), undefined, (connection, retryAt) => {
        dispatch({ type: "connection", id, connection, retryAt });
        if (connection === "disconnected" && last !== "disconnected") latest.current.probe();
        last = connection;
      }));
    }
  }, [dispatch, followedKey, receive]);
  useEffect(() => {
    const open = streams.current;
    return () => {
      for (const stream of open.values()) stream.close();
      open.clear();
    };
  }, []);

  // Approvals are announced once, wherever they wait.
  const announced = useRef(new Set<string>());
  useEffect(() => {
    for (const [id, feed] of Object.entries(state.feeds)) {
      for (const { approval } of feed.approvals) {
        const key = JSON.stringify([id, approval.id]);
        if (announced.current.has(key)) continue;
        announced.current.add(key);
        announce({ key: "session.approval.arrived", params: { session: id } }, "assertive");
      }
    }
  }, [announce, state.feeds]);

  const sending = useRef(new Set<string>());
  const send = useCallback(async (id: string, text: string) => {
    if (sending.current.has(id)) return;
    sending.current.add(id);
    const localID = `local-${Date.now()}-${Math.random().toString(16).slice(2)}`;
    dispatch({ type: "send/started", id, localID, text });
    try {
      const result = await sendTurn(id, text);
      if (typeof result?.turn_id !== "string" || !result.turn_id) throw new SessionUIError(502);
      dispatch({ type: "send/accepted", id, localID, turnID: result.turn_id });
    } catch (cause: unknown) {
      const error = asError(cause);
      if (REFUSED.has(error.status)) dispatch({ type: "send/refused", id, localID, text, messageKey: error.messageKey });
      else dispatch({ type: "send/unknown", id, localID });
      report(id, error);
    } finally {
      sending.current.delete(id);
    }
  }, [dispatch, report]);

  const interrupt = useCallback(async (id: string, turnID: string) => {
    try {
      await interruptTurn(id, turnID);
      dispatch({ type: "interrupt", id, turnID, state: "requested" });
    } catch (cause: unknown) {
      dispatch({ type: "interrupt", id, turnID, state: "unconfirmed" });
      report(id, asError(cause));
    }
  }, [dispatch, report]);

  const answering = useRef(new Set<string>());
  const respond = useCallback(async (id: string, { approval, answer }: PendingApproval, decision: string) => {
    const approvalID = approval.id;
    const key = JSON.stringify([id, approvalID]);
    if (!approval.decisions.includes(decision) || answering.current.has(key)) return;
    // After a lost reply only the same answer may be sent again.
    if (answer && (answer.state === "sending" || answer.decision !== decision)) return;
    answering.current.add(key);
    dispatch({ type: "approval/sending", id, approvalID, decision });
    try {
      await approveAction(id, approvalID, decision);
      dispatch({ type: "approval/answered", id, approvalID, decision });
    } catch (cause: unknown) {
      const error = asError(cause);
      if (error.status === 409) dispatch({ type: "approval/conflict", id, approvalID });
      // A refusal of the second try says nothing about the first one.
      else if (answer || !REFUSED.has(error.status)) dispatch({ type: "approval/unconfirmed", id, approvalID });
      // After a 404 the session is gone, and report() says so.
      else if (error.status !== 404) dispatch({ type: "approval/refused", id, approvalID, messageKey: error.messageKey });
      report(id, error);
    } finally {
      answering.current.delete(key);
    }
  }, [dispatch, report]);

  const reloadHistory = useCallback((id: string) => void loadHistory(id), [loadHistory]);
  const reconnect = useCallback((id: string) => streams.current.get(id)?.reconnect(), []);
  return { followed, reloadHistory, reconnect, send, interrupt, respond };
}
