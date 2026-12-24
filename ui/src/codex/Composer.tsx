import { useImperativeHandle, useLayoutEffect, useRef, useState, type FormEvent, type KeyboardEvent, type Ref } from "react";
import { useI18n } from "../i18n/context";
import type { MessageKey } from "../i18n/types";
import { useAnnounce } from "../ui/Announcer";
import { Button } from "../ui/Button";
import { Field } from "../ui/Field";
import { Notice } from "../ui/Notice";
import type { SessionSummary, TurnState } from "./types";

export interface ComposerHandle { focus(): void }

interface ComposerProps {
  session: SessionSummary;
  draft: string;
  turn: TurnState;
  approvalWaiting: boolean;
  gone: boolean;
  // Why the last message was not sent; its text is back in the draft.
  refused?: MessageKey;
  mayBeStuck: boolean;
  routeAccepted: boolean;
  reloading: boolean;
  onDraft(text: string): void;
  onSend(): void;
  onAcceptRoute(): void;
  onUnlock(): void;
  onReload(): void;
  ref?: Ref<ComposerHandle>;
}

// The text can always be typed; only sending waits. The parent renders this
// for one session at a time, and every callback belongs to that session.
export function Composer({ session, draft, turn, approvalWaiting, gone, refused, mayBeStuck, routeAccepted, reloading, onDraft, onSend, onAcceptRoute, onUnlock, onReload, ref }: ComposerProps) {
  const { t } = useI18n();
  const announce = useAnnounce();
  const text = useRef<HTMLTextAreaElement>(null);
  const result = useRef<HTMLDivElement>(null);
  // The session whose unknown route is in question, so the question does not
  // follow the user to another one.
  const [asking, setAsking] = useState<string>();
  const routeUnknown = !routeAccepted && session.mode !== "normal" && session.mode !== "quota_fallback";
  const asksRoute = routeUnknown && asking === session.id && turn.kind === "idle" && !gone;

  useImperativeHandle(ref, () => ({ focus: () => text.current?.focus() }), []);

  // The result of a send takes focus, except from someone who is already
  // typing the next message: that person only hears it. That the session is
  // gone is announced, unless the result that takes focus says so already.
  const outcome: MessageKey | undefined = turn.kind === "unknown" ? "session.composer.unknownTitle" : refused && turn.kind === "idle" ? "session.composer.refused" : asksRoute ? "session.route.unknownTitle" : undefined;
  const before = useRef({ id: session.id, outcome, turn: turn.kind, draft, gone });
  useLayoutEffect(() => {
    const last = before.current;
    before.current = { id: session.id, outcome, turn: turn.kind, draft, gone };
    if (last.id !== session.id) return;
    const settled = outcome !== undefined && last.outcome !== outcome && (last.turn === "sending" || asksRoute);
    const typing = last.turn === "sending" && last.draft !== "" && document.activeElement === text.current;
    if (settled && !typing) result.current?.focus();
    else if (gone && !last.gone) announce({ key: "error.session.notFound" });
    else if (settled) announce({ key: outcome });
  }, [announce, asksRoute, draft, gone, outcome, session.id, turn.kind]);

  function hasText(): boolean {
    if (draft.trim()) return true;
    text.current?.focus();
    return false;
  }

  function attempt() {
    if (gone || turn.kind !== "idle" || !hasText()) return;
    if (routeUnknown) {
      setAsking(session.id);
      return;
    }
    onSend();
  }

  // The text may have been emptied while the question was open.
  function sendAnyway() {
    if (!hasText()) return;
    onAcceptRoute();
    onSend();
    text.current?.focus();
  }

  function handleSubmit(event: FormEvent) {
    event.preventDefault();
    attempt();
  }

  function handleKeyDown(event: KeyboardEvent) {
    if (event.nativeEvent.isComposing || event.keyCode === 229 || event.repeat) return;
    if (event.key !== "Enter" || !(event.ctrlKey || event.metaKey)) return;
    event.preventDefault();
    attempt();
  }

  const waits: MessageKey | undefined =
    turn.kind === "active" ? (approvalWaiting ? "session.composer.waitingApproval" : "session.composer.keepDraft")
      : turn.kind === "unknown" ? "session.composer.unknownBody"
        : turn.kind === "recovered" ? "session.composer.keepDraft"
          : undefined;
  const checks = (turn.kind === "unknown" || turn.kind === "recovered") && (
    <>
      <Button busy={reloading} onClick={onReload}>{t("session.composer.reload")}</Button>
      {turn.reloaded && <Button onClick={() => { onUnlock(); text.current?.focus(); }}>{t("session.composer.unlock")}</Button>}
    </>
  );

  return (
    <form className="turn-composer" onSubmit={handleSubmit}>
      {gone && <Notice tone="danger">{t("error.session.notFound")}</Notice>}
      <Field id="turn-text" label={t("session.composer.to", { session: session.id })}>
        {(field) => <textarea {...field} ref={text} name="text" dir="auto" rows={2} value={draft} readOnly={gone} placeholder={t("session.composer.placeholder")} onChange={(event) => onDraft(event.target.value)} onKeyDown={handleKeyDown} />}
      </Field>
      {turn.kind === "unknown" && <Notice ref={result} tone="unknown" title={t("session.composer.unknownTitle")} actions={checks} />}
      {turn.kind === "recovered" && <Notice tone="unknown" actions={checks}>{t("session.composer.recovered")}</Notice>}
      {asksRoute && <Notice ref={result} tone="unknown" title={t("session.route.unknownTitle")} actions={<Button onClick={sendAnyway}>{t("session.route.sendAnyway")}</Button>} />}
      {refused && turn.kind === "idle" && !asksRoute && <Notice ref={result} tone="danger" title={t("session.composer.refused")}>{t.message({ key: refused })}</Notice>}
      {mayBeStuck && !gone && <p className="turn-composer__stuck">{t("session.composer.stuck")}</p>}
      {!gone && (
        <div className="turn-composer__footer">
          <Button type="submit" variant="primary" busy={turn.kind === "sending"} unavailable={waits && t.message({ key: waits })}>{turn.kind === "sending" ? t("common.sending") : t("session.composer.send")}</Button>
          {turn.kind === "idle" && <span className="turn-composer__hint">{t("session.composer.shortcut")}</span>}
        </div>
      )}
    </form>
  );
}
