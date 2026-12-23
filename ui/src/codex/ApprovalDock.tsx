import { useEffect, useLayoutEffect, useRef, useState, type KeyboardEvent } from "react";
import { useI18n } from "../i18n/context";
import type { Message, MessageKey } from "../i18n/types";
import { useAnnounce } from "../ui/Announcer";
import { Button } from "../ui/Button";
import { CodeText } from "../ui/CodeText";
import { ToneIcon } from "../ui/Icon";
import { Notice } from "../ui/Notice";
import { ScrollRegion } from "../ui/ScrollRegion";
import { UserText } from "../ui/UserText";
import { approvalKind, type QueuedNotice } from "./sessionReducer";
import type { PendingApproval } from "./types";
import { useFocusLost } from "./useFocusLost";

// A press that was meant for something else must not answer a card, or dismiss
// a notice, that has just appeared under the finger.
const GUARD_MS = 600;

const decisionKeys: Readonly<Record<string, MessageKey>> = {
  decline: "session.approval.decline",
  cancel: "session.approval.cancelTurn",
  accept: "session.approval.accept",
};
// The order on the card: the answers that change nothing come first.
const ORDER = ["decline", "cancel", "accept"];

export function decisionLabel(decision: string): Message {
  return { key: decisionKeys[decision] ?? "session.approval.decline" };
}

function useGuard(token: string | number): () => boolean {
  const since = useRef(0);
  useLayoutEffect(() => { since.current = performance.now(); }, [token]);
  return () => performance.now() - since.current >= GUARD_MS;
}

interface ApprovalCardProps {
  pending: PendingApproval;
  total: number;
  onRespond(decision: string): void;
  onFocusLost(element: HTMLElement): void;
}

function ApprovalCard({ pending, total, onRespond, onFocusLost }: ApprovalCardProps) {
  const { t } = useI18n();
  const { approval, answer, shownAt } = pending;
  const card = useRef<HTMLDivElement>(null);
  const lost = useRef<HTMLDivElement>(null);
  // Holds for this version of the card only: a card that is replaced by one
  // with details asks from the start again.
  const [armedAt, setArmedAt] = useState<number>();
  const armed = armedAt === shownAt;
  const ready = useGuard(`${shownAt} ${armed}`);
  useFocusLost(card, onFocusLost);

  const unconfirmed = answer?.state === "unconfirmed";
  useEffect(() => { if (unconfirmed) lost.current?.focus(); }, [unconfirmed]);

  const fileChange = approvalKind(pending) === "fileChange";
  const full = pending.restored ? undefined : pending.approval;
  const question = full?.reason || t(fileChange ? "session.approval.fileChange" : "session.approval.command");
  const missing: MessageKey | undefined = pending.restored ? "session.approval.restored" : fileChange ? "session.approval.noPath" : !full?.command ? "session.approval.noCommand" : undefined;

  // After a lost reply only the same answer is left. The pressed button stays
  // the same element throughout, so focus stays on it.
  const decisions = unconfirmed ? [answer.decision] : ORDER.filter((decision) => approval.decisions.includes(decision));

  function press(decision: string, button: HTMLElement) {
    if (!ready()) return;
    // Some browsers do not focus a button that is clicked.
    button.focus({ preventScroll: true });
    if (unconfirmed) {
      onRespond(decision);
      return;
    }
    if (decision === "accept" && missing && !armed) setArmedAt(shownAt);
    else onRespond(decision);
  }

  function handleKeyDown(event: KeyboardEvent) {
    // A key that is held down presses a button once.
    if (event.repeat && (event.key === "Enter" || event.key === " ")) event.preventDefault();
    if (event.key === "Escape" && armed && !event.nativeEvent.isComposing) {
      event.preventDefault();
      setArmedAt(undefined);
    }
  }

  function label(decision: string): string {
    if (unconfirmed) return t("session.approval.sendSame", { decision: t.message(decisionLabel(decision)) });
    if (decision === "accept" && missing) return t(armed ? "session.approval.acceptBlindConfirm" : "session.approval.acceptBlind");
    return t.message(decisionLabel(decision));
  }

  return (
    <div ref={card} className="approval" onKeyDown={handleKeyDown}>
      <div className="approval__heading">
        <ToneIcon tone="warning" />
        <h3 id="approval-heading" tabIndex={-1}>{t("session.approval.title")}</h3>
        {total > 1 && <span>{t("session.approval.position", { position: 1, total })}</span>}
      </div>
      <ScrollRegion axis="y" className="approval__text" label={t("session.approval.title")}>
        <UserText value={question} />
        {full?.command && <CodeText as="pre" value={full.command} />}
        {full?.cwd && <p className="approval__cwd">{t("session.approval.cwd")} <CodeText value={full.cwd} /></p>}
        {missing && <p className="approval__missing">{t.message({ key: missing })}</p>}
        {answer?.state === "sending" && <p role="status">{t("session.approval.responding")}</p>}
      </ScrollRegion>
      {unconfirmed && <Notice ref={lost} tone="unknown">{t("session.approval.unconfirmed")}</Notice>}
      <div className="approval__actions">
        {decisions.map((decision) => (
          <Button key={decision} data-decision={decision} busy={answer?.state === "sending"} onClick={(event) => press(decision, event.currentTarget)}>{label(decision)}</Button>
        ))}
      </div>
    </div>
  );
}

interface DockNoticeProps {
  message: Message;
  onDismiss(): void;
  onFocusLost(element: HTMLElement): void;
}

function DockNotice({ message, onDismiss, onFocusLost }: DockNoticeProps) {
  const { t } = useI18n();
  const node = useRef<HTMLDivElement>(null);
  useFocusLost(node, onFocusLost);
  return <Notice ref={node} tone="warning" onDismiss={onDismiss}>{t.message(message)}</Notice>;
}

// The notices that were announced or took focus. A notice stays the same object
// until it is removed, so a session that is opened again does not repeat it.
const told = new WeakSet<QueuedNotice>();

interface ApprovalDockProps {
  approvals: PendingApproval[];
  // The newest first.
  notices: QueuedNotice[];
  // Grows with every notice that is raised, not with one that is removed.
  noticeCount: number;
  onRespond(pending: PendingApproval, decision: string): void;
  onDismissNotice(id: number): void;
  // Focus was in something that left, and nothing else here can take it.
  onLeave(): void;
}

// Every notice, and one request at a time, the oldest first. The arrival of
// either moves no focus. The parent renders this for one session (its key), so
// neither the guard nor a wish for focus reaches another one.
export function ApprovalDock({ approvals, notices, noticeCount, onRespond, onDismissNotice, onLeave }: ApprovalDockProps) {
  const { t } = useI18n();
  const announce = useAnnounce();
  const list = useRef<HTMLDivElement>(null);
  const dock = useRef<HTMLElement>(null);
  // Why focus needs a new place: a notice was dismissed (its id), or this
  // element left by itself with focus inside.
  const wanted = useRef<number | HTMLElement>(undefined);
  const ready = useGuard(noticeCount);
  const front = approvals[0];

  // Runs after a notice or a card has left. A dismissed notice hands over to
  // the next older one, else to a newer one. A card hands over only to a notice
  // that is news: the result of the answer. Then the next request, then the
  // composer. News that does not take focus is announced, the oldest first.
  useLayoutEffect(() => {
    const left = wanted.current;
    wanted.current = undefined;
    const reason = typeof left === "number" ? left : left && !left.isConnected ? "left" : undefined;
    const news = notices.filter((notice) => !told.has(notice));
    const target = reason === undefined ? undefined : reason === "left" ? news[0] : notices.find(({ id }) => id < reason) ?? notices.at(-1);
    for (const notice of news.reverse()) {
      told.add(notice);
      if (notice !== target) announce(notice.message);
    }
    if (reason === undefined) return;
    if (target) (list.current?.children[notices.indexOf(target)] as HTMLElement | undefined)?.focus();
    else if (front) dock.current?.querySelector<HTMLElement>("h3")?.focus();
    else onLeave();
  });

  function dismiss(id: number) {
    if (!ready()) return;
    wanted.current = id;
    onDismissNotice(id);
  }
  // The dismissed notice also leaves with focus inside: the press counts.
  const focusLost = (element: HTMLElement) => { if (typeof wanted.current !== "number") wanted.current = element; };

  // A new notice is the first of the list: a list that was scrolled shows it,
  // unless the user is in the list.
  useLayoutEffect(() => {
    if (list.current && !list.current.contains(document.activeElement)) list.current.scrollTop = 0;
  }, [noticeCount]);

  if (!front && notices.length === 0) return null;
  const classes = ["approval-dock", front && "approval-dock--card", notices.length > 0 && "approval-dock--notices"].filter(Boolean).join(" ");
  return (
    <section ref={dock} className={classes} aria-label={front && t("session.approval.title")}>
      {notices.length > 0 && (
        <div ref={list} className="approval-notices">
          {notices.map(({ id, message }) => <DockNotice key={id} message={message} onDismiss={() => dismiss(id)} onFocusLost={focusLost} />)}
        </div>
      )}
      {front && <ApprovalCard key={front.approval.id} pending={front} total={approvals.length} onRespond={(decision) => onRespond(front, decision)} onFocusLost={focusLost} />}
    </section>
  );
}
