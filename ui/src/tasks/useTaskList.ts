import { useCallback, useEffect, useRef, useState } from "react";
import { listTasks } from "../api/controller";
import type { Task } from "../types";
import { asUIError } from "../ui/errors";
import type { HealthEvent } from "../ui/health";
import type { Region } from "../ui/region";

export const POLL_INTERVAL_MS = 15_000;

interface Reported { task: Task; at: number; created: boolean }

export interface TaskListState {
  // Newest first.
  region: Region<Task[]>;
  // Tasks whose state changed since this page was opened.
  changedIDs: ReadonlySet<string>;
  // Never rejects: the result is in `region`.
  refresh(): Promise<void>;
  // A row as the task view just read it. `created` also adds a row that the
  // list does not have yet.
  upsert(task: Task, created?: boolean): void;
}

export function useTaskList(onHealth: (event: HealthEvent) => void): TaskListState {
  const [region, setRegion] = useState<Region<Task[]>>({ phase: "loading" });
  const [changedIDs, setChangedIDs] = useState<ReadonlySet<string>>(() => new Set());
  // Polls and reports are ordered by a counter, not by the clock.
  const order = useRef(0);
  const appliedPoll = useRef(0);
  const reported = useRef(new Map<string, Reported>());
  const rows = useRef<Task[] | undefined>(undefined);
  const alive = useRef(false);

  const show = useCallback((next: Task[]) => {
    const before = new Map(rows.current?.map((task) => [task.id, task.state]));
    const changed = next.filter((task) => before.has(task.id) && before.get(task.id) !== task.state).map((task) => task.id);
    rows.current = next;
    if (changed.length) setChangedIDs((current) => new Set([...current, ...changed]));
  }, []);

  const refresh = useCallback(async () => {
    const startedAt = ++order.current;
    try {
      const polled = ((await listTasks()) ?? []).slice().reverse();
      // A slower, older poll must not replace a newer one.
      if (!alive.current || startedAt < appliedPoll.current) return;
      appliedPoll.current = startedAt;
      // What the task view reported after this poll started is newer than it.
      for (const [id, entry] of reported.current) if (entry.at < startedAt) reported.current.delete(id);
      const known = new Set(polled.map((task) => task.id));
      const missing = [...reported.current.values()].filter((entry) => entry.created && !known.has(entry.task.id)).map((entry) => entry.task).reverse();
      const next = [...missing, ...polled.map((task) => reported.current.get(task.id)?.task ?? task)];
      show(next);
      const at = Date.now();
      setRegion({ phase: "ready", data: next, loadedAt: at });
      onHealth({ source: "list", type: "success", at });
    } catch (cause: unknown) {
      if (!alive.current || startedAt < appliedPoll.current) return;
      const error = asUIError(cause, "error.controller.unavailable");
      setRegion((current) => (current.phase === "ready" ? { ...current, failed: error } : { phase: "error", error }));
      onHealth({ source: "list", type: "failure", at: Date.now(), error });
    }
  }, [onHealth, show]);

  const upsert = useCallback((task: Task, created = false) => {
    const entry: Reported = { task, at: ++order.current, created: created || reported.current.get(task.id)?.created === true };
    reported.current.set(task.id, entry);
    const current = rows.current;
    if (!current) return;
    const row = current.find((item) => item.id === task.id);
    if (row ? JSON.stringify(row) === JSON.stringify(task) : !entry.created) return;
    const next = row ? current.map((item) => (item.id === task.id ? task : item)) : [task, ...current];
    show(next);
    setRegion((shown) => (shown.phase === "ready" ? { ...shown, data: next } : shown));
  }, [show]);

  useEffect(() => {
    alive.current = true;
    void refresh();
    const poll = () => { if (document.visibilityState !== "hidden") void refresh(); };
    const timer = window.setInterval(poll, POLL_INTERVAL_MS);
    document.addEventListener("visibilitychange", poll);
    return () => {
      alive.current = false;
      window.clearInterval(timer);
      document.removeEventListener("visibilitychange", poll);
    };
  }, [refresh]);

  return { region, changedIDs, refresh, upsert };
}
