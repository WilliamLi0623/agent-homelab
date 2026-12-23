import { useEffect, useRef, type FormEvent, type JSX, type KeyboardEvent } from "react";
import { useI18n } from "../i18n/context";
import type { Message } from "../i18n/types";
import { Button } from "../ui/Button";
import { Field } from "../ui/Field";
import { ActionNotice, CheckIntake, ResultSlot } from "./TaskActions";
import type { ActionResult } from "./uncertainRequests";

interface ContinueFormProps {
  draft: string;
  onDraft(text: string): void;
  // The text belongs to a request without a confirmed outcome: it is shown
  // read-only and only the identical request can be sent.
  checking: boolean;
  // Says so when no result of this panel does.
  lockedBy?: Message;
  // `sending` is this form's own request; `busy` any request of the task.
  sending: boolean;
  busy: boolean;
  blocked?: Message;
  result?: ActionResult;
  onSend(): void;
  // Set while intake is paused.
  onCheckIntake?(): void;
}

export function ContinueForm({ draft, onDraft, checking, lockedBy, sending, busy, blocked, result, onSend, onCheckIntake }: ContinueFormProps): JSX.Element {
  const { t } = useI18n();
  const field = useRef<HTMLTextAreaElement>(null);
  const fieldError = result?.field ? t.message(result.message) : undefined;
  useEffect(() => {
    if (result?.field) field.current?.focus();
  }, [result]);

  function submit() {
    if (busy || blocked) return;
    // Nothing to send yet: go to the place where it is written.
    if (!draft.trim()) field.current?.focus();
    else onSend();
  }

  function onSubmit(event: FormEvent) {
    event.preventDefault();
    submit();
  }

  function onKeyDown(event: KeyboardEvent) {
    if (event.nativeEvent.isComposing || event.keyCode === 229 || event.defaultPrevented) return;
    if (event.key !== "Enter" || !(event.ctrlKey || event.metaKey) || event.shiftKey || event.altKey) return;
    event.preventDefault();
    if (!event.repeat) submit();
  }

  return (
    <form className="continue-form" onSubmit={onSubmit}>
      <Field id="continuation-body" label={t("detail.continueLabel")} error={fieldError}>
        {(attributes) => <textarea {...attributes} ref={field} rows={3} dir="auto" value={draft} readOnly={checking} onChange={(event) => onDraft(event.target.value)} onKeyDown={onKeyDown} placeholder={t("detail.continuePlaceholder")} />}
      </Field>
      {lockedBy && <ActionNotice tone="unknown" message={lockedBy} manner="quiet" />}
      <ResultSlot result={result?.field ? undefined : result} />
      <div className="task-actions__row">
        <Button type="submit" variant="primary" busy={busy} unavailable={blocked && t.message(blocked)}>
          {sending ? t("common.sending") : checking ? t("detail.continuation.checkSame") : t("detail.sendContinuation")}
        </Button>
        {onCheckIntake && <CheckIntake onCheck={onCheckIntake} />}
      </div>
    </form>
  );
}
