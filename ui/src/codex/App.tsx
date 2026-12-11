import { FormEvent, useCallback, useEffect, useRef, useState } from "react";
import { approveAction, createSession, getRoutingStatus, getSessionHistory, interruptTurn, listSessions, sendTurn, SessionUIError, subscribeToSession, type SessionConnection } from "./api";
import { mergeHistoryEntries, type ConversationEntry } from "./history";
import type { ApprovalRequest, RoutingStatus, SessionNotice, SessionSummary } from "./types";
import StatusSummary from "./StatusSummary";
import { I18nProvider, useI18n } from "../i18n/context";
import LanguageSwitcher from "../i18n/LanguageSwitcher";
import type { Message } from "../i18n/types";

type ActivityEntry = { id: string; label: Message };
type PendingApproval = { approval: ApprovalRequest; supported: boolean; error?: string };

// Errors are kept as messages (keys), so they follow a language change.
export function errorText(error: unknown, outcomeMayBeUnknown = false): Message {
  if (outcomeMayBeUnknown && error instanceof SessionUIError && error.status >= 500) return { key: "error.session.unknownOutcome" };
  if (error instanceof SessionUIError) return { key: error.messageKey };
  return { key: "error.session.generic" };
}

function routeLabel(session: SessionSummary): string {
  return `${session.model} · ${session.effort}`;
}

export default function SessionApp() {
  return <I18nProvider titleKey="session.documentTitle"><SessionPage /></I18nProvider>;
}

function SessionPage() {
  const { t, format } = useI18n();
  const [status, setStatus] = useState<RoutingStatus>();
  const [sessions, setSessions] = useState<SessionSummary[]>([]);
  const [selectedID, setSelectedID] = useState<string>();
  const [loading, setLoading] = useState(true);
  const [newSessionOpen, setNewSessionOpen] = useState(false);
  const [cwd, setCwd] = useState("");
  const [newPrompt, setNewPrompt] = useState("");
  const [turnText, setTurnText] = useState("");
  const [creating, setCreating] = useState(false);
  const [sending, setSending] = useState(false);
  const [activeTurns, setActiveTurns] = useState<Record<string, string>>({});
  const [entries, setEntries] = useState<Record<string, ConversationEntry[]>>({});
  const [historyTruncated, setHistoryTruncated] = useState<Record<string, boolean>>({});
  const [historyLoading, setHistoryLoading] = useState(false);
  const [activity, setActivity] = useState<Record<string, ActivityEntry[]>>({});
  const [approvals, setApprovals] = useState<Record<string, PendingApproval[]>>({});
  const [approvalBusy, setApprovalBusy] = useState<string>();
  const [connection, setConnection] = useState<SessionConnection>("connecting");
  const [error, setError] = useState<Message>();
  const historyLoaded = useRef(new Set<string>());
  const historyLoads = useRef(new Map<string, ReturnType<typeof getSessionHistory>>());

  const refreshSessions = useCallback(async () => {
    const [nextStatus, nextSessions] = await Promise.all([getRoutingStatus(), listSessions()]);
    setStatus(nextStatus);
    setSessions(nextSessions);
    setSelectedID((current) => current && nextSessions.some((item) => item.id === current) ? current : nextSessions[0]?.id);
    return nextSessions;
  }, []);

  useEffect(() => {
    let alive = true;
    Promise.all([getRoutingStatus(), listSessions()])
      .then(([nextStatus, nextSessions]) => {
        if (!alive) return;
        setStatus(nextStatus);
        setSessions(nextSessions);
        setSelectedID(nextSessions[0]?.id);
      })
      .catch((cause: unknown) => alive && setError(errorText(cause)))
      .finally(() => alive && setLoading(false));
    const timer = window.setInterval(() => {
      getRoutingStatus().then((nextStatus) => alive && setStatus(nextStatus)).catch(() => undefined);
    }, 30_000);
    return () => {
      alive = false;
      window.clearInterval(timer);
    };
  }, []);

  const selected = sessions.find((session) => session.id === selectedID);
  const activeTurn = selected ? activeTurns[selected.id] : undefined;
  const selectedEntries = selected ? entries[selected.id] ?? [] : [];
  const selectedActivity = selected ? activity[selected.id] ?? [] : [];
  const selectedApprovals = selected ? approvals[selected.id] ?? [] : [];

  useEffect(() => {
    if (!selectedID || historyLoaded.current.has(selectedID)) return;
    let alive = true;
    setHistoryLoading(true);
    let load = historyLoads.current.get(selectedID);
    if (!load) {
      load = getSessionHistory(selectedID);
      historyLoads.current.set(selectedID, load);
    }
    load
      .then((history) => {
        if (!alive) return;
        historyLoaded.current.add(selectedID);
        setEntries((current) => ({
          ...current,
          [selectedID]: mergeHistoryEntries(history.messages, current[selectedID] ?? []),
        }));
        setHistoryTruncated((current) => ({ ...current, [selectedID]: history.truncated }));
      })
      .catch((cause: unknown) => {
        if (!alive) return;
        historyLoads.current.delete(selectedID);
        setError(errorText(cause));
      })
      .finally(() => alive && setHistoryLoading(false));
    return () => { alive = false; };
  }, [selectedID]);

  useEffect(() => {
    if (!selectedID) return;
    setConnection("connecting");
    const subscription = subscribeToSession(selectedID, (notice) => {
      const id = selectedID;
      if (notice.type === "assistant_delta") {
        setEntries((current) => {
          const list = [...(current[id] ?? [])];
          const index = list.findIndex((entry) => entry.role === "assistant" && entry.id === notice.item_id);
          if (index >= 0) list[index] = { ...list[index], body: list[index].body + notice.delta, turnID: notice.turn_id };
          else list.push({ id: notice.item_id, role: "assistant", body: notice.delta, turnID: notice.turn_id });
          return { ...current, [id]: list.slice(-200) };
        });
      } else if (notice.type === "turn/started") {
        setActiveTurns((current) => ({ ...current, [id]: notice.turn_id }));
        setEntries((current) => {
          const list = (current[id] ?? []).map((entry) => entry.state === "sending" ? { ...entry, turnID: notice.turn_id, state: "sent" as const } : entry);
          return { ...current, [id]: list };
        });
        const started: ActivityEntry = { id: `start-${notice.turn_id}`, label: { key: "session.activity.turnStarted" } };
        setActivity((current) => ({ ...current, [id]: [...(current[id] ?? []), started].slice(-12) }));
      } else if (notice.type === "turn/completed") {
        setActiveTurns((current) => current[id] === notice.turn_id ? { ...current, [id]: "" } : current);
        setEntries((current) => ({ ...current, [id]: (current[id] ?? []).map((entry) => entry.turnID === notice.turn_id ? { ...entry, state: "complete" as const } : entry) }));
        const completed: ActivityEntry = { id: `complete-${notice.turn_id}`, label: notice.status ? { key: "session.activity.turnCompletedStatus", params: { status: notice.status } } : { key: "session.activity.turnCompleted" } };
        setActivity((current) => ({ ...current, [id]: [...(current[id] ?? []), completed].slice(-12) }));
      } else if (notice.type === "approval") {
        setApprovals((current) => {
          const list = current[id] ?? [];
          const pending = { approval: notice.approval, supported: notice.supported, error: notice.error };
          return { ...current, [id]: [...list.filter((item) => item.approval.id !== notice.approval.id), pending].slice(-8) };
        });
      } else if (notice.type === "stream_error") {
        setError({ key: "error.session.stream", params: { detail: notice.message } });
      }
    }, undefined, setConnection);
    return () => subscription.close();
  }, [selectedID]);

  async function submitNewSession(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    setCreating(true);
    setError(undefined);
    try {
      const result = await createSession(cwd, newPrompt);
      historyLoaded.current.add(result.session.id);
      setSessions((current) => [result.session, ...current.filter((item) => item.id !== result.session.id)]);
      setSelectedID(result.session.id);
      setEntries((current) => ({ ...current, [result.session.id]: [{ id: result.turn_id, role: "user", body: newPrompt, turnID: result.turn_id, state: "sent" }] }));
      setActiveTurns((current) => ({ ...current, [result.session.id]: result.turn_id }));
      setCwd("");
      setNewPrompt("");
      setNewSessionOpen(false);
    } catch (cause: unknown) {
      setError(errorText(cause, true));
      try {
        const refreshed = await refreshSessions();
        if (refreshed.length) setSelectedID(refreshed[0].id);
      } catch {
        // The original safe error is more useful; no request is replayed.
      }
    } finally {
      setCreating(false);
    }
  }

  async function submitTurn(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!selected || !turnText.trim() || activeTurns[selected.id]) return;
    const text = turnText;
    const localID = `local-${Date.now()}-${Math.random().toString(16).slice(2)}`;
    setSending(true);
    setError(undefined);
    setTurnText("");
    setActiveTurns((current) => ({ ...current, [selected.id]: "starting" }));
    setEntries((current) => ({ ...current, [selected.id]: [...(current[selected.id] ?? []), { id: localID, role: "user" as const, body: text, state: "sending" as const }].slice(-200) }));
    try {
      const result = await sendTurn(selected.id, text);
      setActiveTurns((current) => current[selected.id] === "starting" ? { ...current, [selected.id]: result.turn_id } : current);
      setEntries((current) => ({ ...current, [selected.id]: (current[selected.id] ?? []).map((entry) => entry.id === localID && entry.state === "sending" ? { ...entry, turnID: result.turn_id, state: "sent" } : entry) }));
    } catch (cause: unknown) {
      setActiveTurns((current) => current[selected.id] === "starting" ? { ...current, [selected.id]: "unknown" } : current);
      setEntries((current) => ({ ...current, [selected.id]: (current[selected.id] ?? []).map((entry) => entry.id === localID ? { ...entry, state: "unknown" } : entry) }));
      setError(errorText(cause, true));
    } finally {
      setSending(false);
    }
  }

  async function interruptActiveTurn() {
    if (!selected || !activeTurn || activeTurn === "starting" || activeTurn === "unknown") return;
    setError(undefined);
    try {
      await interruptTurn(selected.id, activeTurn);
    } catch (cause: unknown) {
      setError(errorText(cause));
    }
  }

  async function respondToApproval(approval: ApprovalRequest, decision: string) {
    if (!selected || !approval.decisions.includes(decision)) return;
    setApprovalBusy(approval.id);
    setError(undefined);
    try {
      await approveAction(selected.id, approval.id, decision);
      setApprovals((current) => ({ ...current, [selected.id]: (current[selected.id] ?? []).filter((item) => item.approval.id !== approval.id) }));
    } catch (cause: unknown) {
      setError(errorText(cause));
    } finally {
      setApprovalBusy(undefined);
    }
  }

  const modeLabel = (mode: string): Message => ({ key: mode === "normal" ? "session.mode.normal" : mode === "quota_fallback" ? "session.mode.fallback" : "session.mode.unknown" });
  const approvalLabel = (decision: string): Message => ({ key: decision === "accept" ? "session.approval.accept" : decision === "decline" ? "session.approval.decline" : "common.cancel" });

  return (
    <div className="session-app">
      <header className="session-topbar">
        <a className="session-brand" href="/" aria-label={t("session.homeLabel")}><span className="brand-mark" aria-hidden="true" /><span>{t("session.brand")}</span></a>
        <nav className="session-nav" aria-label={t("common.primaryNavigation")}><a href="/">{t("session.nav.console")}</a><span aria-current="page">{t("session.nav.sessions")}</span></nav>
        <span className="local-only"><span aria-hidden="true" />{t("session.localOnly")}</span>
        <LanguageSwitcher />
      </header>

      <main className="session-layout">
        <aside className="session-sidebar" aria-label={t("session.sidebar.label")}>
          <div className="sidebar-heading"><div><p className="eyebrow">{t("session.sidebar.eyebrow")}</p><h1>{t("session.sidebar.title")}</h1></div><button className="button button-primary" type="button" onClick={() => setNewSessionOpen((open) => !open)} aria-expanded={newSessionOpen}>{t("session.sidebar.new")}</button></div>
          {newSessionOpen && <form className="new-session-form" onSubmit={submitNewSession}>
            <label htmlFor="session-cwd">{t("session.form.cwd")}<input id="session-cwd" name="cwd" required value={cwd} onChange={(event) => setCwd(event.target.value)} placeholder="C:\\src\\project" autoComplete="off" /></label>
            <label htmlFor="session-first-prompt">{t("session.form.prompt")}<textarea id="session-first-prompt" name="prompt" required value={newPrompt} onChange={(event) => setNewPrompt(event.target.value)} placeholder={t("session.form.promptPlaceholder")} rows={4} /></label>
            <button className="button button-primary button-wide" type="submit" disabled={creating}>{creating ? t("session.form.starting") : t("session.form.start")}</button>
            <p className="helper-copy">{t("session.form.helper")}</p>
          </form>}

          <div className="session-list-heading"><h2>{t("session.list.title")}</h2><span>{loading ? t("common.loading") : format.number(sessions.length)}</span></div>
          {loading && <p className="sidebar-empty" role="status">{t("session.list.loading")}</p>}
          {!loading && sessions.length === 0 && <p className="sidebar-empty">{t("session.list.empty")}</p>}
          <ul className="session-list" role="list">{sessions.map((session) => <li key={session.id}>
            <button type="button" className={session.id === selectedID ? "session-row is-selected" : "session-row"} aria-pressed={session.id === selectedID} onClick={() => setSelectedID(session.id)}>
              <span className="session-row-title">{session.id}</span><span className="session-row-route">{routeLabel(session)}</span><span className="session-row-mode">{t.message(modeLabel(session.mode))}</span>
            </button>
          </li>)}</ul>
          <p className="sidebar-note">{t("session.sidebar.note")}</p>
        </aside>

        <section className="session-workspace" aria-label={t("session.workspace.label")}>
          {status && <StatusSummary status={status} />}
          {error && <div className="session-notice session-notice--error" role="alert">{t.message(error)}<button type="button" className="notice-dismiss" aria-label={t("session.error.dismissLabel")} onClick={() => setError(undefined)}>{t("common.dismiss")}</button></div>}
          {!selected && <div className="conversation-empty"><p className="eyebrow">{t("session.empty.eyebrow")}</p><h2>{t("session.empty.title")}</h2><p>{t("session.empty.copy")}</p><button type="button" className="button button-primary" onClick={() => setNewSessionOpen(true)}>{t("session.empty.button")}</button></div>}
          {selected && <>
            <header className="conversation-heading">
              <div><p className="eyebrow">{t("session.pinnedRoute", { route: selected.mode === "normal" ? "OpenAI" : selected.mode === "quota_fallback" ? "Spark" : t("session.pinnedRoute.unknown") })}</p><h2>{selected.model}</h2><p className="conversation-meta">{t("session.meta", { effort: selected.effort, id: selected.id })}</p></div>
              <div className="conversation-actions"><span className={`connection-state connection-state--${connection}`} role="status">{connection === "connected" ? t("session.connection.connected") : connection === "reconnecting" ? t("session.connection.reconnecting") : t("session.connection.connecting")}</span><button type="button" className="button button-danger-quiet" disabled={!activeTurn || activeTurn === "starting" || activeTurn === "unknown"} onClick={interruptActiveTurn}>{t("session.interrupt")}</button></div>
            </header>

            <section className="conversation-stream" aria-label={t("session.stream.label")} aria-live="polite" aria-relevant="additions text">
              {selectedEntries.length === 0 && <div className="history-note"><h3>{historyLoading ? t("session.history.loadingTitle") : t("session.history.emptyTitle")}</h3><p>{historyLoading ? t("session.history.loadingCopy") : t("session.history.emptyCopy")}</p></div>}
              {selectedEntries.map((entry) => <article key={entry.id} className={`conversation-entry conversation-entry--${entry.role}`}>
                <div className="entry-heading"><h3>{entry.role === "user" ? t("session.entry.you") : "Codex"}</h3>{entry.state === "sending" && <span>{t("session.entry.sending")}</span>}{entry.state === "unknown" && <span>{t("session.entry.unknown")}</span>}{entry.state === "complete" && <span>{t("session.entry.complete")}</span>}</div>
                <p>{entry.body}</p>
              </article>)}
              {selected && historyTruncated[selected.id] && <p className="history-note" role="status">{t("session.history.truncated")}</p>}
            </section>

            {selectedApprovals.length > 0 && <section className="approval-section" aria-labelledby="approval-heading"><div className="subsection-heading"><div><p className="eyebrow">{t("session.approval.eyebrow")}</p><h3 id="approval-heading">{t("session.approval.title")}</h3></div><span>{format.number(selectedApprovals.length)}</span></div>
              {selectedApprovals.map((pending) => {
                const approval = pending.approval;
                return <article className="approval-request" key={approval.id}>
                {pending.supported ? <>
                  <p className="approval-reason">{approval.reason || (approval.method === "item/fileChange/requestApproval" ? t("session.approval.fileChange") : t("session.approval.command"))}</p>
                  {approval.command && <pre>{approval.command}</pre>}
                  {approval.cwd && <p className="approval-cwd">{t("session.approval.cwd")} <code>{approval.cwd}</code></p>}
                  <div className="approval-actions">{approval.decisions.map((decision) => <button key={decision} type="button" className="button button-quiet" disabled={approvalBusy === approval.id} onClick={() => respondToApproval(approval, decision)}>{approvalBusy === approval.id ? t("session.approval.responding") : t.message(approvalLabel(decision))}</button>)}</div>
                </> : <p className="approval-reason">{t("session.approval.unsupported")}</p>}
              </article>;
              })}
            </section>}

            <section className="activity-section" aria-labelledby="activity-heading"><div className="subsection-heading"><div><p className="eyebrow">{t("session.activity.eyebrow")}</p><h3 id="activity-heading">{t("session.activity.title")}</h3></div><span>{format.number(selectedActivity.length)}</span></div>
              {selectedActivity.length === 0 ? <p className="activity-empty">{t("session.activity.empty")}</p> : <ol className="activity-list">{selectedActivity.map((item) => <li key={item.id}>{t.message(item.label)}</li>)}</ol>}
            </section>

            <form className="turn-composer" onSubmit={submitTurn}>
              <label htmlFor="turn-text">{t("session.composer.label")}<textarea id="turn-text" name="text" value={turnText} onChange={(event) => setTurnText(event.target.value)} placeholder={t("session.composer.placeholder")} rows={3} disabled={Boolean(activeTurn) || sending} /></label>
              <div className="composer-footer"><span>{activeTurn === "unknown" ? t("session.composer.unknown") : activeTurn ? t("session.composer.active") : t("session.composer.idle")}</span><button className="button button-secondary" type="submit" disabled={!turnText.trim() || Boolean(activeTurn) || sending}>{sending ? t("common.sending") : t("session.composer.send")}</button></div>
            </form>
          </>}
        </section>
      </main>
    </div>
  );
}
