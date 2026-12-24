import "./detail.css";
import { useEffect, useMemo, useReducer, useRef, type JSX, type ReactNode } from "react";
import { DETAIL_HEADING_ID, type TaskDetailProps } from "../contracts";
import { useI18n } from "../i18n/context";
import type { Message } from "../i18n/types";
import type { AttemptDiff } from "../types";
import { useAnnounce } from "../ui/Announcer";
import { Button } from "../ui/Button";
import { errorCode, needsPageReload } from "../ui/errors";
import { Notice } from "../ui/Notice";
import type { Region } from "../ui/region";
import { RecoveryButton, RegionState } from "../ui/RegionState";
import { ScrollRegion } from "../ui/ScrollRegion";
import { Section } from "../ui/Section";
import { StateBadge } from "../ui/StateBadge";
import { relativeText, TimeText } from "../ui/TimeText";
import { UserText } from "../ui/UserText";
import { useWide } from "../ui/useMediaQuery";
import { useNow } from "../ui/useNow";
import { AttemptList } from "./AttemptList";
import { ContinueForm } from "./ContinueForm";
import { Conversation } from "./Conversation";
import DiffView from "./DiffView";
import { parseUnifiedDiff } from "./diff";
import { EventTimeline, StreamChip } from "./EventTimeline";
import { stateKey, TERMINAL_ATTEMPT_STATES, TERMINAL_TASK_STATES } from "./labels";
import { ResultSlot, TaskActions } from "./TaskActions";
import { TaskFacts } from "./TaskFacts";
import { CopyableID, TaskVerdict } from "./TaskVerdict";
import { useFocusArea } from "./useFocusArea";
import { useTaskDetail, type DiffRegion, type TaskCore } from "./useTaskDetail";
import { ParkedContinuations } from "./ParkedContinuations";
import { latestOf, taskVerdict, type VerdictKind } from "./verdict";

export { formatHistoricalAttemptProfile } from "./AttemptList";
export { MAX_PENDING_CONTINUATIONS, continuationIntentFor, pendingContinuationCount, pendingContinuationFor, resetPendingContinuations, savePendingContinuation, type ContinuationIntent } from "./continuationStore";
export { formatCancellationNotice } from "./uncertainRequests";

type SectionID = "attempts" | "diff" | "conversation" | "events" | "facts";

// What to look at after the verdict, most useful first.
const order: Readonly<Record<VerdictKind, readonly SectionID[]>> = {
  failed: ["attempts", "diff", "conversation", "events", "facts"],
  cancelled: ["attempts", "diff", "conversation", "events", "facts"],
  blocked: ["attempts", "conversation", "events", "diff", "facts"],
  unknown: ["attempts", "events", "conversation", "diff", "facts"],
  running: ["conversation", "events", "attempts", "diff", "facts"],
  waiting: ["conversation", "events", "attempts", "diff", "facts"],
  finishing: ["conversation", "events", "attempts", "diff", "facts"],
  succeeded: ["diff", "attempts", "conversation", "events", "facts"],
};

// The sections a user opened or closed, per task, for the page lifetime.
const toggles = new Map<string, Partial<Record<SectionID, boolean>>>();

// One panel per task: nothing of another task can stay on screen.
export default function TaskDetail(props: TaskDetailProps): JSX.Element {
  return <TaskPanel key={props.taskID} {...props} />;
}

function TaskPanel(props: TaskDetailProps): JSX.Element {
  const { taskID, readOnly = false, intakePaused = false, headingLevel = 2, seed, reloadOffered = false, onShowList } = props;
  const { t, format } = useI18n();
  const wide = useWide();
  const now = useNow();
  const detail = useTaskDetail(props);
  const { core } = detail;
  const [, redraw] = useReducer((count: number) => count + 1, 0);

  const task = core.phase === "ready" ? core.data.task : seed?.id === taskID ? seed : undefined;
  const notFound = core.phase === "error" && core.error.errorClass === "not-found";
  // The controls of a task that is gone were unmounted with it.
  const area = useFocusArea<HTMLElement>(() => { if (notFound) document.getElementById(DETAIL_HEADING_ID)?.focus(); });
  useStateAnnouncement(core.phase === "ready" ? core.data.task.state : undefined);

  function readLine(): string | undefined {
    if (core.phase !== "ready") return undefined;
    const relative = relativeText(format, core.loadedAt, now);
    if (TERMINAL_TASK_STATES.has(core.data.task.state)) return t("detail.read.final", { relative });
    return detail.stream === "live" && !core.failed && !detail.sessionExpired ? t("detail.read.live", { relative }) : t("detail.read.notLive", { relative });
  }

  return (
    <article ref={area.ref} onFocus={area.onFocus} onBlur={area.onBlur} className="task-detail" aria-labelledby={DETAIL_HEADING_ID}>
      <header className="task-detail__header">
        {task && !notFound && <StateBadge kind="task" code={task.state} />}
        {/* One heading element in every phase, so a focus on it survives them. */}
        <div className="task-detail__title"><UserText as={headingLevel === 1 ? "h1" : "h2"} id={DETAIL_HEADING_ID} clamp={3} tabIndex={-1} value={notFound ? t("detail.notFound.title") : task?.objective ?? taskID} /></div>
        {task && !notFound && (
          <p className="task-detail__meta">
            <span dir="ltr" translate="no">{task.repository}</span>
            <span dir="ltr" translate="no">{task.base_ref}</span>
            {task.created_at && <TimeText value={task.created_at} />}
          </p>
        )}
        {core.phase === "ready" && <p className="task-detail__read">{readLine()}</p>}
      </header>

      {core.phase === "loading" && <p className="region-text">{t("detail.loading")}</p>}
      {core.phase === "error" && (notFound ? (
        <div className="task-detail__missing">
          <p>{t("detail.notFound.body")}</p>
          <CopyableID value={taskID} label={t("detail.taskId")} />
          {onShowList && <Button onClick={onShowList}>{t("console.backToList")}</Button>}
        </div>
      ) : (
        <Notice tone="danger" live="assertive" title={t("detail.loadFailed")} code={errorCode(core.error)} actions={!(reloadOffered && needsPageReload(core.error)) && <RecoveryButton error={core.error} onRetry={detail.reload} />}>
          <p>{t.message({ key: core.error.messageKey })}</p>
          <CopyableID value={taskID} label={t("detail.taskId")} />
        </Notice>
      ))}
      {core.phase === "ready" && <LoadedTask {...core.data} detail={detail} readOnly={readOnly} intakePaused={intakePaused} wide={wide} level={headingLevel === 1 ? 2 : 3} onCheckIntake={() => props.onModeChanged?.()} onToggled={redraw} />}
    </article>
  );
}

// A change of the open task's state is announced; the first state is not.
function useStateAnnouncement(state: string | undefined) {
  const { t } = useI18n();
  const announce = useAnnounce();
  const previous = useRef<string | undefined>(undefined);
  useEffect(() => {
    if (state && previous.current && previous.current !== state) {
      const key = stateKey("task", state);
      announce({ key: "detail.announce.state", params: { state: key ? t.message({ key }) : state } });
    }
    previous.current = state ?? previous.current;
  }, [state]);
}

interface LoadedTaskProps extends TaskCore {
  detail: ReturnType<typeof useTaskDetail>;
  readOnly: boolean;
  intakePaused: boolean;
  wide: boolean;
  level: 2 | 3;
  onCheckIntake(): void;
  onToggled(): void;
}

function LoadedTask({ task, attempts, detail, readOnly, intakePaused, wide, level, onCheckIntake, onToggled }: LoadedTaskProps): JSX.Element {
  const { t, format } = useI18n();
  const { messages, events, continuation, parked } = detail;
  const latestAttempt = latestOf(attempts);
  const diff = detail.diff?.region.phase === "ready" ? detail.diff.region.data : undefined;
  const verdict = taskVerdict(task, attempts, diff);

  const canContinue = latestAttempt && latestAttempt.state !== "UNKNOWN" && !TERMINAL_ATTEMPT_STATES.has(latestAttempt.state);
  // A refused text stays where it was typed, also when the refusal was caused
  // by the end of the attempt.
  const showForm = !readOnly && (canContinue || continuation.checking || (continuation.result?.tone === "danger" && continuation.draft !== ""));
  const blocked: Message | undefined = intakePaused ? { key: "detail.action.paused" }
    : continuation.checking || latestAttempt?.state === "RUNNING" ? undefined : { key: "detail.continueWait" };
  const form = showForm
    ? <ContinueForm draft={continuation.draft} onDraft={continuation.setDraft} checking={continuation.checking} lockedBy={continuation.lockedBy} sending={detail.busy === "continue"} busy={detail.busy !== undefined} blocked={blocked} result={continuation.result} onSend={continuation.send} onCheckIntake={intakePaused ? onCheckIntake : undefined} />
    : !readOnly && <ResultSlot result={continuation.result} />;
  const setAside = <ParkedContinuations requests={parked.requests} attempts={attempts} result={parked.result} busy={detail.busy !== undefined} blocked={intakePaused ? t("detail.action.paused") : undefined} onCheck={readOnly ? undefined : parked.check} />;

  // "Live" is not said beside data that the last read could not confirm.
  const contradicted = detail.stream === "live" && detail.core.phase === "ready" && detail.core.failed !== undefined;

  const count = <T,>(region: Region<T[]>, text: (count: number) => string) => region.phase === "ready" ? text(region.data.length) : undefined;
  const sections: Record<SectionID, { title: string; summary?: ReactNode; content: ReactNode } | undefined> = {
    attempts: { title: t("detail.attempts"), summary: format.number(attempts.length), content: <AttemptList attempts={attempts} /> },
    diff: detail.diff && { title: t("detail.custody.title"), summary: diff && <DiffTotals diff={diff.diff} />, content: <DiffSection state={detail.diff} onRetry={detail.reloadDiff} /> },
    conversation: {
      title: t("detail.conversation"),
      summary: count(messages, (value) => t("detail.messageCount", { count: value })),
      content: <Conversation region={messages} writable={!readOnly} parked={setAside} form={form} onRetry={detail.reloadMessages} />,
    },
    events: {
      title: t("detail.events"),
      summary: <span className="task-detail__summary">{!contradicted && <StreamChip stream={detail.stream} sessionExpired={detail.sessionExpired} />}{count(events, format.number)}</span>,
      content: <EventTimeline region={events} stream={detail.stream} malformed={detail.malformedEvent} onReconnect={detail.reconnect} onRetry={detail.reloadEvents} />,
    },
    facts: { title: t("detail.facts"), content: <TaskFacts task={task} /> },
  };
  const shown = order[verdict.kind].filter((id) => sections[id]);

  // Narrow pages open the first section only, and never the diff. The section
  // that holds an unsettled instruction or its result is not hidden.
  function isOpen(id: SectionID): boolean {
    const chosen = toggles.get(task.id)?.[id];
    if (chosen !== undefined) return chosen;
    if (wide) return true;
    if (id === shown[0] && id !== "diff") return true;
    return id === "conversation" && (parked.requests.length > 0 || parked.result !== undefined || (!readOnly && (continuation.checking || continuation.result !== undefined)));
  }

  return (
    <>
      <TaskVerdict verdict={verdict} task={task} diff={diff} readOnly={readOnly} headingLevel={level}
        latestEvent={events.phase === "ready" ? events.data[events.data.length - 1] : undefined}
        actions={!readOnly && (
          <TaskActions task={task} latestAttempt={latestAttempt} hasUnknown={verdict.kind === "unknown"} intakePaused={intakePaused} busy={detail.busy}
            open={detail.open} cancellation={detail.cancellation} signals={detail.signals} result={detail.result}
            onStart={detail.start} onRetry={detail.retry} onCancel={detail.cancel} onCheckAttempts={detail.reload} onCheckCancellation={detail.checkCancellation} onCheckIntake={onCheckIntake} />
        )} />
      <div className="task-detail__sections">
        {shown.map((id) => (
          <Section key={id} id={`task-${id}`} level={level} title={sections[id]!.title} summary={sections[id]!.summary} open={isOpen(id)} onToggle={(open) => {
            toggles.set(task.id, { ...toggles.get(task.id), [id]: open });
            onToggled();
          }}>
            {sections[id]!.content}
          </Section>
        ))}
      </div>
    </>
  );
}

function DiffTotals({ diff }: { diff: string }): JSX.Element | null {
  const { t, format } = useI18n();
  const files = useMemo(() => parseUnifiedDiff(diff), [diff]);
  if (files.length === 0) return null;
  const additions = format.number(files.reduce((sum, file) => sum + file.additions, 0));
  const deletions = format.number(files.reduce((sum, file) => sum + file.deletions, 0));
  return <>{t("detail.diff.fileCount", { count: files.length })} {t("detail.diff.fileSummary", { additions, deletions })}</>;
}

function DiffSection({ state, onRetry }: { state: NonNullable<DiffRegion>; onRetry(): void }): JSX.Element {
  const { t } = useI18n();
  const { attempt, region } = state;
  // An attempt without a stored diff is a fact, not a failure.
  const missing = region.phase === "error" && region.error.errorClass === "not-found";
  return (
    <div className="custody">
      <p className="region-text">{t("detail.custody.fromAttempt", { number: attempt.number })}</p>
      {missing ? <p className="region-text">{t("detail.custody.unavailable")}</p> : (
        <RegionState region={region} loading={t("detail.custody.loading")} errorTitle={t("detail.custody.loadFailed")} onRetry={onRetry} errorActions={<Button onClick={onRetry}>{t("common.tryAgain")}</Button>}>
          {(diff) => <CustodyDiff diff={diff} />}
        </RegionState>
      )}
    </div>
  );
}

function CustodyDiff({ diff }: { diff: AttemptDiff }): JSX.Element {
  const { t } = useI18n();
  return (
    <>
      <div className="custody__facts mono">
        {diff.custody_reference && <span>{t("detail.custody.reference", { ref: diff.custody_reference })}</span>}
        {diff.branch && <span>{t("detail.custody.branch", { branch: diff.branch })}</span>}
        <span>{t("detail.custody.commit", { sha: diff.commit_sha })}</span>
        <span>{t("detail.custody.baseCommit", { sha: diff.base_commit })}</span>
      </div>
      {diff.truncated && <Notice tone="warning">{t("detail.custody.truncated")}</Notice>}
      {diff.stat && <ScrollRegion axis="x" label={t("detail.custody.title")}><pre className="custody__stat" dir="ltr" translate="no">{diff.stat}</pre></ScrollRegion>}
      {diff.diff && <DiffView diff={diff.diff} />}
    </>
  );
}
