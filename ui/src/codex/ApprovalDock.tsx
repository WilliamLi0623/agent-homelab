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
import { approvalKind } from "./sessionReducer";
import type { PendingApproval } from "./types";

// A press that was meant for something else must not answer a card that has
// just appeared under the finger.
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

function useGuard(token: string): () => boolean {
  const since = useRef(0);
  useLayoutEffect(() => { since.current = performance.now(); }, [token]);
  return () => performance.now() - since.current >= GUARD_MS;
}

interface ApprovalCardProps {
  pending: PendingApproval;
  total: number;
  onRespond(decision: string): void;
  onFocusLost(): void;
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

  const focusLost = useRef(onFocusLost);
  useEffect(() => { focusLost.current = onFocusLost; });
  useLayoutEffect(() => {
    const node = card.current;
    return () => { if (node?.contains(document.activeElement)) focusLost.current(); };
  }, []);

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

// The notices that were announced or took focus. A notice stays the same object
// until it is dismissed, so a session that is opened again does not repeat it.
const told = new WeakSet<Message>();

interface ApprovalDockProps {
  sessionID: string;
  approvals: PendingApproval[];
  notice?: Message;
  onRespond(pending: PendingApproval, decision: string): void;
  onDismissNotice(): void;
  // Focus was in a card that left, and nothing else here can take it.
  onLeave(): void;
}

// One request at a time, the oldest first. Its arrival moves no focus.
export function ApprovalDock({ sessionID, approvals, notice, onRespond, onDismissNotice, onLeave }: ApprovalDockProps) {
  const { t } = useI18n();
  const announce = useAnnounce();
  const dock = useRef<HTMLElement>(null);
  const noticeRef = useRef<HTMLDivElement>(null);
  const focusLost = useRef(false);
  const front = approvals[0];

  // Runs after a card has left: the result of the answer first, then the next
  // request, then the composer. A new notice that does not take focus is
  // announced.
  useLayoutEffect(() => {
    const newNotice = notice !== undefined && !told.has(notice);
    if (newNotice) told.add(notice);
    if (!focusLost.current) {
      if (newNotice) announce(notice);
      return;
    }
    focusLost.current = false;
    if (newNotice && noticeRef.current) noticeRef.current.focus();
    else if (front) dock.current?.querySelector<HTMLElement>("h3")?.focus();
    else onLeave();
  });

  if (!front && !notice) return null;
  return (
    <section ref={dock} className="approval-dock" aria-label={front && t("session.approval.title")}>
      {notice && <Notice ref={noticeRef} tone="warning" onDismiss={() => { focusLost.current = true; onDismissNotice(); }}>{t.message(notice)}</Notice>}
      {front && <ApprovalCard key={`${sessionID} ${front.approval.id}`} pending={front} total={approvals.length} onRespond={(decision) => onRespond(front, decision)} onFocusLost={() => { focusLost.current = true; }} />}
    </section>
  );
}
