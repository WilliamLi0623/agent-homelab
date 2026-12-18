import { FormEvent, useEffect, useRef, useState } from "react";
import { ControllerError, createTask, getUIStatus, listTasks } from "./api/controller";
import type { Task } from "./types";
import TaskDetail from "./components/TaskDetail";
import StateBadge from "./components/StateBadge";
import { I18nProvider, useI18n } from "./i18n/context";
import LanguageSwitcher from "./i18n/LanguageSwitcher";
import type { Message } from "./i18n/types";

const initialForm = { repository: "", base_ref: "main", objective: "" };

function makeIdempotencyKey(): string {
  return `ui-${Date.now()}-${Math.random().toString(16).slice(2)}`;
}

type TaskForm = typeof initialForm;

export interface SubmissionIntent {
  readonly form: TaskForm;
  readonly key: string;
}

// One composed submission keeps one idempotency key: a resubmit after a lost
// reply or an outage reuses it, so the Controller returns the task it already
// created. Changed content, or a confirmed success, starts a new submission.
export function submissionIntentFor(current: SubmissionIntent | undefined, form: TaskForm): SubmissionIntent {
  if (current && current.form.repository === form.repository && current.form.base_ref === form.base_ref && current.form.objective === form.objective) return current;
  return { form: { ...form }, key: makeIdempotencyKey() };
}

export default function App() {
  return <I18nProvider titleKey="console.documentTitle"><TaskConsole /></I18nProvider>;
}

function TaskConsole() {
  const { t, format } = useI18n();
  const [tasks, setTasks] = useState<Task[]>([]);
  const [selectedID, setSelectedID] = useState<string>();
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<ControllerError>();
  const [mobileNavOpen, setMobileNavOpen] = useState(false);
  const [form, setForm] = useState(initialForm);
  const [creating, setCreating] = useState(false);
  const [createdMessage, setCreatedMessage] = useState<Message>();
  const [readOnly, setReadOnly] = useState(false);
  const submission = useRef<SubmissionIntent | undefined>(undefined);

  useEffect(() => {
    let active = true;
    getUIStatus()
      .then((status) => {
        if (active) setReadOnly(Boolean(status.read_only));
      })
      .catch(() => undefined);
    listTasks()
      .then((next) => {
        if (active) {
          setTasks(next);
          setSelectedID(next[0]?.id);
        }
      })
      .catch((cause: unknown) => {
        if (active) setError(cause instanceof ControllerError ? cause : new ControllerError(0, "error.task.loadList"));
      })
      .finally(() => active && setLoading(false));
    return () => {
      active = false;
    };
  }, []);

  async function submitTask(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    setCreating(true);
    setError(undefined);
    setCreatedMessage(undefined);
    const intent = submissionIntentFor(submission.current, form);
    submission.current = intent;
    try {
      const task = await createTask({ ...intent.form, idempotency_key: intent.key });
      if (submission.current === intent) submission.current = undefined;
      setTasks((current) => [task, ...current.filter((item) => item.id !== task.id)]);
      setSelectedID(task.id);
      setForm(initialForm);
      setCreatedMessage({ key: "console.created" });
    } catch (cause: unknown) {
      if (!(cause instanceof ControllerError)) setError(new ControllerError(0, "error.task.unknownOutcome", "unavailable"));
      else if (cause.errorClass === "unavailable") setError(new ControllerError(cause.status, "error.task.unknownOutcome", cause.errorClass));
      else setError(cause);
    } finally {
      setCreating(false);
    }
  }

  function updateTask(updated: Task) {
    setTasks((current) => current.map((task) => task.id === updated.id ? updated : task));
  }

  const active = tasks.filter((task) => ["RUNNING", "DISPATCHED", "VALIDATING", "PUBLISHING"].includes(task.state)).length;
  const attention = tasks.filter((task) => ["FAILED", "BLOCKED"].includes(task.state)).length;

  return (
    <div className="app-shell">
      <header className="topbar">
        <div className="brand"><span className="brand-mark" aria-hidden="true" /> <span>{t("console.brand")}</span></div>
        <button type="button" className="menu-button" aria-expanded={mobileNavOpen} aria-controls="main-nav" onClick={() => setMobileNavOpen((open) => !open)}>{t("console.menu")}</button>
        <nav id="main-nav" className={mobileNavOpen ? "main-nav is-open" : "main-nav"} aria-label={t("common.primaryNavigation")}>
          <a href="#tasks" onClick={() => setMobileNavOpen(false)}>{t("console.nav.tasks")}</a>
          {!readOnly && <a href="#new-task" onClick={() => setMobileNavOpen(false)}>{t("console.newTask")}</a>}
          <a href="#operations" onClick={() => setMobileNavOpen(false)}>{t("console.nav.operations")}</a>
        </nav>
        <span className="connection-status" aria-label={t("console.connection.label")}>{readOnly ? t("console.connection.readOnly") : t("console.connection.private")}</span>
        <LanguageSwitcher />
      </header>

      <main className="main-content">
        <section className="page-intro" aria-labelledby="page-title">
          <div>
            <p className="eyebrow">{t("console.intro.eyebrow")}</p>
            <h1 id="page-title">{t("console.intro.title")}</h1>
            <p className="intro-copy">{t("console.intro.copy")}</p>
          </div>
          {!readOnly && <a className="button button-primary" href="#new-task">{t("console.newTask")}</a>}
        </section>

        {readOnly && <div className="notice notice-info" role="status">{t("console.readOnly.banner")}</div>}

        {error && <div className="notice notice-error" role="alert"><strong>{t("console.error.heading")}</strong><span>{t.message({ key: error.messageKey })}</span>{error.status > 0 && <code className="notice-code">{`${error.status} ${error.errorClass}`}</code>}</div>}
        {createdMessage && <div className="notice notice-success" role="status">{t.message(createdMessage)}</div>}

        <section className="metric-row" aria-label={t("console.summary.label")}>
          <div><span className="metric-label">{t("console.summary.visible")}</span><strong className="metric-value">{format.number(tasks.length)}</strong></div>
          <div><span className="metric-label">{t("console.summary.active")}</span><strong className="metric-value">{format.number(active)}</strong><span className="metric-hint">{t("console.summary.activeHint")}</span></div>
          <div><span className="metric-label">{t("console.summary.attention")}</span><strong className="metric-value">{format.number(attention)}</strong><span className="metric-hint">{t("console.summary.attentionHint")}</span></div>
        </section>

        <section id="tasks" className="workspace-grid">
          <div className="task-list-panel" aria-labelledby="task-list-title">
            <div className="section-heading"><div><p className="eyebrow">{t("console.list.eyebrow")}</p><h2 id="task-list-title">{t("console.list.title")}</h2></div><span className="muted-label">{loading ? t("common.loading") : t("console.list.total", { count: tasks.length })}</span></div>
            {loading && <p className="state-message" role="status">{t("console.list.loading")}</p>}
            {!loading && tasks.length === 0 && <p className="state-message">{t("console.list.empty")}</p>}
            {!loading && tasks.length > 0 && <ul className="task-list" role="list">{tasks.map((task) => <li key={task.id}><button type="button" className={task.id === selectedID ? "task-row is-selected" : "task-row"} onClick={() => setSelectedID(task.id)}><span className="task-row-main"><strong>{task.objective}</strong><span>{task.repository} · {task.base_ref}</span></span><StateBadge kind="task" code={task.state} /></button></li>)}</ul>}
          </div>

          {selectedID ? <TaskDetail key={selectedID} taskID={selectedID} readOnly={readOnly} onTaskChanged={updateTask} /> : <aside className="task-detail-panel"><p className="state-message">{t("console.detail.placeholder")}</p></aside>}
        </section>

        {!readOnly && <section id="new-task" className="new-task-section" aria-labelledby="new-task-title">
          <div className="section-heading"><div><p className="eyebrow">{t("console.form.eyebrow")}</p><h2 id="new-task-title">{t("console.newTask")}</h2></div></div>
          <form className="task-form" onSubmit={submitTask}>
            <label htmlFor="repository">{t("console.form.repository")}<input id="repository" name="repository" required value={form.repository} onChange={(event) => setForm({ ...form, repository: event.target.value })} placeholder={t("console.form.repositoryPlaceholder")} /></label>
            <label htmlFor="base-ref">{t("console.form.baseRef")}<input id="base-ref" name="base_ref" required value={form.base_ref} onChange={(event) => setForm({ ...form, base_ref: event.target.value })} /></label>
            <label htmlFor="worker-role">{t("console.form.workerRole")}<output id="worker-role" aria-readonly="true">{t("console.form.workerRoleAutomatic")}</output></label>
            <label className="field-wide" htmlFor="objective">{t("console.form.objective")}<textarea id="objective" name="objective" required rows={4} value={form.objective} onChange={(event) => setForm({ ...form, objective: event.target.value })} placeholder={t("console.form.objectivePlaceholder")} /></label>
            <div className="form-actions"><button type="submit" className="button button-primary" disabled={creating}>{creating ? t("console.form.submitting") : t("console.form.submit")}</button><span className="helper-text">{t("console.form.helper")}</span></div>
          </form>
        </section>}
      </main>
    </div>
  );
}
