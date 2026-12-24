import { memo, useEffect, useLayoutEffect, useRef, useState } from "react";
import { useI18n } from "../i18n/context";
import { Button } from "../ui/Button";
import { errorCode, type UIErrorLike } from "../ui/errors";
import { Notice } from "../ui/Notice";
import { RecoveryButton } from "../ui/RegionState";
import { useMediaQuery } from "../ui/useMediaQuery";
import { UserText } from "../ui/UserText";
import type { ConversationEntry } from "./history";
import type { SessionFeed } from "./sessionReducer";

const NEAR_END_PX = 48;
// Below this height the page itself scrolls (styles.css uses the same query),
// and nothing is followed.
const RELEASED_QUERY = "(max-height: 30em)";

// Entries that did not change keep their identity, so a delta or a keystroke
// renders one message at most.
const Entry = memo(function Entry({ entry }: { entry: ConversationEntry }) {
  const { t } = useI18n();
  return (
    <article className="conversation-entry" data-role={entry.role}>
      <div className="conversation-entry__heading">
        <h3>{entry.role === "user" ? t("session.entry.you") : "Codex"}</h3>
        {entry.state === "sending" && <span>{t("session.entry.sending")}</span>}
        {entry.state === "unknown" && <strong className="conversation-entry__unknown">{t("session.entry.unknown")}</strong>}
        {entry.state === "complete" && <span>{t("session.entry.complete")}</span>}
      </div>
      <UserText value={entry.body} />
    </article>
  );
});

// A new state or id of a message, or a last message that left, is nothing to
// read.
function hasNewText(before: ConversationEntry[], entries: ConversationEntry[]): boolean {
  return entries.some(({ role, body }, index) => before[index]?.role !== role || before[index].body !== body);
}

interface ConversationViewProps {
  entries: ConversationEntry[];
  history: SessionFeed["history"];
  historyError?: UIErrorLike;
  truncated: boolean;
  onReload(): void;
}

export function ConversationView({ entries, history, historyError, truncated, onReload }: ConversationViewProps) {
  const { t } = useI18n();
  const released = useMediaQuery(RELEASED_QUERY, false);
  const scroller = useRef<HTMLElement>(null);
  const atEnd = useRef(true);
  const [behind, setBehind] = useState(false);
  const last = entries.at(-1);
  const sent = last?.state === "sending" ? last.id : undefined;

  function toEnd() {
    const node = scroller.current;
    if (!node) return;
    node.scrollTop = node.scrollHeight;
    atEnd.current = true;
    setBehind(false);
  }

  function handleScroll() {
    const node = scroller.current;
    if (!node) return;
    atEnd.current = node.scrollHeight - node.scrollTop - node.clientHeight <= NEAR_END_PX;
    if (atEnd.current) setBehind(false);
  }

  // Opening a conversation and sending both go to the end; new content follows
  // only a reader who is there.
  useLayoutEffect(toEnd, []);
  useLayoutEffect(() => { if (sent !== undefined) toEnd(); }, [sent]);
  const shown = useRef(entries);
  useLayoutEffect(() => {
    if (shown.current === entries) return;
    const before = shown.current;
    shown.current = entries;
    if (!released && (atEnd.current || before.length === 0)) toEnd();
    else if (hasNewText(before, entries)) setBehind(true);
  }, [entries, released]);
  // The approval dock or a keyboard takes height away.
  useEffect(() => {
    const node = scroller.current;
    if (!node || released || typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(() => { if (atEnd.current) node.scrollTop = node.scrollHeight; });
    observer.observe(node);
    return () => observer.disconnect();
  }, [released]);

  function showNewer() {
    toEnd();
    if (released) scroller.current?.lastElementChild?.scrollIntoView?.({ block: "end" });
    scroller.current?.focus({ preventScroll: true });
  }

  return (
    <div className="conversation">
      <section ref={scroller} className="conversation-stream" role="log" aria-live="off" aria-label={t("session.stream.label")} tabIndex={0} onScroll={handleScroll}>
        {truncated && <p className="region-text">{t("session.history.truncated")}</p>}
        {history === "failed" && (
          <Notice tone="danger" live="assertive" title={t("session.history.failed")} code={historyError && errorCode(historyError)} actions={<RecoveryButton error={historyError} onRetry={onReload} />}>
            {historyError && t.message({ key: historyError.messageKey })}
          </Notice>
        )}
        {entries.length === 0 && (history === "none" || history === "loading") && <div className="history-note"><h3>{t("session.history.loadingTitle")}</h3><p>{t("session.history.loadingCopy")}</p></div>}
        {entries.length === 0 && history === "ready" && <div className="history-note"><h3>{t("session.history.emptyTitle")}</h3><p>{t("session.history.emptyCopy")}</p></div>}
        {entries.map((entry) => <Entry key={entry.id} entry={entry} />)}
      </section>
      {behind && <Button className="conversation__newer" onClick={showNewer}>{t("session.newMessages")}</Button>}
    </div>
  );
}
