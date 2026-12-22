import { FormEvent, MouseEvent, useCallback, useEffect, useMemo, useRef, useState } from "react";
import { ControllerError, createTask, getUIStatus, listTasks } from "./api/controller";
import type { Task } from "./types";
import TaskDetail from "./components/TaskDetail";
import StateBadge from "./components/StateBadge";
import { formatHash, isStateHash, parseHash, type TaskFilterState } from "./hash";
import { I18nProvider, useI18n } from "./i18n/context";
import LanguageSwitcher from "./i18n/LanguageSwitcher";
import type { Message } from "./i18n/types";

const initialForm = { repository: "", base_ref: "main", objective: "" };
const POLL_INTERVAL_MS = 15_000;
const ACTIVE_STATES = new Set(["RECEIVED", "PLANNED", "WAITING_FOR_CAPACITY", "QUEUED", "DISPATCHED", "RUNNING", "VALIDATING", "PUBLISHING"]);
const ATTENTION_STATES = new Set(["FAILED", "BLOCKED"]);
const DONE_STATES = new Set(["SUCCEEDED", "CANCELLED"]);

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

function matchesStateGroup(state: string, group: TaskFilterState): boolean {
  if (group === "active") return ACTIVE_STATES.has(state);
  if (group === "attention") return ATTENTION_STATES.has(state);
  if (group === "done") return DONE_STATES.has(state);
  return true;
}

function ErrorNotice({ error }: { error: ControllerError }) {
  const { t } = useI18n();
  return <div className="notice notice-error" role="alert"><strong>{t("console.error.heading")}</strong><span>{t.message({ key: error.messageKey })}</span>{error.status > 0 && <code className="notice-code">{`${error.status} ${error.errorClass}`}</code>}</div>;
}

function TaskConsole() {
  const { t, format } = useI18n();
  const initialHash = useRef(parseHash(typeof window !== "undefined" ? window.location.hash : "")).current;
  const [tasks, setTasks] = useState<Task[]>([]);
  const [selectedID, setSelectedID] = useState<string | undefined>(initialHash.task);
  const [repoFilter, setRepoFilter] = useState(initialHash.repo ?? "");
  const [stateFilter, setStateFilter] = useState<TaskFilterState>(initialHash.state ?? "all");
  const [searchQuery, setSearchQuery] = useState(initialHash.q ?? "");
  const [loading, setLoading] = useState(true);
  // Kept apart from the submission error: a successful poll clears only this one.
  const [listError, setListError] = useState<ControllerError>();
  const [error, setError] = useState<ControllerError>();
  const [mobileNavOpen, setMobileNavOpen] = useState(false);
  const [form, setForm] = useState(initialForm);
  const [creating, setCreating] = useState(false);
  const [createdMessage, setCreatedMessage] = useState<Message>();
  const [readOnly, setReadOnly] = useState<boolean | undefined>(undefined);
  const [intakePaused, setIntakePaused] = useState(false);
  const [toolchains, setToolchains] = useState<string[]>([]);
  const submission = useRef<SubmissionIntent | undefined>(undefined);
  const hasLoadedTasks = useRef(false);
  const stateHash = useRef("");
  const searchInputRef = useRef<HTMLInputElement>(null);
  const taskRowRefs = useRef<Map<string, HTMLButtonElement>>(new Map());

  const loadTaskList = useCallback((initial = false) => {
    return listTasks()
      .then((next) => {
        const ordered = next.slice().reverse();
        hasLoadedTasks.current = true;
        setListError(undefined);
        setTasks(ordered);
        setSelectedID((current) => {
          if (current && ordered.some((item) => item.id === current)) return current;
          if (!initial && current) return current;
          return ordered[0]?.id;
        });
      });
  }, []);

  useEffect(() => {
    let active = true;
    getUIStatus()
      .then((status) => {
        if (!active) return;
        setReadOnly(Boolean(status.read_only));
        setIntakePaused(Boolean(status.intake_paused));
        setToolchains(Array.isArray(status.toolchains) ? status.toolchains : []);
      })
      .catch(() => undefined);
    loadTaskList(true)
      .catch((cause: unknown) => {
        if (active) setListError(cause instanceof ControllerError ? cause : new ControllerError(0, "error.task.loadList"));
      })
      .finally(() => active && setLoading(false));

    const timer = window.setInterval(() => {
      if (document.visibilityState === "hidden") return;
      void loadTaskList(false).catch(() => undefined);
    }, POLL_INTERVAL_MS);

    function handleVisibility() {
      if (document.visibilityState === "visible") {
        void loadTaskList(false).catch(() => undefined);
      }
    }

    function handleHashChange() {
      if (!isStateHash(window.location.hash)) {
        // A plain anchor is not console state. Put the state back in the URL so
        // a reload keeps the selected task.
        if (stateHash.current) window.history.replaceState(null, "", stateHash.current);
        return;
      }
      const parsed = parseHash(window.location.hash);
      setRepoFilter(parsed.repo ?? "");
      setStateFilter(parsed.state ?? "all");
      setSearchQuery(parsed.q ?? "");
      if (parsed.task) setSelectedID(parsed.task);
    }

    document.addEventListener("visibilitychange", handleVisibility);
    window.addEventListener("hashchange", handleHashChange);
    return () => {
      active = false;
      window.clearInterval(timer);
      document.removeEventListener("visibilitychange", handleVisibility);
      window.removeEventListener("hashchange", handleHashChange);
    };
  }, [loadTaskList]);

  useEffect(() => {
    if (!hasLoadedTasks.current && !selectedID && !repoFilter && stateFilter === "all" && !searchQuery) return;
    const nextHash = formatHash({
      task: selectedID,
      repo: repoFilter || undefined,
      state: stateFilter,
      q: searchQuery || undefined,
    });
    stateHash.current = nextHash;
    if (window.location.hash !== nextHash) {
      const target = nextHash || `${window.location.pathname}${window.location.search}`;
      window.history.replaceState(null, "", target);
    }
  }, [selectedID, repoFilter, stateFilter, searchQuery]);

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

  function scrollToSection(id: string) {
    setMobileNavOpen(false);
    document.getElementById(id)?.scrollIntoView?.({ behavior: "smooth" });
  }

  // The location hash holds the console state, so the skip link moves focus
  // itself instead of following the anchor.
  function skipToContent(event: MouseEvent) {
    event.preventDefault();
    const main = document.getElementById("main-content");
    main?.scrollIntoView?.();
    main?.focus({ preventScroll: true });
  }

  const repositories = useMemo(
    () => Array.from(new Set(tasks.map((task) => task.repository))).sort(),
    [tasks],
  );

  const visibleTasks = useMemo(() => {
    const query = searchQuery.trim().toLowerCase();
    return tasks.filter((task) => {
      if (repoFilter && task.repository !== repoFilter) return false;
      if (!matchesStateGroup(task.state, stateFilter)) return false;
      if (query && !task.objective.toLowerCase().includes(query) && !task.repository.toLowerCase().includes(query) && !task.id.toLowerCase().includes(query) && !(task.idempotency_key?.toLowerCase().includes(query))) return false;
      return true;
    });
  }, [tasks, repoFilter, stateFilter, searchQuery]);

  const active = tasks.filter((task) => ["RUNNING", "DISPATCHED", "VALIDATING", "PUBLISHING"].includes(task.state)).length;
  const attention = tasks.filter((task) => ["FAILED", "BLOCKED"].includes(task.state)).length;
  const effectiveReadOnly = readOnly !== false;

  useEffect(() => {
    function isEditableTarget(target: EventTarget | null): boolean {
      if (!(target instanceof HTMLElement)) return false;
      const tag = target.tagName;
      return tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT" || target.isContentEditable;
    }

    function handleKeyDown(event: KeyboardEvent) {
      if (event.metaKey || event.ctrlKey || event.altKey) return;
      if (event.key === "Escape" && document.activeElement === searchInputRef.current) {
        event.preventDefault();
        if (searchQuery) setSearchQuery("");
        else searchInputRef.current?.blur();
        return;
      }
      if (isEditableTarget(event.target)) return;
      if (event.key === "/") {
        event.preventDefault();
        searchInputRef.current?.focus();
        searchInputRef.current?.select();
        return;
      }
      // The arrow keys scroll everywhere except inside the task list.
      const arrow = event.key === "ArrowDown" || event.key === "ArrowUp";
      if (arrow && !(event.target instanceof Element && event.target.closest(".task-list"))) return;
      if ((arrow || event.key === "j" || event.key === "k") && visibleTasks.length > 0) {
        event.preventDefault();
        const delta = event.key === "j" || event.key === "ArrowDown" ? 1 : -1;
        const currentIndex = visibleTasks.findIndex((task) => task.id === selectedID);
        const nextIndex = currentIndex < 0 ? 0 : Math.min(visibleTasks.length - 1, Math.max(0, currentIndex + delta));
        const nextTask = visibleTasks[nextIndex];
        if (nextTask) {
          setSelectedID(nextTask.id);
          const button = taskRowRefs.current.get(nextTask.id);
          button?.scrollIntoView?.({ block: "nearest" });
          if (arrow || document.activeElement?.closest(".task-list")) button?.focus({ preventScroll: true });
        }
      }
    }

    window.addEventListener("keydown", handleKeyDown);
    return () => window.removeEventListener("keydown", handleKeyDown);
  }, [visibleTasks, selectedID, searchQuery]);

  return (
    <div className="app-shell">
      <a className="skip-link" href="#main-content" onClick={skipToContent}>{t("common.skipToContent")}</a>
      <header className="topbar">
        <div className="brand"><span className="brand-mark" aria-hidden="true" /> <span>{t("console.brand")}</span></div>
        <button type="button" className="menu-button" aria-expanded={mobileNavOpen} aria-controls="main-nav" onClick={() => setMobileNavOpen((open) => !open)}>{t("console.menu")}</button>
        <nav id="main-nav" className={mobileNavOpen ? "main-nav is-open" : "main-nav"} aria-label={t("common.primaryNavigation")}>
          <button type="button" className="nav-link" onClick={() => scrollToSection("tasks")}>{t("console.nav.tasks")}</button>
          {readOnly === false && <button type="button" className="nav-link" onClick={() => scrollToSection("new-task")}>{t("console.newTask")}</button>}
        </nav>
        {intakePaused && <span className="intake-paused">{t("console.intakePaused")}</span>}
        {toolchains.length > 0 && <span className="toolchains-badge mono" title={t("console.toolchains")}>{t("console.toolchainsList", { names: toolchains.join(", ") })}</span>}
        <span className="connection-status" aria-label={t("console.connection.label")}>{effectiveReadOnly ? t("console.connection.readOnly") : t("console.connection.private")}</span>
        <LanguageSwitcher />
      </header>

      <main id="main-content" className="main-content" tabIndex={-1}>
        <section className="page-intro" aria-labelledby="page-title">
          <div>
            <p className="eyebrow">{t("console.intro.eyebrow")}</p>
            <h1 id="page-title">{t("console.intro.title")}</h1>
            <p className="intro-copy">{effectiveReadOnly ? t("console.intro.copyReadOnly") : t("console.intro.copy")}</p>
          </div>
          {readOnly === false && <button type="button" className="button button-primary" onClick={() => scrollToSection("new-task")}>{t("console.newTask")}</button>}
        </section>

        {readOnly === true && <div className="notice notice-info" role="status">{t("console.readOnly.banner")}</div>}

        {listError && <ErrorNotice error={listError} />}
        {error && <ErrorNotice error={error} />}
        {createdMessage && <div className="notice notice-success" role="status">{t.message(createdMessage)}</div>}

        <section className="metric-row" aria-label={t("console.summary.label")}>
          <div><span className="metric-label">{t("console.summary.visible")}</span><strong className="metric-value">{format.number(visibleTasks.length)}</strong></div>
          <div><span className="metric-label">{t("console.summary.active")}</span><strong className="metric-value">{format.number(active)}</strong><span className="metric-hint">{t("console.summary.activeHint")}</span></div>
          <div><span className="metric-label">{t("console.summary.attention")}</span><strong className="metric-value">{format.number(attention)}</strong><span className="metric-hint">{t("console.summary.attentionHint")}</span></div>
        </section>

        <section id="tasks" className="workspace-grid">
          <div className="task-list-panel" aria-labelledby="task-list-title">
            <div className="section-heading"><div><p className="eyebrow">{t("console.list.eyebrow")}</p><h2 id="task-list-title">{t("console.list.title")}</h2></div><span className="muted-label">{loading ? t("common.loading") : t("console.list.total", { count: visibleTasks.length })}</span></div>
            <div className="task-filters" role="search" aria-label={t("console.filter.label")}>
              <label className="task-filter">
                <span>{t("console.filter.repository")}</span>
                <select value={repoFilter} onChange={(event) => setRepoFilter(event.target.value)}>
                  <option value="">{t("console.filter.allRepositories")}</option>
                  {repositories.map((repo) => <option key={repo} value={repo}>{repo}</option>)}
                </select>
              </label>
              <label className="task-filter">
                <span>{t("console.filter.state")}</span>
                <select value={stateFilter} onChange={(event) => setStateFilter(event.target.value as TaskFilterState)}>
                  <option value="all">{t("console.filter.state.all")}</option>
                  <option value="active">{t("console.filter.state.active")}</option>
                  <option value="attention">{t("console.filter.state.attention")}</option>
                  <option value="done">{t("console.filter.state.done")}</option>
                </select>
              </label>
              <label className="task-filter task-filter--search">
                <span>{t("console.filter.search")}</span>
                <input ref={searchInputRef} type="search" value={searchQuery} onChange={(event) => setSearchQuery(event.target.value)} placeholder={t("console.filter.searchPlaceholder")} />
              </label>
            </div>
            {loading && <p className="state-message" role="status">{t("console.list.loading")}</p>}
            {!loading && tasks.length === 0 && <p className="state-message">{effectiveReadOnly ? t("console.list.emptyReadOnly") : t("console.list.empty")}</p>}
            {!loading && tasks.length > 0 && visibleTasks.length === 0 && <p className="state-message">{t("console.filter.noMatch")}</p>}
            {!loading && visibleTasks.length > 0 && <ul className="task-list" role="list">{visibleTasks.map((task) => <li key={task.id}><button ref={(el) => { if (el) taskRowRefs.current.set(task.id, el); else taskRowRefs.current.delete(task.id); }} type="button" aria-current={task.id === selectedID ? "true" : undefined} className={task.id === selectedID ? "task-row is-selected" : "task-row"} onClick={() => setSelectedID(task.id)}><span className="task-row-main"><strong title={task.objective}>{task.objective}</strong><span>{task.repository} · {task.base_ref}</span></span><StateBadge kind="task" code={task.state} /></button></li>)}</ul>}
          </div>

          {selectedID ? <TaskDetail key={selectedID} taskID={selectedID} readOnly={effectiveReadOnly} onTaskChanged={updateTask} /> : <aside className="task-detail-panel"><p className="state-message">{effectiveReadOnly ? t("console.detail.placeholderReadOnly") : t("console.detail.placeholder")}</p></aside>}
        </section>

        {readOnly === false && <section id="new-task" className="new-task-section" aria-labelledby="new-task-title">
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
