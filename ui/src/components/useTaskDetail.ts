import { useEffect, useReducer, useRef, useState } from "react";
import { cancelTask, cancellationIntentFor, continueTask, ControllerError, getAttemptDiff, getTask, getTaskAttempts, getTaskEvents, getTaskMessages, getUIStatus, retryTask, startTaskAttempt } from "../api/controller";
import { subscribeToTaskEvents, type StreamStatus } from "../api/events";
import type { TaskDetailProps } from "../contracts";
import type { AttemptDiff, Task, TaskAttempt, TaskEvent, TaskMessage } from "../types";
import { asUIError, errorCode, isUncertain, type UIErrorLike } from "../ui/errors";
import type { Region } from "../ui/region";
import { continuationIntentFor, isUnconfirmed, markAnswered, pendingContinuationFor, savePendingContinuation, settleDeliveredContinuation } from "./continuationStore";
import { TERMINAL_TASK_STATES } from "./labels";
import {
  clearCancelRecord, clearOpenRequest, formatCancellationNotice, readBack, READ_BACK_MS, readCancelRecord, readOpenRequest, settlesRequest, writeCancelRecord, writeOpenRequest,
  type ActionResult, type CancelRecord, type OpenRequest,
} from "./uncertainRequests";
import { latestOf } from "./verdict";

const EVENT_REFRESH_DEBOUNCE_MS = 300;
// A constant stream of events still refreshes this long after the first one.
const EVENT_REFRESH_LIMIT_MS = 2_000;
const REFRESH_RETRY_MS = 5_000;
const HIDDEN_CATCH_UP_MS = 15_000;
const finalTaskEvent = /^task\.(succeeded|failed|blocked|cancelled|legacy_closed)$/i;
const messageEvents = new Set(["task.message_received", "task.continuation_requested"]);
export const RETRYABLE_TASK_STATES: ReadonlySet<string> = new Set(["FAILED", "BLOCKED", "CANCELLED"]);

export interface TaskCore { task: Task; attempts: TaskAttempt[] }
// The custody diff of the newest COMPLETED attempt; absent without one.
export type DiffRegion = { attempt: TaskAttempt; region: Region<AttemptDiff> } | undefined;
export type BusyAction = "start" | "retry" | "cancel" | "continue";
// Counts the outcomes of this page, so a notice restored after a reload is
// shown without taking the focus. 0: restored only.
export interface Signals { open: number; cancel: number }

// The event that ended the task, unless a later retry made it active again.
function finalEventID(events: readonly TaskEvent[]): string | undefined {
  for (let i = events.length - 1; i >= 0 && events[i].type !== "task.retry_requested"; i--) {
    if (finalTaskEvent.test(events[i].type)) return events[i].id;
  }
  return undefined;
}

function mergeEvents(current: readonly TaskEvent[], added: readonly TaskEvent[]): TaskEvent[] {
  const known = new Set(current.map((item) => item.id));
  return [...current, ...added.filter((item) => !known.has(item.id) && known.add(item.id))];
}

function ready<T>(data: T): Region<T> {
  return { phase: "ready", data, loadedAt: Date.now() };
}

// A failure keeps data that is already shown and marks it as not current.
function failure<T>(current: Region<T>, error: UIErrorLike): Region<T> {
  return current.phase === "ready" ? { ...current, failed: error } : { phase: "error", error };
}

function refusal(error: UIErrorLike): ActionResult {
  const tone = error.errorClass === "intake-paused" || error.errorClass === "conflict" ? "warning" : "danger";
  return { tone, message: { key: error.messageKey }, code: errorCode(error), focus: true, field: error.errorClass === "too-large" };
}

type Props = Pick<TaskDetailProps, "taskID" | "listState" | "refreshToken" | "initialNotice" | "onTaskChanged" | "onAttemptsRead" | "onHealth" | "onModeChanged">;

// All data of one task. The caller mounts one instance per task id (a React
// key), so every reply belongs to the instance that asked for it; replies are
// ordered by a generation per region, and nothing is shown after unmount.
export function useTaskDetail(props: Props) {
  const { taskID, listState, refreshToken } = props;
  const handlers = useRef(props);
  handlers.current = props;

  const [core, setCore] = useState<Region<TaskCore>>({ phase: "loading" });
  const [messages, setMessages] = useState<Region<TaskMessage[]>>({ phase: "loading" });
  const [events, setEvents] = useState<Region<TaskEvent[]>>({ phase: "loading" });
  const [diff, setDiff] = useState<DiffRegion>();
  const [stream, setStream] = useState<StreamStatus>("connecting");
  const [sessionExpired, setSessionExpired] = useState(false);
  const [malformedEvent, setMalformedEvent] = useState(false);

  const mounted = useRef(true);
  // The newest applied values, for code that runs outside a render.
  const shownCore = useRef<TaskCore | undefined>(undefined);
  const eventList = useRef<TaskEvent[]>([]);
  const eventsLoaded = useRef(false);
  const generations = useRef({ core: { next: 0, shown: 0, failed: 0 }, messages: { next: 0, shown: 0 }, events: { next: 0, shown: 0 } });
  const coreError = useRef<UIErrorLike | undefined>(undefined);
  const inFlight = useRef({ core: 0, events: 0 });

  const refreshTimer = useRef<{ timer: ReturnType<typeof setTimeout>; catchUp: boolean; messages: boolean; deadline?: number } | undefined>(undefined);
  const eventsTimer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const readBackTimer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);

  // Set only while the stream is open or reconnecting.
  const subscription = useRef<{ close(): void } | undefined>(undefined);
  const streamFailed = useRef(false);
  // The final event for which an active-looking task was already read again.
  const recheckedFinalEventID = useRef<string | undefined>(undefined);
  // The stream was closed on a terminal task whose final event is not yet seen.
  const finalEventDue = useRef(false);
  const askedDiff = useRef<{ attemptID: string; taskState: string; failed: boolean } | undefined>(undefined);

  function next(region: "core" | "messages" | "events"): number {
    return ++generations.current[region].next;
  }
  // False for a reply that is older than what is shown, or for a panel that is
  // gone; true claims the region for this reply.
  function claim(region: "core" | "messages" | "events", generation: number): boolean {
    if (!mounted.current || generation <= generations.current[region].shown) return false;
    generations.current[region].shown = generation;
    return true;
  }

  // Sections report only what concerns the whole page: a lost sign-in.
  function reportSection(error: UIErrorLike) {
    if (!["access-session", "auth", "upstream-auth"].includes(error.errorClass)) return;
    handlers.current.onHealth?.({ source: "detail", at: Date.now(), type: "failure", error });
  }

  function showCore(value: TaskCore, failed?: UIErrorLike) {
    shownCore.current = value;
    setCore({ phase: "ready", data: value, loadedAt: Date.now(), failed });
    handlers.current.onTaskChanged(value.task);
  }

  async function readCore(catchingUp = false): Promise<void> {
    const generation = next("core");
    const startedAt = Date.now();
    inFlight.current.core += 1;
    let reply: TaskCore | undefined;
    let error: UIErrorLike | undefined;
    try {
      const [task, attempts] = await Promise.all([getTask(taskID), getTaskAttempts(taskID)]);
      if (task.id === taskID) reply = { task, attempts };
    } catch (cause: unknown) {
      error = asUIError(cause, "error.task.loadDetail");
    }
    inFlight.current.core -= 1;
    settleCore({ generation, startedAt, catchingUp, reply, error });
    // Also after a reply that was dropped: while this read was open, the check
    // that belongs to a newer one was put off.
    if (mounted.current) checkFinalEvent();
  }

  function settleCore({ generation, startedAt, catchingUp, reply, error }: { generation: number; startedAt: number; catchingUp: boolean; reply?: TaskCore; error?: UIErrorLike }) {
    if (error) {
      const order = generations.current.core;
      if (!mounted.current || generation <= order.shown) return;
      order.failed = Math.max(order.failed, generation);
      const reason = error;
      coreError.current = reason;
      setCore((current) => failure(current, reason));
      handlers.current.onHealth?.({ source: "detail", at: Date.now(), type: "failure", error });
      // Nothing else may ever update an active task (its stream can have ended,
      // or be silent behind the final event), a held request waits for this
      // read, the list may show that an ended task was started again, and a
      // first read has shown nothing yet. So the read is repeated until it
      // succeeds or the task does not exist. For an ended task this holds only
      // while the Controller cannot be reached: the page then reports an
      // outage, and only a successful read of the task ends that report.
      const state = shownCore.current?.task.state;
      const listed = handlers.current.listState;
      const settled = state !== undefined && TERMINAL_TASK_STATES.has(state) && (!listed || listed === state) && !readOpenRequest(taskID);
      if (error.errorClass === "not-found") clearTimeout(eventsTimer.current);
      else if ((!settled || error.errorClass === "unavailable") && !refreshTimer.current) scheduleRefresh({ catchUp: true, retry: true });
      return;
    }
    if (!reply || !claim("core", generation)) return;
    // A newer read failed meanwhile: this older reply is shown, but not as current.
    showCore(reply, generation < generations.current.core.failed ? coreError.current : undefined);
    handlers.current.onAttemptsRead?.(taskID, reply.attempts);
    handlers.current.onHealth?.({ source: "detail", at: Date.now(), type: "success" });
    settleRecords(reply, startedAt);
    followDiff(reply, catchingUp);
    followStream(reply.task);
  }

  async function readMessages(): Promise<void> {
    const generation = next("messages");
    try {
      const list = await getTaskMessages(taskID);
      if (claim("messages", generation)) setMessages(ready(list));
    } catch (cause: unknown) {
      if (!mounted.current || generation <= generations.current.messages.shown) return;
      const error = asUIError(cause, "error.controller.unavailable");
      setMessages((current) => failure(current, error));
      reportSection(error);
    }
  }

  function cursor(): string {
    for (let i = eventList.current.length - 1; i >= 0; i--) if (eventList.current[i].id) return eventList.current[i].id;
    return "";
  }

  function showEvents(list: TaskEvent[]) {
    eventList.current = list;
    setEvents(ready(list));
  }

  // The history is downloaded once; later reads continue after the last event.
  // `full` replaces the list, for a cursor the Controller does not accept.
  async function readEvents(full = !eventsLoaded.current): Promise<void> {
    const generation = next("events");
    const after = full ? "" : cursor();
    const knownBefore = eventList.current.length;
    inFlight.current.events += 1;
    try {
      const list = await getTaskEvents(taskID, after || undefined);
      if (claim("events", generation)) {
        // Events that the stream added while a full list was on its way stay.
        showEvents(after ? mergeEvents(eventList.current, list) : mergeEvents(list, eventList.current.slice(knownBefore)));
        eventsLoaded.current = true;
        setMalformedEvent(false);
        clearTimeout(eventsTimer.current);
        eventsTimer.current = undefined;
      }
    } catch (cause: unknown) {
      if (!mounted.current || generation <= generations.current.events.shown) return;
      const error = asUIError(cause, "error.controller.unavailable");
      if (after && error.status === 400) return void readEvents(true);
      setEvents((current) => failure(current, error));
      reportSection(error);
      // The stream of an active task waits for this list.
      const over = shownCore.current ? TERMINAL_TASK_STATES.has(shownCore.current.task.state) : coreError.current?.errorClass === "not-found";
      if (!eventsLoaded.current && !over && error.errorClass !== "not-found") {
        clearTimeout(eventsTimer.current);
        eventsTimer.current = setTimeout(() => { eventsTimer.current = undefined; void readEvents(); }, REFRESH_RETRY_MS);
      }
    } finally {
      inFlight.current.events -= 1;
      if (mounted.current) {
        if (shownCore.current) followStream(shownCore.current.task);
        checkFinalEvent();
      }
    }
  }

  // Everything that may have been missed. Replaces a refresh that is waiting.
  function catchUp() {
    if (!mounted.current) return;
    clearTimeout(refreshTimer.current?.timer);
    refreshTimer.current = undefined;
    void readCore(true);
    void readMessages();
    void readEvents();
  }

  function scheduleRefresh(want: { catchUp?: boolean; messages?: boolean; retry?: boolean }) {
    if (!mounted.current) return;
    const waiting = refreshTimer.current;
    clearTimeout(waiting?.timer);
    const now = Date.now();
    const deadline = want.retry ? undefined : waiting?.deadline ?? now + EVENT_REFRESH_LIMIT_MS;
    const due = deadline === undefined ? now + REFRESH_RETRY_MS : Math.min(now + EVENT_REFRESH_DEBOUNCE_MS, deadline);
    const plan = { catchUp: Boolean(want.catchUp || waiting?.catchUp), messages: Boolean(want.messages || waiting?.messages), deadline };
    refreshTimer.current = {
      ...plan,
      timer: setTimeout(() => {
        refreshTimer.current = undefined;
        if (plan.catchUp) return catchUp();
        void readCore();
        if (plan.messages) void readMessages();
      }, Math.max(0, due - now)),
    };
  }

  // The diff of the newest COMPLETED attempt, once per attempt id. A failed one
  // is asked for again by a catch-up or when the task state has changed.
  function followDiff({ task, attempts }: TaskCore, catchingUp: boolean) {
    const completed = latestOf(attempts.filter((item) => item.state === "COMPLETED"));
    const asked = askedDiff.current;
    if (!completed) {
      askedDiff.current = undefined;
      setDiff(undefined);
    } else if (asked?.attemptID !== completed.id || (asked.failed && (catchingUp || asked.taskState !== task.state))) {
      readDiff(completed, task.state);
    }
  }

  function readDiff(attempt: TaskAttempt, taskState: string) {
    const request = { attemptID: attempt.id, taskState, failed: false };
    // A repeated read keeps the message and its button until it has an answer.
    if (askedDiff.current?.attemptID !== attempt.id) setDiff({ attempt, region: { phase: "loading" } });
    askedDiff.current = request;
    getAttemptDiff(taskID, attempt.id).then(
      (data) => {
        if (mounted.current && askedDiff.current === request) setDiff({ attempt, region: ready(data) });
      },
      (cause: unknown) => {
        if (!mounted.current || askedDiff.current !== request) return;
        request.failed = true;
        const error = asUIError(cause, "error.controller.unavailable");
        setDiff({ attempt, region: { phase: "error", error } });
        reportSection(error);
      },
    );
  }

  // Opens the stream of an active task after the last known event, and closes
  // it when a read shows that the task has ended. An event alone never closes
  // it: a retried task's history holds the final events of earlier attempts.
  function followStream(task: Task) {
    if (TERMINAL_TASK_STATES.has(task.state)) {
      if (subscription.current) finalEventDue.current = true;
      subscription.current?.close();
      subscription.current = undefined;
      setStream("ended");
      setSessionExpired(false);
    } else if (eventsLoaded.current && !streamFailed.current && !subscription.current) {
      openStream();
    }
  }

  // The reads are not one snapshot. An active task whose list holds its final
  // event was read too early, and the stream stays silent behind that event, so
  // the task is read again, once per final event. The opposite case: the list
  // of an ended task lacks the final event and is read once more.
  function checkFinalEvent() {
    const task = shownCore.current?.task;
    if (!task || !eventsLoaded.current || inFlight.current.events > 0 || inFlight.current.core > 0) return;
    const finalID = finalEventID(eventList.current);
    if (TERMINAL_TASK_STATES.has(task.state)) {
      if (finalEventDue.current && !finalID) scheduleRefresh({ catchUp: true });
      finalEventDue.current = false;
    } else if (finalID && finalID !== recheckedFinalEventID.current) {
      recheckedFinalEventID.current = finalID;
      scheduleRefresh({ catchUp: true });
    }
  }

  function openStream() {
    let reconnectStreak = 0;
    subscription.current = subscribeToTaskEvents(taskID, {
      onEvent(event) {
        if (!mounted.current || eventList.current.some((item) => item.id === event.id)) return;
        showEvents([...eventList.current, event]);
        scheduleRefresh({ messages: messageEvents.has(event.type) });
      },
      onStatus(status) {
        if (!mounted.current) return;
        setStream(status);
        if (status === "failed") {
          // Stays closed until a confirmed start or retry, or Reconnect.
          subscription.current = undefined;
          streamFailed.current = true;
        } else if (status === "live" || status === "ended") {
          reconnectStreak = 0;
          setSessionExpired(false);
          if (status === "ended") {
            // Confirm the end: a read that shows an active task resubscribes.
            subscription.current = undefined;
            scheduleRefresh({ catchUp: true });
          }
        } else if (status === "reconnecting" && ++reconnectStreak >= 3) {
          getUIStatus().then(
            () => handlers.current.onHealth?.({ source: "status", at: Date.now(), type: "success" }),
            (cause: unknown) => {
              if (!mounted.current) return;
              const error = asUIError(cause, "error.controller.unavailable");
              if (subscription.current && error.errorClass === "access-session") setSessionExpired(true);
              handlers.current.onHealth?.({ source: "status", at: Date.now(), type: "failure", error });
            },
          );
        }
      },
      onError() {
        if (!mounted.current) return;
        // The event is lost to the stream but not to the history.
        setMalformedEvent(true);
        scheduleRefresh({ catchUp: true });
      },
    }, undefined, cursor());
  }

  function reconnect() {
    streamFailed.current = false;
    if (shownCore.current) followStream(shownCore.current.task);
    catchUp();
  }

  useEffect(() => {
    mounted.current = true;
    streamFailed.current = false;
    catchUp();
    let hiddenAt: number | undefined;
    function onVisibility() {
      if (document.visibilityState === "hidden") {
        hiddenAt ??= Date.now();
        return;
      }
      if (hiddenAt !== undefined && Date.now() - hiddenAt > HIDDEN_CATCH_UP_MS) catchUp();
      hiddenAt = undefined;
    }
    document.addEventListener("visibilitychange", onVisibility);
    return () => {
      mounted.current = false;
      document.removeEventListener("visibilitychange", onVisibility);
      clearTimeout(refreshTimer.current?.timer);
      refreshTimer.current = undefined;
      clearTimeout(eventsTimer.current);
      clearTimeout(readBackTimer.current);
      subscription.current?.close();
      subscription.current = undefined;
    };
  }, [taskID]);

  const lastToken = useRef(refreshToken);
  useEffect(() => {
    if (lastToken.current === refreshToken) return;
    lastToken.current = refreshToken;
    catchUp();
  }, [refreshToken]);

  // The list saw another state than this view: read once per such state.
  const shownState = core.phase === "ready" ? core.data.task.state : undefined;
  const comparedListState = useRef<string | undefined>(undefined);
  useEffect(() => {
    if (!listState || !shownState) return;
    if (listState === shownState) {
      comparedListState.current = undefined;
    } else if (comparedListState.current !== listState) {
      comparedListState.current = listState;
      catchUp();
    }
  }, [listState, shownState]);

  // --- Actions. Each sends one request for the task and attempt on screen. ---

  const busyAction = useRef<BusyAction | undefined>(undefined);
  const [busy, setBusy] = useState<BusyAction>();
  const [result, setResult] = useState<ActionResult | undefined>(() => props.initialNotice && { tone: "success", message: props.initialNotice });
  const [continuationResult, setContinuationResult] = useState<ActionResult>();
  const [open, setOpen] = useState<OpenRequest>();
  const [cancellation, setCancellation] = useState<CancelRecord>();
  const [signals, setSignals] = useState<Signals>({ open: 0, cancel: 0 });
  const signal = (name: keyof Signals) => setSignals((current) => ({ ...current, [name]: current[name] + 1 }));

  function begin(action: BusyAction): boolean {
    if (busyAction.current || !shownCore.current) return false;
    busyAction.current = action;
    setBusy(action);
    return true;
  }
  function finish() {
    busyAction.current = undefined;
    setBusy(undefined);
  }

  // The task a confirmed mutation returned. Reads that were already on their
  // way are older than it and are dropped.
  function showMutation(task: Task, attempt?: TaskAttempt) {
    const generation = next("core");
    if (!claim("core", generation)) return;
    const attempts = shownCore.current?.attempts ?? [];
    showCore({ task, attempts: attempt ? [...attempts.filter((item) => item.id !== attempt.id), attempt] : attempts });
    followStream(task);
  }

  function refused(error: UIErrorLike): ActionResult {
    if (error.errorClass === "intake-paused" || error.errorClass === "read-only") handlers.current.onModeChanged?.();
    if (error.errorClass === "conflict") catchUp();
    return refusal(error);
  }

  function waitForReadBack(request: OpenRequest) {
    clearTimeout(readBackTimer.current);
    const wait = request.failedAt + READ_BACK_MS - Date.now();
    if (wait > 0) readBackTimer.current = setTimeout(() => void readCore(), wait);
  }

  // Every read of the task also settles what is still open: a lost retry or
  // start, and a cancellation without a final answer. The stored records are
  // read again because an earlier panel of this task may have settled them.
  function settleRecords({ task, attempts }: TaskCore, startedAt: number) {
    if (busyAction.current) return;
    const ended = TERMINAL_TASK_STATES.has(task.state);
    const request = readOpenRequest(taskID);
    const answer = request && readBack(request, attempts, startedAt, RETRYABLE_TASK_STATES.has(task.state) || (!ended && attempts.length === 0));
    if (request && answer?.kind === "wait") {
      setOpen(request);
      waitForReadBack(request);
    } else {
      if (request) clearOpenRequest(taskID);
      setOpen(undefined);
      if (answer?.kind === "found") setResult({ tone: "info", message: { key: "detail.request.lostFound", params: { number: answer.number } } });
      if (answer?.kind === "absent") setResult({ tone: "warning", message: { key: "detail.request.lostAbsent", params: { time: Date.now() } } });
    }
    const record = readCancelRecord(taskID);
    if (record && ended) {
      clearCancelRecord(taskID);
      setCancellation(undefined);
      if (task.state !== "CANCELLED") setResult({ tone: "info", message: { key: "detail.cancel.endedOtherwise", params: { state: task.state } }, code: record.attemptID });
    } else {
      setCancellation(record);
    }
  }

  // These two requests carry no idempotency key. The hold is stored before the
  // request leaves, so neither a lost reply nor a reload allows a second one
  // before the attempts were read back.
  async function requestAttempt(kind: OpenRequest["kind"]) {
    if (readOpenRequest(taskID) || !begin(kind)) return;
    const request: OpenRequest = { kind, knownAttemptIDs: shownCore.current!.attempts.map((item) => item.id), failedAt: Date.now() };
    writeOpenRequest(taskID, request);
    setResult(undefined);
    try {
      const reply = await (kind === "retry" ? retryTask(taskID) : startTaskAttempt(taskID));
      if (reply.task?.id !== taskID) throw new ControllerError(502, "error.controller.unavailable");
      clearOpenRequest(taskID);
      finish();
      if (!mounted.current) return;
      setResult({ tone: "info", message: kind === "retry" ? { key: "detail.retryCreated" } : { key: "detail.attemptCreated", params: { number: reply.attempt.number } } });
      streamFailed.current = false;
      showMutation(reply.task, reply.attempt);
      catchUp();
    } catch (cause: unknown) {
      finish();
      const error = asUIError(cause, "error.controller.unavailable");
      if (!isUncertain(error)) {
        clearOpenRequest(taskID);
        if (mounted.current) setResult(refused(error));
        return;
      }
      const lost = { ...request, failedAt: Date.now() };
      writeOpenRequest(taskID, lost);
      if (!mounted.current) return;
      setOpen(lost);
      signal("open");
      waitForReadBack(lost);
      catchUp();
    }
  }

  async function sendCancellation(record: CancelRecord, checking: boolean) {
    if (!begin("cancel")) return;
    const intent = cancellationIntentFor(taskID, record.attemptID);
    writeCancelRecord(taskID, record);
    setResult(undefined);
    try {
      const reply = await cancelTask(intent.taskID, intent.expectedAttemptID, intent.idempotencyKey);
      if (reply.pending) writeCancelRecord(taskID, { ...record, state: "pending" });
      else clearCancelRecord(taskID);
      finish();
      if (!mounted.current) return;
      setCancellation(readCancelRecord(taskID));
      if (reply.pending) {
        signal("cancel");
      } else {
        const { cancellation: settled } = reply;
        setResult({ tone: settled.cleanup_state === "DONE" ? "success" : "warning", message: formatCancellationNotice(settled, false, shownCore.current?.attempts), code: settled.attempt_id });
      }
      showMutation(reply.task);
      catchUp();
    } catch (cause: unknown) {
      finish();
      const error = asUIError(cause, "error.controller.unavailable");
      const settled = settlesRequest(error, checking);
      if (settled) clearCancelRecord(taskID);
      if (!mounted.current) return;
      setCancellation(readCancelRecord(taskID));
      if (!isUncertain(error)) return setResult(refused(error));
      signal("cancel");
      catchUp();
    }
  }

  function cancel(attemptID?: string) {
    const attempt = shownCore.current?.attempts.find((item) => item.id === attemptID);
    void sendCancellation({ attemptID, attemptNumber: attempt?.number, state: "sent", at: Date.now() }, false);
  }

  function checkCancellation() {
    const record = readCancelRecord(taskID);
    if (record) void sendCancellation(record, true);
    else setCancellation(undefined);
  }

  // The store is the only copy of the draft and its unconfirmed request, so a
  // reply that arrives after the task was left still settles them.
  const [, redraw] = useReducer((count: number) => count + 1, 0);
  const pending = pendingContinuationFor(taskID);
  const checking = isUnconfirmed(pending?.intent);
  const draft = checking ? pending!.intent!.body : pending?.draft ?? "";

  function setDraft(text: string) {
    savePendingContinuation(taskID, { draft: text });
    redraw();
  }

  async function sendContinuation() {
    const attempt = latestOf(shownCore.current?.attempts ?? []);
    const entry = pendingContinuationFor(taskID);
    const held = isUnconfirmed(entry?.intent) ? entry?.intent : undefined;
    const body = entry?.draft.trim() ?? "";
    if (!held && (!attempt || !body)) return;
    if (!begin("continue")) return;
    const intent = held ?? continuationIntentFor(entry?.intent, taskID, attempt!.id, body);
    savePendingContinuation(taskID, { intent });
    setContinuationResult(undefined);
    const number = shownCore.current?.attempts.find((item) => item.id === intent.attemptID)?.number ?? intent.attemptID;
    const rejected: ActionResult = { tone: "danger", message: { key: "detail.continuation.rejected" }, focus: true };
    const unknown: ActionResult = { tone: "unknown", message: { key: "detail.continuationUnknown" }, focus: true };
    let outcome: ActionResult;
    let readAgain = true;
    try {
      const { state } = await continueTask(intent.taskID, intent.attemptID, intent.body, intent.key);
      if (state === "DELIVERED") {
        settleDeliveredContinuation(taskID, intent);
        outcome = { tone: "success", message: { key: "detail.continuation.delivered", params: { number } } };
      } else if (state === "PENDING") {
        outcome = { tone: "pending", message: { key: "detail.continuation.pending" } };
      } else if (state === "REJECTED") {
        outcome = rejected;
      } else if (state === "UNKNOWN") {
        outcome = unknown;
      } else {
        outcome = { tone: "pending", message: { key: "detail.continuationState", params: { state: String(state) } } };
      }
      if (["DELIVERED", "PENDING", "REJECTED"].includes(state)) markAnswered(intent);
    } catch (cause: unknown) {
      const error = asUIError(cause, "error.task.continuationFailed");
      if (settlesRequest(error, held !== undefined)) markAnswered(intent);
      if (isUncertain(error)) outcome = { ...unknown, code: errorCode(error) };
      else if (error.errorClass === "conflict") outcome = { ...rejected, code: errorCode(error) };
      else {
        readAgain = false;
        outcome = mounted.current ? refused(error) : refusal(error);
      }
    }
    finish();
    if (!mounted.current) return;
    setContinuationResult(outcome);
    if (readAgain) catchUp();
  }

  return {
    core, messages, events, diff, stream, sessionExpired, malformedEvent,
    reload: catchUp,
    reloadMessages: () => void readMessages(),
    reloadEvents: () => void readEvents(),
    reloadDiff: () => { if (diff && shownCore.current) readDiff(diff.attempt, shownCore.current.task.state); },
    reconnect,
    busy, result, open, cancellation, signals,
    start: () => void requestAttempt("start"),
    retry: () => void requestAttempt("retry"),
    cancel, checkCancellation,
    continuation: { draft, checking, result: continuationResult, setDraft, send: () => void sendContinuation() },
  };
}
