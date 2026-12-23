import { useEffect, useLayoutEffect, useReducer, useRef, useState } from "react";
import { createSession, SessionUIError } from "./api";
import { ApprovalDock, decisionLabel } from "./ApprovalDock";
import { Composer, type ComposerHandle } from "./Composer";
import { ConversationView } from "./ConversationView";
import { formatSessionHash, isSessionHash, parseSessionHash, type SessionHash } from "./hash";
import { NewSessionView, type NewSessionDraft } from "./NewSessionView";
import { SessionHeader } from "./SessionHeader";
import { SessionList } from "./SessionList";
import { INITIAL_SESSIONS, reduceSessions, type SessionFeed } from "./sessionReducer";
import StatusSummary from "./StatusSummary";
import type { SessionSummary } from "./types";
import { useSessionFeeds } from "./useSessionFeeds";
import { useSessions } from "./useSessions";
import { I18nProvider, usePageTitle, useI18n } from "../i18n/context";
import LanguageSwitcher from "../i18n/LanguageSwitcher";
import type { Message } from "../i18n/types";
import { AnnouncerProvider } from "../ui/Announcer";
import { Button } from "../ui/Button";
import { CodeText } from "../ui/CodeText";
import { asUIError, type UIErrorLike } from "../ui/errors";
import { HealthBar } from "../ui/HealthBar";
import { Notice } from "../ui/Notice";
import { paneHistory } from "../ui/paneHistory";
import { RegionState } from "../ui/RegionState";
import { useWide } from "../ui/useMediaQuery";

// Errors are kept as messages (keys), so they follow a language change.
export function errorText(error: unknown, outcomeMayBeUnknown = false): Message {
  if (outcomeMayBeUnknown && error instanceof SessionUIError && error.status >= 500) return { key: "error.session.unknownOutcome" };
  if (error instanceof SessionUIError) return { key: error.messageKey };
  return { key: "error.session.generic" };
}

export default function SessionApp() {
  return <I18nProvider titleKey="session.documentTitle"><AnnouncerProvider><SessionPage /></AnnouncerProvider></I18nProvider>;
}

type Pane = "list" | "session" | "new";
const paneOf = ({ session, view }: SessionHash): Pane => view === "new" ? "new" : session ? "session" : "list";

function SessionPage() {
  const { t } = useI18n();
  const wide = useWide();
  const { sessions, status, health, refresh, refreshList, add } = useSessions();
  const [state, dispatch] = useReducer(reduceSessions, INITIAL_SESSIONS);
  const [route, setRoute] = useState<SessionHash>(() => parseSessionHash(window.location.hash));
  const [draft, setDraft] = useState<NewSessionDraft>({ cwd: "", prompt: "" });
  const [creating, setCreating] = useState(false);
  const [createError, setCreateError] = useState<UIErrorLike>();
  // The sessions that existed before a request with an unknown outcome.
  const [baseline, setBaseline] = useState<ReadonlySet<string>>();
  const list = sessions.phase === "ready" ? sessions.data : undefined;
  const feeds = useSessionFeeds({ state, dispatch, selectedID: route.session, sessions: list, probe: () => void refreshList() });
  const pane = paneOf(route);
  const selected = route.session === undefined ? undefined : state.summaries[route.session];
  const feed = selected && state.feeds[selected.id];

  const waiting = Object.entries(state.feeds).filter(([, item]) => item.approvals.length > 0);
  const waitingCount = waiting.reduce((sum, [, item]) => sum + item.approvals.length, 0);
  usePageTitle(waitingCount ? { key: "session.documentTitle.approval", params: { count: waitingCount } } : undefined);

  const sidebar = useRef<HTMLElement>(null);
  const workspace = useRef<HTMLElement>(null);
  const composer = useRef<ComposerHandle>(null);
  const listScroll = useRef(0);
  const lastOpened = useRef<string>(undefined);
  const headingWanted = useRef(false);
  const latest = useRef({ route, wide });
  useLayoutEffect(() => { latest.current = { route, wide }; });

  // On a narrow page a step away from the list is a history entry, so the
  // browser's Back returns to it; everything else replaces the location.
  function go(next: SessionHash, heading: boolean) {
    headingWanted.current = heading;
    if (!wide && pane === "list") {
      listScroll.current = sidebar.current?.scrollTop ?? 0;
      paneHistory.open(formatSessionHash(next));
    } else paneHistory.replace(formatSessionHash(next));
    setRoute(next);
  }
  function openSession(id: string, heading = false) {
    if (baseline && !baseline.has(id)) setBaseline(new Set([...baseline, id]));
    go({ session: id }, heading);
  }
  const openNew = () => go({ ...route, view: "new" }, true);
  function toList() {
    if (wide) go({}, true);
    else if (!paneHistory.back("")) setRoute({});
  }
  function closeNew() {
    if (wide || route.session) go({ session: route.session }, true);
    else toList();
  }

  useEffect(() => {
    const follow = () => {
      if (!isSessionHash(window.location.hash)) return;
      const next = parseSessionHash(window.location.hash);
      // Beside the list an empty location keeps the open conversation.
      setRoute((present) => latest.current.wide && !next.session && !next.view ? { session: present.session } : next);
    };
    window.addEventListener("hashchange", follow);
    window.addEventListener("popstate", follow);
    return () => {
      window.removeEventListener("hashchange", follow);
      window.removeEventListener("popstate", follow);
    };
  }, []);

  // Beside an empty conversation pane the newest session opens, once.
  const settled = useRef(false);
  useLayoutEffect(() => {
    if (settled.current || !list || !wide) return;
    settled.current = true;
    const newest = list[0]?.id;
    if (paneOf(latest.current.route) !== "list" || newest === undefined) return;
    paneHistory.replace(formatSessionHash({ session: newest }));
    setRoute({ session: newest });
  }, [list, wide]);

  // Focus follows the pane on a narrow page: to the heading of what was opened
  // and back to the row it was opened from. Never on the first render.
  const shown = JSON.stringify([pane, route.session]);
  const before = useRef({ shown, wide });
  useLayoutEffect(() => {
    if (pane === "session") lastOpened.current = route.session;
    const last = before.current;
    before.current = { shown, wide };
    const wanted = headingWanted.current;
    headingWanted.current = false;
    const heading = () => (pane === "list" && !wide ? undefined : workspace.current?.querySelector<HTMLElement>("[data-pane-heading]")) ?? sidebar.current?.querySelector<HTMLElement>("h1");
    if (last.wide !== wide) {
      const hidden = wide ? undefined : pane === "list" ? workspace.current : sidebar.current;
      if (wanted || hidden?.contains(document.activeElement)) heading()?.focus();
      return;
    }
    if (last.shown === shown || (wide && !wanted)) return;
    if (wide || pane !== "list") {
      heading()?.focus();
      return;
    }
    if (sidebar.current) sidebar.current.scrollTop = listScroll.current;
    const rows = [...(sidebar.current?.querySelectorAll<HTMLElement>("[data-row]") ?? [])];
    (rows.find((row) => row.dataset.row === lastOpened.current) ?? heading())?.focus();
  }, [pane, route.session, shown, wide]);

  async function startSession() {
    // Without a list that was read, a start with an unknown outcome could not be
    // recognised afterwards.
    if (creating || !list) return;
    const { cwd, prompt } = draft;
    const known = new Set(list.map(({ id }) => id));
    setCreating(true);
    setCreateError(undefined);
    try {
      const result = await createSession(cwd, prompt);
      if (!result?.session?.id || !result.turn_id) throw new SessionUIError(502);
      dispatch({ type: "created", session: result.session, turnID: result.turn_id, prompt });
      add(result.session);
      setBaseline(undefined);
      setDraft({ cwd: "", prompt: "" });
      if (latest.current.route.view === "new") {
        headingWanted.current = true;
        paneHistory.replace(formatSessionHash({ session: result.session.id }));
        setRoute({ session: result.session.id });
      }
    } catch (cause: unknown) {
      const error = asUIError(cause, "error.session.generic");
      setCreateError(error);
      if (error.errorClass === "unavailable") setBaseline((present) => present ?? known);
    } finally {
      setCreating(false);
      void refreshList();
    }
  }

  const cwdError: Message | undefined = createError?.messageKey === "error.session.invalidCwd" ? CWD_ERROR : undefined;
  const markedNew = new Set(baseline && list ? list.map(({ id }) => id).filter((id) => !baseline.has(id)) : []);
  const elsewhere = waiting.filter(([id]) => pane !== "session" || id !== route.session).map(([id]) => id);
  const elsewhereBar = elsewhere.length > 0 && (
    <div className="approval-elsewhere">
      {elsewhere.map((id) => <Notice key={id} tone="warning" actions={<Button onClick={() => openSession(id, true)}>{t("session.approval.goto")}</Button>}>{t("session.approval.elsewhere", { session: id })}</Notice>)}
    </div>
  );

  return (
    <div className="session-app">
      <a className="skip-link" href="#main-content" onClick={(event) => { event.preventDefault(); (pane !== "list" || wide ? workspace : sidebar).current?.querySelector<HTMLElement>("[data-pane-heading], h1")?.focus(); }}>{t("common.skipToContent")}</a>
      {wide && <header className="session-topbar">
        <span className="session-brand"><span className="brand-mark" aria-hidden="true" />{t("session.brand")}</span>
        <span className="session-topbar__scope">{t("session.localOnly")}</span>
        <LanguageSwitcher />
      </header>}
      <HealthBar health={health} page="sessions" onRetry={refresh} />
      <main id="main-content" className="session-layout">
        <aside ref={sidebar} className="session-sidebar" aria-label={t("session.sidebar.label")} hidden={!wide && pane !== "list"}>
          <SessionList region={sessions} feeds={state.feeds} followed={feeds.followed} selectedID={pane === "session" ? route.session : undefined} markedNew={markedNew} wide={wide} tools={!wide && <LanguageSwitcher />} onOpen={openSession} onNew={openNew} onRetry={refresh} />
          {!wide && elsewhereBar}
          <StatusSummary region={status} variant="line" />
        </aside>
        <section ref={workspace} className="session-workspace" aria-label={t("session.workspace.label")} hidden={!wide && pane === "list"}>
          {pane === "new" && <>
            {elsewhereBar}
            <NewSessionView draft={draft} onDraft={setDraft} busy={creating} result={cwdError ? undefined : createError} cwdError={cwdError} status={status} sessions={sessions} wide={wide} onSubmit={() => void startSession()} onRetry={refresh} onClose={closeNew} />
          </>}
          {pane !== "new" && selected && feed && <>
            <SessionHeader key={`header ${selected.id}`} session={selected} connection={feed.connection} retryAt={feed.retryAt} turn={feed.turn} gone={feed.gone} onBack={wide ? undefined : toList} onReconnect={() => feeds.reconnect(selected.id)}
              onInterrupt={() => "turnID" in feed.turn ? feeds.interrupt(selected.id, feed.turn.turnID) : Promise.resolve()} details={<SessionDetails session={selected} activity={feed.activity} />} />
            <ConversationView key={selected.id} entries={feed.entries} history={feed.history} historyError={feed.historyError} truncated={feed.truncated} onReload={() => feeds.reloadHistory(selected.id)} />
            {elsewhereBar}
            <ApprovalDock key={`dock ${selected.id}`} approvals={feed.approvals} notices={feed.notices} noticeCount={feed.noticeCount} onRespond={(pending, decision) => void feeds.respond(selected.id, pending, decision)} onDismissNotice={(noticeID) => dispatch({ type: "notice/dismissed", id: selected.id, noticeID })} onLeave={() => composer.current?.focus()} />
            <Composer ref={composer} session={selected} draft={feed.draft} turn={feed.turn} approvalWaiting={feed.approvals.length > 0} gone={feed.gone} refused={feed.refused} mayBeStuck={feed.mayBeStuck} routeAccepted={feed.unknownRouteAccepted} reloading={feed.history === "loading"}
              onDraft={(text) => dispatch({ type: "draft", id: selected.id, text })} onSend={() => void feeds.send(selected.id, feed.draft)} onAcceptRoute={() => dispatch({ type: "route/accepted", id: selected.id })} onUnlock={() => dispatch({ type: "unlock", id: selected.id })} onReload={() => feeds.reloadHistory(selected.id)} />
          </>}
          {pane !== "new" && !feed && (wide || pane === "session") && <div className="session-empty">
            {!wide && <Button variant="quiet" onClick={toList}>{t("session.back")}</Button>}
            {(sessions.phase !== "error" || !wide) && <RegionState region={sessions} loading={t("session.list.loading")} errorTitle={t("session.list.failed")} onRetry={refresh}>
              {() => route.session
                ? <><h2 aria-level={wide ? 2 : 1} tabIndex={-1} data-pane-heading>{t("error.session.notFound")}</h2><CodeText value={route.session} />{wide && <Button onClick={toList}>{t("session.back")}</Button>}</>
                : <><h2 tabIndex={-1} data-pane-heading>{t("session.empty.title")}</h2><p>{t("session.empty.copy")}</p><Button variant="primary" onClick={openNew}>{t("session.empty.button")}</Button></>}
            </RegionState>}
          </div>}
        </section>
      </main>
    </div>
  );
}

const CWD_ERROR: Message = { key: "error.session.invalidCwd" };

function SessionDetails({ session, activity }: { session: SessionSummary; activity: SessionFeed["activity"] }) {
  const { t, format } = useI18n();
  const mode: Message = { key: session.mode === "normal" ? "session.mode.normal" : session.mode === "quota_fallback" ? "session.mode.fallback" : "session.mode.unknown" };
  return (
    <div className="session-details">
      <p>{t.message(mode)} · <CodeText value={session.provider} /> · {format.dateTime(session.created_at)}</p>
      <p>{t("session.sidebar.note")}</p>
      <h3>{t("session.activity.title")}</h3>
      {activity.length === 0 ? <p>{t("session.activity.empty")}</p> : <ol>{activity.map(({ id, label, decision }) => <li key={id}>{decision ? t("session.activity.approvalAnswered", { decision: t.message(decisionLabel(decision)) }) : t.message(label)}</li>)}</ol>}
    </div>
  );
}
