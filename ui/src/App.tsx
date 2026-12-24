import "./styles.css";
import { useCallback, useEffect, useLayoutEffect, useMemo, useReducer, useRef, useState } from "react";
import { flushSync } from "react-dom";
import { createTask } from "./api/controller";
import { stateKey } from "./components/labels";
import TaskDetail from "./components/TaskDetail";
import { DETAIL_HEADING_ID } from "./contracts";
import { I18nProvider, useI18n, usePageTitle } from "./i18n/context";
import { AboutConsole } from "./tasks/AboutConsole";
import { NewTaskView, type CreateResult, type TaskForm } from "./tasks/NewTaskView";
import { StateChips } from "./tasks/StateChips";
import { TaskBar } from "./tasks/TaskBar";
import { TaskFilters } from "./tasks/TaskFilters";
import { TaskList } from "./tasks/TaskList";
import { TopBar } from "./tasks/TopBar";
import { attentionAfter, groupSize, groupTasks, matchesFilters, retriedIDs } from "./tasks/triage";
import { useAttemptPeek } from "./tasks/useAttemptPeek";
import { skipTo, useNavigation } from "./tasks/useNavigation";
import { useShortcuts } from "./tasks/useShortcuts";
import { useTaskList } from "./tasks/useTaskList";
import { useUIStatus } from "./tasks/useUIStatus";
import type { Task } from "./types";
import { AnnouncerProvider, useAnnounce } from "./ui/Announcer";
import { asUIError, isUncertain, needsPageReload } from "./ui/errors";
import { Freshness } from "./ui/Freshness";
import { INITIAL_HEALTH, pageHealth, reduceHealth, type HealthEvent, type HealthState } from "./ui/health";
import { HealthBar } from "./ui/HealthBar";
import { safeLocal } from "./ui/storage";
import { useWide } from "./ui/useMediaQuery";
import { useNow } from "./ui/useNow";
import { useRovingList } from "./ui/useRovingList";
import "./console.css";

const initialForm: TaskForm = { repository: "", base_ref: "main", objective: "" };
const SHORTCUTS_KEY = "homelab.ui.shortcuts";
const HELD_KEY_MS = 150;
const NO_TASKS: Task[] = [];

function makeIdempotencyKey(): string {
  return `ui-${Date.now()}-${Math.random().toString(16).slice(2)}`;
}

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
  return <I18nProvider titleKey="console.documentTitle"><AnnouncerProvider><TaskConsole /></AnnouncerProvider></I18nProvider>;
}

// Without an open task there is no detail read left that could end its outage.
function consoleHealth(state: HealthState, event: HealthEvent | "detail-closed"): HealthState {
  return event === "detail-closed" ? { ...state, detail: INITIAL_HEALTH.detail } : reduceHealth(state, event);
}

function TaskConsole() {
  const { t } = useI18n();
  const announce = useAnnounce();
  const wide = useWide();
  const now = useNow();
  const [health, onHealth] = useReducer(consoleHealth, INITIAL_HEALTH);
  const { region, changedIDs, refresh: refreshList, upsert } = useTaskList(onHealth);
  const status = useUIStatus(onHealth);
  const refreshStatus = status.refresh;
  const writable = status.mode === "writable";
  const focusRow = useRef<(id: string) => boolean>(() => false);
  const { route, filters, setFilters, pane, go, showList, preselect, current, hrefFor } = useNavigation({ wide, writable, focusRow });
  const listShown = wide || pane === "list";

  const [reported, setReported] = useState<Task>();
  const [createdID, setCreatedID] = useState<string>();
  const [refreshToken, setRefreshToken] = useState(0);
  const [filtersOpen, setFiltersOpen] = useState(false);
  const [olderOpen, setOlderOpen] = useState(false);
  const [shortcutsOn, setShortcutsOn] = useState(() => safeLocal.get(SHORTCUTS_KEY) !== "off");
  const [form, setForm] = useState(initialForm);
  const [submitting, setSubmitting] = useState(false);
  const [result, setResult] = useState<CreateResult & { reads: number }>();
  const submission = useRef<SubmissionIntent | undefined>(undefined);
  const searchInput = useRef<HTMLInputElement>(null);
  const listPane = useRef<HTMLElement>(null);

  // The list: filtered, grouped, and flattened in display order for the keys.
  const listRead = region.phase === "ready";
  const tasks = listRead ? region.data : NO_TASKS;
  const { peeks, checked, learn } = useAttemptPeek({ tasks, enabled: listShown, skipID: route.task });
  const repositories = useMemo(() => Array.from(new Set(tasks.map((task) => task.repository))).sort(), [tasks]);
  const retried = useMemo(() => retriedIDs(tasks), [tasks]);
  const matching = useMemo(() => tasks.filter((task) => matchesFilters(task, filters)), [tasks, filters]);
  const groups = useMemo(() => groupTasks(matching, peeks, { now, selectedID: route.task, changedIDs, retried }), [matching, peeks, now, route.task, changedIDs, retried]);
  const shownGroups = filters.state === "all" ? groups : groups.filter((group) => group.id === filters.state);
  const rowIDs = shownGroups.flatMap((group) => [...group.tasks, ...(olderOpen ? group.older : [])]).map((task) => task.id);
  const shownCount = shownGroups.reduce((sum, group) => sum + groupSize(group), 0);
  const [attention, active, done] = groups.map(groupSize);
  const counts = listRead ? { attention, active, done, all: matching.length } : undefined;
  const narrowed = Boolean(filters.repo || filters.query.trim());
  const nextIDs = attentionAfter(matching, groups, route.task);
  const openRow = tasks.find((task) => task.id === route.task);
  const openTask = openRow ?? (reported?.id === route.task ? reported : undefined);
  const selectedHidden = openRow !== undefined && !shownGroups.some((group) => group.tasks.includes(openRow));
  const page = pageHealth(health, now);
  // One Reload button: in the bar, else in the list, else in the task view.
  const barShown = page.asOf !== undefined && ["outage", "expired", "denied"].includes(page.kind);
  const listNeedsReload = region.phase === "error" && needsPageReload(region.error);

  const heldKey = useRef<{ id: string; timer: number } | undefined>(undefined);
  const roving = useRovingList({ ids: rowIDs, selectedID: route.task, onMove: (id, repeat) => { if (wide) selectByKey(id, repeat); } });

  const labelOf = (task: Task) => {
    const key = stateKey("task", task.state);
    return key ? t.message({ key }) : task.state;
  };
  usePageTitle(pane === "detail" && openTask ? { key: "console.documentTitle.task", params: { state: labelOf(openTask), objective: Array.from(openTask.objective).slice(0, 80).join("") } } : undefined);

  function open(id: string, focus?: "detail") {
    window.clearTimeout(heldKey.current?.timer);
    heldKey.current = undefined;
    go({ task: id }, focus);
  }

  function selectTask(id: string) {
    if (!wide) return open(id, "detail");
    const task = tasks.find((item) => item.id === id);
    open(id);
    if (task && id !== route.task) announce({ key: "console.row.selected", params: { objective: task.objective, state: labelOf(task) } });
  }

  // While a key is held down only the position moves; the task loads after it.
  function selectByKey(id: string, repeat: boolean) {
    window.clearTimeout(heldKey.current?.timer);
    if (repeat) heldKey.current = { id, timer: window.setTimeout(() => selectTask(id), HELD_KEY_MS) };
    else selectTask(id);
  }
  useLayoutEffect(() => { focusRow.current = roving.focus; }, [roving.focus]);
  useEffect(() => () => window.clearTimeout(heldKey.current?.timer), []);

  function openNew() {
    void refreshStatus();
    go({ task: route.task, view: "new" }, "new");
  }

  useShortcuts({
    enabled: shortcutsOn && listShown,
    onSearch() {
      if (!filtersOpen) flushSync(() => setFiltersOpen(true));
      searchInput.current?.focus();
      searchInput.current?.select();
    },
    onStep(delta, repeat) {
      const focused = document.activeElement?.closest<HTMLElement>("[data-row]")?.dataset.row;
      const from = wide ? heldKey.current?.id ?? route.task : focused;
      const index = rowIDs.indexOf(from ?? "");
      const next = rowIDs[index < 0 ? 0 : Math.min(rowIDs.length - 1, Math.max(0, index + delta))];
      if (next === undefined || next === from) return;
      if (focused || !wide) roving.focus(next);
      if (wide) selectByKey(next, repeat);
    },
  });

  // A desktop page without a link opens the first row, once.
  const settled = useRef(false);
  useEffect(() => {
    if (!listRead || settled.current) return;
    settled.current = true;
    if (wide && !route.task && rowIDs[0]) preselect(rowIDs[0]);
  });

  useLayoutEffect(() => {
    if (wide) listPane.current?.querySelector('[aria-current="true"]')?.scrollIntoView?.({ block: "nearest" });
  }, [wide, route.task]);

  useEffect(() => { if (!route.task) onHealth("detail-closed"); }, [route.task]);
  // "Task created" is news only until another task or the list is opened.
  useEffect(() => { if (createdID !== route.task) setCreatedID(undefined); }, [createdID, route.task]);

  const filterKey = JSON.stringify([filters.repo, filters.query.trim()]);
  const announcedFilter = useRef(filterKey);
  useEffect(() => {
    if (announcedFilter.current === filterKey || !listRead) return;
    const timer = window.setTimeout(() => {
      announcedFilter.current = filterKey;
      announce({ key: "console.filter.matched", params: { count: shownCount } });
    }, 500);
    return () => window.clearTimeout(timer);
  }, [announce, filterKey, listRead, shownCount]);

  const handleTaskChanged = useCallback((task: Task) => {
    setReported(task);
    upsert(task);
  }, [upsert]);

  // The button goes away with the empty result. The search field is closed on a
  // phone, where the page heading takes focus instead.
  function clearFilters() {
    setFilters({ repo: "", state: "all", query: "" });
    searchInput.current?.focus();
    if (document.activeElement !== searchInput.current) document.getElementById("page-title")?.focus();
  }

  function refreshAll() {
    void refreshList();
    void refreshStatus();
    setRefreshToken((token) => token + 1);
  }

  async function submitTask() {
    if (submitting) return;
    const intent = submissionIntentFor(submission.current, form);
    submission.current = intent;
    setSubmitting(true);
    setResult(undefined);
    try {
      const task = await createTask({ ...intent.form, idempotency_key: intent.key });
      if (submission.current === intent) submission.current = undefined;
      upsert(task, true);
      setReported(task);
      setCreatedID(task.id);
      setForm((typed) => (submissionIntentFor(intent, typed) === intent ? initialForm : typed));
      go({ task: task.id }, "detail");
    } catch (cause: unknown) {
      const error = asUIError(cause, "error.task.unknownOutcome");
      setResult({ error, form: intent.form, reads: status.reads });
      // The mode, the pause or the sign-in is not what this page believes.
      if (["intake-paused", "read-only"].includes(error.errorClass) || needsPageReload(error)) void refreshStatus();
      // The outcome of a submission is never left on a form nobody sees.
      if (current().pane !== "new") go({ task: current().route.task, view: "new" }, "new");
    } finally {
      setSubmitting(false);
    }
  }

  // A pause that a later status read did not confirm is over.
  const shownResult = result && result.error.errorClass === "intake-paused" && status.reads > result.reads && !status.intakePaused ? undefined : result;
  const changedField = result && isUncertain(result.error) ? (["repository", "base_ref", "objective"] as const).find((field) => form[field] !== result.form[field]) : undefined;
  const chosen = narrowed || filters.state !== "all";

  return (
    <div className="console">
      <a className="skip-link" href="#main-content" onClick={(event) => skipTo(event, "main-content")}>{t("common.skipToContent")}</a>
      {wide && pane === "detail" && <a className="skip-link" href={`#${DETAIL_HEADING_ID}`} onClick={(event) => skipTo(event, DETAIL_HEADING_ID)}>{t("console.skipToDetail")}</a>}
      {listShown
        ? <TopBar mode={status.mode} intakePaused={status.intakePaused} onNew={writable ? openNew : undefined} />
        : <TaskBar onBack={showList} next={pane === "detail" ? { count: nextIDs.length, onNext: () => open(nextIDs[0], "detail") } : undefined} />}
      <HealthBar health={page} page="console" onRetry={refreshAll} />
      <main id="main-content" className="console-main" tabIndex={-1}>
        <section ref={listPane} className="list-pane" aria-label={t("console.intro.title")} hidden={!listShown}>
          <StateChips value={filters.state} counts={counts} onChange={(state) => setFilters({ state })} />
          <TaskFilters query={filters.query} repo={filters.repo} repositories={repositories} collapsed={!filtersOpen} onCollapsed={(collapsed) => setFiltersOpen(!collapsed)} onChange={(next) => setFilters(next)} searchRef={searchInput} />
          <div className="list-pane__facts">
            <Freshness at={listRead ? region.loadedAt : undefined} failed={listRead && region.failed !== undefined} />
            {chosen && listRead && <span>{t("console.list.count", { shown: shownCount, total: tasks.length })}</span>}
          </div>
          {wide && chosen && selectedHidden && <p className="region-text">{t("console.list.selectedHidden")}</p>}
          <TaskList
            region={region} groups={shownGroups} narrowed={narrowed} filter={filters.state} empty={t(writable ? "console.list.empty" : "console.list.emptyReadOnly")}
            selectedID={route.task} peeks={peeks} retried={retried} checked={checked} olderOpen={olderOpen} onOlder={setOlderOpen} roving={roving}
            errorActions={barShown && listNeedsReload ? <></> : undefined}
            onRetry={refreshAll} onClear={clearFilters}
            onOpen={selectTask} hrefFor={hrefFor}
          />
          <AboutConsole mode={status.mode} toolchains={status.toolchains} shortcutsOn={shortcutsOn} onShortcuts={(on) => { setShortcutsOn(on); safeLocal.set(SHORTCUTS_KEY, on ? "on" : "off"); }} />
        </section>
        {/* The task stays mounted behind the form: its stream and draft survive. */}
        <div className="detail-pane" hidden={pane === "new" || (!wide && pane === "list")}>
          {route.task
            ? <TaskDetail
                key={route.task} taskID={route.task} readOnly={!writable} intakePaused={status.intakePaused} headingLevel={wide ? 2 : 1} seed={openTask} listState={openRow?.state} refreshToken={refreshToken}
                initialNotice={createdID === route.task ? { key: "console.created" } : undefined}
                onTaskChanged={handleTaskChanged} onAttemptsRead={learn} onHealth={onHealth} onModeChanged={refreshStatus} reloadOffered={barShown || (listShown && listNeedsReload)} onShowList={showList}
              />
            : <p className="region-text">{t(writable ? "console.detail.placeholder" : "console.detail.placeholderReadOnly")}</p>}
        </div>
        {pane === "new" && (
          <div className="detail-pane">
            <NewTaskView
              headingLevel={wide ? 2 : 1} form={form} onForm={setForm} intakePaused={status.intakePaused} submitting={submitting} result={shownResult} changedAfterUnknown={changedField}
              onSubmit={() => void submitTask()} onCheckIntake={() => void refreshStatus()} onClose={wide ? () => go({ task: route.task }, route.task ? "detail" : "list") : undefined}
            />
          </div>
        )}
      </main>
    </div>
  );
}
