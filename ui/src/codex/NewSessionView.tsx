import { useEffect, useRef, type FormEvent, type KeyboardEvent } from "react";
import { useI18n } from "../i18n/context";
import type { Message } from "../i18n/types";
import { useAnnounce } from "../ui/Announcer";
import { Button } from "../ui/Button";
import { errorCode, isUncertain, type UIErrorLike } from "../ui/errors";
import { Field } from "../ui/Field";
import { Icon } from "../ui/Icon";
import { Notice } from "../ui/Notice";
import type { Region } from "../ui/region";
import { RecoveryButton, RegionState } from "../ui/RegionState";
import StatusSummary from "./StatusSummary";
import type { RoutingStatus, SessionSummary } from "./types";
import { useFocusLost } from "./useFocusLost";

// A path is an example of a format, not text to translate.
const CWD_EXAMPLE = "C:\\src\\project";
const NEEDS_LIST: Message = { key: "session.form.needsList" };

export interface NewSessionDraft { cwd: string; prompt: string }

interface NewSessionViewProps {
  draft: NewSessionDraft;
  onDraft(draft: NewSessionDraft): void;
  busy: boolean;
  result?: UIErrorLike;
  cwdError?: Message;
  status: Region<RoutingStatus>;
  // Nothing is started before this was read once: a start with an unknown
  // outcome is recognised by comparing with it.
  sessions: Region<SessionSummary[]>;
  // Beside the list the form closes; alone on the page it goes back.
  wide: boolean;
  onSubmit(): void;
  // Reads the list again.
  onRetry(): void;
  onClose(): void;
}

// The failed read of the list where the list itself is not in view. It leaves
// by itself when a later read succeeds.
function ListError({ sessions, onRetry, onFocusLost }: { sessions: Region<SessionSummary[]>; onRetry(): void; onFocusLost(): void }) {
  const { t } = useI18n();
  const node = useRef<HTMLDivElement>(null);
  useFocusLost(node, onFocusLost);
  return <div ref={node}><RegionState region={sessions} loading={t("session.list.loading")} errorTitle={t("session.list.failed")} onRetry={onRetry}>{() => null}</RegionState></div>;
}

export function NewSessionView({ draft, onDraft, busy, result, cwdError, status, sessions, wide, onSubmit, onRetry, onClose }: NewSessionViewProps) {
  const { t } = useI18n();
  const announce = useAnnounce();
  const heading = useRef<HTMLHeadingElement>(null);
  const form = useRef<HTMLFormElement>(null);
  const cwd = useRef<HTMLInputElement>(null);
  const notice = useRef<HTMLDivElement>(null);

  // The result of a request takes focus: the field at fault, else the notice.
  // A result that was already there when the form opened does not.
  const seen = useRef<unknown>(cwdError ?? result);
  useEffect(() => {
    const latest = cwdError ?? result;
    if (seen.current === latest) return;
    seen.current = latest;
    if (cwdError) cwd.current?.focus();
    else if (result) notice.current?.focus();
  }, [cwdError, result]);

  function handleSubmit(event: FormEvent) {
    event.preventDefault();
    if (busy) return;
    // The keyboard submits without a button too.
    if (sessions.phase === "ready") onSubmit();
    else announce(NEEDS_LIST);
  }

  function handleKeyDown(event: KeyboardEvent) {
    if (event.nativeEvent.isComposing || event.keyCode === 229 || event.repeat) return;
    if (event.key !== "Enter" || !(event.ctrlKey || event.metaKey)) return;
    event.preventDefault();
    form.current?.requestSubmit();
  }

  return (
    <div className="new-session">
      {!wide && <Button variant="quiet" onClick={onClose}><Icon name="back" />{t("session.back")}</Button>}
      <div className="new-session__heading">
        <h2 ref={heading} aria-level={wide ? 2 : 1} tabIndex={-1} data-pane-heading>{t("session.empty.button")}</h2>
        {wide && <Button variant="quiet" onClick={onClose}>{t("common.close")}</Button>}
      </div>
      <StatusSummary region={status} variant="full" />
      <form ref={form} className="new-session__form" onSubmit={handleSubmit}>
        <Field id="session-cwd" label={t("session.form.cwd")} hint={t("session.form.cwdHint", { example: CWD_EXAMPLE })} error={cwdError && t.message(cwdError)}>
          {(field) => <input {...field} ref={cwd} name="cwd" dir="ltr" required value={draft.cwd} placeholder={CWD_EXAMPLE} autoComplete="off" autoCapitalize="off" spellCheck={false} onChange={(event) => onDraft({ ...draft, cwd: event.target.value })} />}
        </Field>
        <Field id="session-first-prompt" label={t("session.form.prompt")}>
          {(field) => <textarea {...field} name="prompt" dir="auto" rows={5} required value={draft.prompt} placeholder={t("session.form.promptPlaceholder")} onChange={(event) => onDraft({ ...draft, prompt: event.target.value })} onKeyDown={handleKeyDown} />}
        </Field>
        {result && (isUncertain(result)
          ? <Notice ref={notice} tone="unknown" title={t("session.form.unknownTitle")} code={errorCode(result)}>{t("session.form.unknownCopy")}</Notice>
          : <Notice ref={notice} tone="danger" code={errorCode(result)} actions={result.errorClass === "access-session" && <RecoveryButton error={result} onRetry={onSubmit} />}>{t.message({ key: result.messageKey })}</Notice>)}
        {/* Beside the list the error and its button are already in view. */}
        {sessions.phase === "error" && !wide && <ListError sessions={sessions} onRetry={onRetry} onFocusLost={() => heading.current?.focus()} />}
        {sessions.phase === "ready"
          ? <Button type="submit" variant="primary" busy={busy}>{busy ? t("session.form.starting") : t("session.form.start")}</Button>
          : <p className="region-text">{t.message(NEEDS_LIST)}</p>}
        <p className="new-session__helper">{t("session.form.helper")}</p>
      </form>
    </div>
  );
}
