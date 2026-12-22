import { useEffect, useLayoutEffect, useRef, type FormEvent, type JSX, type KeyboardEvent } from "react";
import { useI18n } from "../i18n/context";
import { Button } from "../ui/Button";
import { errorCode, isUncertain, type UIErrorLike } from "../ui/errors";
import { Field } from "../ui/Field";
import { Notice } from "../ui/Notice";

export interface TaskForm { repository: string; base_ref: string; objective: string }

// A create that did not succeed. `form` is what was sent.
export interface CreateResult { readonly error: UIErrorLike; readonly form: TaskForm }

export const NEW_TASK_HEADING_ID = "new-task-title";

interface NewTaskViewProps {
  headingLevel: 1 | 2;
  form: TaskForm;
  onForm(form: TaskForm): void;
  intakePaused: boolean;
  submitting: boolean;
  result?: CreateResult;
  // The field that no longer holds what an unconfirmed request sent.
  changedAfterUnknown?: keyof TaskForm;
  onSubmit(): void;
  onCheckIntake(): void;
  // Absent where the task bar above already leads back.
  onClose?(): void;
}

export function NewTaskView({ headingLevel, form, onForm, intakePaused, submitting, result, changedAfterUnknown, onSubmit, onCheckIntake, onClose }: NewTaskViewProps): JSX.Element {
  const { t } = useI18n();
  const Heading = headingLevel === 1 ? "h1" : "h2";
  const objective = useRef<HTMLTextAreaElement>(null);
  const resultNotice = useRef<HTMLDivElement>(null);
  const pausedNotice = useRef<HTMLDivElement>(null);
  const submitButton = useRef<HTMLButtonElement>(null);
  const error = result?.error;
  const tooLarge = error?.errorClass === "too-large";
  const refusedByPause = error?.errorClass === "intake-paused";
  const paused = intakePaused || refusedByPause;
  const uncertain = error !== undefined && isUncertain(error);

  // The answer to the last submission takes focus where it appears. A result
  // that was already there when the view opened does not.
  const shown = useRef(result);
  useEffect(() => {
    if (result === shown.current) return;
    shown.current = result;
    const target = tooLarge ? objective.current : refusedByPause ? pausedNotice.current : resultNotice.current;
    target?.focus({ preventScroll: true });
    target?.scrollIntoView?.({ block: "nearest" });
  }, [result, tooLarge, refusedByPause]);

  // "Check again" goes away with the pause it asked about.
  const wasPaused = useRef(paused);
  useLayoutEffect(() => {
    if (wasPaused.current && !paused && document.activeElement === document.body) submitButton.current?.focus();
    wasPaused.current = paused;
  }, [paused]);

  function handleSubmit(event: FormEvent) {
    event.preventDefault();
    if (!submitting && !paused) onSubmit();
  }
  function handleKeyDown(event: KeyboardEvent<HTMLTextAreaElement>) {
    if (event.key !== "Enter" || !(event.ctrlKey || event.metaKey) || event.repeat || event.nativeEvent.isComposing || event.keyCode === 229) return;
    event.preventDefault();
    event.currentTarget.form?.requestSubmit();
  }
  const changed = (field: keyof TaskForm) => (changedAfterUnknown === field ? t("console.form.changedAfterUnknown") : undefined);
  const set = (field: keyof TaskForm, value: string) => onForm({ ...form, [field]: value });

  return (
    <section className="new-task" aria-labelledby={NEW_TASK_HEADING_ID}>
      <div className="new-task__head">
        <Heading id={NEW_TASK_HEADING_ID} tabIndex={-1}>{t("console.newTask")}</Heading>
        {onClose && <Button variant="quiet" onClick={onClose}>{t("common.close")}</Button>}
      </div>
      <form className="new-task__form" onSubmit={handleSubmit}>
        <Field id="repository" label={t("console.form.repository")} hint={changed("repository")}>
          {(field) => <input {...field} name="repository" required autoCapitalize="none" spellCheck={false} value={form.repository} onChange={(event) => set("repository", event.target.value)} placeholder={t("console.form.repositoryPlaceholder")} />}
        </Field>
        <Field id="base-ref" label={t("console.form.baseRef")} hint={changed("base_ref")}>
          {(field) => <input {...field} name="base_ref" required autoCapitalize="none" spellCheck={false} value={form.base_ref} onChange={(event) => set("base_ref", event.target.value)} />}
        </Field>
        <Field id="objective" label={t("console.form.objective")} hint={changed("objective")} error={tooLarge ? t("error.tooLarge") : undefined}>
          {(field) => <textarea {...field} ref={objective} name="objective" required rows={6} dir="auto" value={form.objective} onChange={(event) => set("objective", event.target.value)} onKeyDown={handleKeyDown} placeholder={t("console.form.objectivePlaceholder")} />}
        </Field>
        {error && !tooLarge && !refusedByPause && (
          <Notice ref={resultNotice} tone={uncertain ? "unknown" : error.errorClass === "conflict" ? "warning" : "danger"} title={t(uncertain ? "console.form.unknownTitle" : "console.form.refusedTitle")} code={errorCode(error)}>
            {uncertain ? t("error.task.unknownOutcome") : t.message({ key: error.messageKey })}
          </Notice>
        )}
        {paused && (
          <Notice ref={pausedNotice} tone="warning" actions={<Button onClick={onCheckIntake}>{t("common.checkAgain")}</Button>}>
            {intakePaused ? t("console.form.paused") : t("error.intakePaused")}
          </Notice>
        )}
        <div className="new-task__submit">
          <Button ref={submitButton} type="submit" variant="primary" busy={submitting} unavailable={paused ? t("console.intakePaused") : undefined}>{submitting ? t("console.form.submitting") : t("console.form.submit")}</Button>
        </div>
        <p className="region-text">{t("console.form.helper")}</p>
      </form>
    </section>
  );
}
