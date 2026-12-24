import { useEffect, useRef, type MouseEvent, type ReactNode } from "react";
import { useI18n } from "../i18n/context";
import { Button } from "../ui/Button";
import { CodeText } from "../ui/CodeText";
import { Freshness } from "../ui/Freshness";
import { ToneIcon } from "../ui/Icon";
import type { Region } from "../ui/region";
import { RegionState } from "../ui/RegionState";
import { relativeText } from "../ui/TimeText";
import { useNow } from "../ui/useNow";
import { useRovingList } from "../ui/useRovingList";
import { formatSessionHash } from "./hash";
import { runningTurn, type SessionFeed } from "./sessionReducer";
import type { SessionSummary } from "./types";

const REPEAT_SETTLE_MS = 150;

interface SessionListProps {
  region: Region<SessionSummary[]>;
  feeds: Readonly<Record<string, SessionFeed>>;
  // Sessions whose stream is open; the others are only followed when opened.
  followed: string[];
  selectedID?: string;
  markedNew: ReadonlySet<string>;
  // Beside the conversation the arrow keys also select.
  wide: boolean;
  // The language switch where there is no top bar.
  tools?: ReactNode;
  onOpen(id: string): void;
  onNew(): void;
  onRetry(): void;
}

function RowFlags({ feed, followed, isNew }: { feed?: SessionFeed; followed: boolean; isNew: boolean }) {
  const { t } = useI18n();
  const running = feed !== undefined && runningTurn(feed) !== undefined;
  const waiting = feed !== undefined && feed.approvals.length > 0;
  if (!running && !waiting && !isNew && !feed?.draft.trim()) return null;
  return (
    <span className="session-row__flags">
      {waiting && <span className="session-row__flag" data-tone="warning"><ToneIcon tone="warning" />{t("session.row.approval")}</span>}
      {running && !waiting && <span className="session-row__flag" data-tone="active"><ToneIcon tone="active" />{t("session.row.active")}</span>}
      {running && !followed && <span>{t("session.row.notFollowed")}</span>}
      {feed?.draft.trim() && <span>{t("session.row.draft")}</span>}
      {isNew && <strong>{t("session.row.new")}</strong>}
    </span>
  );
}

export function SessionList({ region, feeds, followed, selectedID, markedNew, wide, tools, onOpen, onNew, onRetry }: SessionListProps) {
  const { t, format } = useI18n();
  const now = useNow();
  const ids = region.phase === "ready" ? region.data.map(({ id }) => id) : [];
  const settle = useRef<ReturnType<typeof setTimeout>>(undefined);
  useEffect(() => () => clearTimeout(settle.current), []);
  const roving = useRovingList({
    ids,
    selectedID,
    onMove(id, repeat) {
      clearTimeout(settle.current);
      if (!wide) return;
      if (repeat) settle.current = setTimeout(() => onOpen(id), REPEAT_SETTLE_MS);
      else onOpen(id);
    },
  });

  function handleClick(event: MouseEvent, id: string) {
    // A modified click is the browser's: it opens the link elsewhere.
    if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    event.preventDefault();
    clearTimeout(settle.current);
    onOpen(id);
  }

  return (
    <>
      <div className="sidebar-heading">
        <h1 tabIndex={-1}>{t("session.sidebar.title")}</h1>
        {/* Nothing can be started while the service has never answered. */}
        {region.phase !== "error" && <Button variant="primary" onClick={onNew}>{t("session.sidebar.new")}</Button>}
        {tools}
      </div>
      <RegionState region={region} loading={t("session.list.loading")} errorTitle={t("session.list.failed")} isEmpty={(sessions) => sessions.length === 0} empty={t("session.list.empty")} onRetry={onRetry}>
        {(sessions) => (
          <ul className="session-list" role="list" aria-label={t("session.list.title")} onKeyDown={roving.onKeyDown}>
            {sessions.map((session) => (
              <li key={session.id}>
                <a className="session-row" data-row={session.id} href={formatSessionHash({ session: session.id })} aria-current={session.id === selectedID ? "true" : undefined} onClick={(event) => handleClick(event, session.id)} {...roving.rowProps(session.id)}>
                  <span className="session-row__model">{session.model} · {session.effort}</span>
                  <CodeText value={session.id} />
                  <span className="session-row__meta">{t("session.row.started", { relative: relativeText(format, new Date(session.created_at).getTime(), now) })}</span>
                  <RowFlags feed={feeds[session.id]} followed={followed.includes(session.id)} isNew={markedNew.has(session.id)} />
                </a>
              </li>
            ))}
          </ul>
        )}
      </RegionState>
      {region.phase === "ready" && <Freshness at={region.loadedAt} failed={region.failed !== undefined} />}
    </>
  );
}
