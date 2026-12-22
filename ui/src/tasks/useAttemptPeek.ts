import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { getTaskAttempts } from "../api/controller";
import type { Task, TaskAttempt } from "../types";
import { asUIError } from "../ui/errors";
import { toPeek, type AttemptPeek } from "./triage";

// The task list has neither attempt states nor failure codes, so the rows that
// may need the operator are read one by one, within fixed limits. A failure
// here is silent: it only means that a row says less.
const PER_KIND = 12;
const PARALLEL = 2;
const SETTLE_MS = 600;
const REREAD_MS = 60_000;

interface Entry {
  // The task state the peek belongs to. Undefined until the row that came with
  // it is rendered (see learn).
  state?: string;
  peek: AttemptPeek;
  at: number;
}

export interface AttemptPeeks {
  peeks: ReadonlyMap<string, AttemptPeek>;
  // Running tasks whose attempts were read, out of all running tasks.
  checked: { done: number; total: number };
  // The attempts the open task view has read.
  learn(taskID: string, attempts: TaskAttempt[]): void;
}

const fits = (entry: Entry | undefined, task: Task): entry is Entry => entry !== undefined && (entry.state === undefined || entry.state === task.state);
const endsCycle = (errorClass: string) => ["unavailable", "auth", "access-session", "upstream-auth"].includes(errorClass);

export function useAttemptPeek({ tasks, enabled, skipID }: { tasks: Task[]; enabled: boolean; skipID?: string }): AttemptPeeks {
  const [entries, setEntries] = useState<ReadonlyMap<string, Entry>>(() => new Map());
  const latest = useRef({ tasks, enabled, skipID, entries });
  useLayoutEffect(() => { latest.current = { tasks, enabled, skipID, entries }; });
  const queue = useRef<string[]>([]);
  const inFlight = useRef(new Set<string>());
  // Tasks that answered with a definite error, for example 404.
  const refused = useRef(new Map<string, number>());
  const timer = useRef<number | undefined>(undefined);
  const alive = useRef(false);

  const pump = useCallback(() => {
    async function read(task: Task) {
      const startedAt = Date.now();
      inFlight.current.add(task.id);
      try {
        const peek = toPeek(await getTaskAttempts(task.id));
        if (alive.current) setEntries((current) => {
          const known = current.get(task.id);
          return known && known.at >= startedAt ? current : new Map(current).set(task.id, { state: task.state, peek, at: startedAt });
        });
      } catch (cause: unknown) {
        if (endsCycle(asUIError(cause, "error.controller.unavailable").errorClass)) queue.current = [];
        else refused.current.set(task.id, startedAt);
      } finally {
        inFlight.current.delete(task.id);
        if (alive.current) pump();
      }
    }
    while (inFlight.current.size < PARALLEL) {
      const now = latest.current;
      if (!now.enabled || document.visibilityState === "hidden") queue.current = [];
      const id = queue.current.shift();
      if (id === undefined) return;
      const task = now.tasks.find((item) => item.id === id);
      if (task && id !== now.skipID && !inFlight.current.has(id)) void read(task);
    }
  }, []);

  useEffect(() => {
    // A pending start reads the latest list, so a busy list cannot put it off.
    if (!enabled || tasks.length === 0 || timer.current !== undefined) return;
    timer.current = window.setTimeout(() => {
      timer.current = undefined;
      const now = Date.now();
      const { tasks: rows, entries: known } = latest.current;
      const recentlyRefused = (task: Task) => now - (refused.current.get(task.id) ?? -Infinity) < REREAD_MS;
      const stopped = rows.filter((task) => task.state === "FAILED" || task.state === "BLOCKED").slice(0, PER_KIND).filter((task) => !fits(known.get(task.id), task));
      const running = rows.filter((task) => task.state === "RUNNING").slice(0, PER_KIND).filter((task) => {
        const entry = known.get(task.id);
        return !fits(entry, task) || now - entry.at >= REREAD_MS;
      });
      queue.current = [...stopped, ...running].filter((task) => !recentlyRefused(task)).map((task) => task.id);
      pump();
    }, SETTLE_MS);
  }, [tasks, enabled, skipID, pump]);

  useEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
      queue.current = [];
      window.clearTimeout(timer.current);
      timer.current = undefined;
    };
  }, []);

  // A learned peek belongs to the row that was reported with it. That row is
  // in `tasks` now, and a later state change must drop the peek.
  useEffect(() => {
    const unbound = tasks.filter((task) => entries.has(task.id) && entries.get(task.id)!.state === undefined);
    if (unbound.length === 0) return;
    setEntries((current) => {
      const next = new Map(current);
      for (const task of unbound) {
        const entry = next.get(task.id);
        if (entry && entry.state === undefined) next.set(task.id, { ...entry, state: task.state });
      }
      return next;
    });
  }, [tasks, entries]);

  const learn = useCallback((taskID: string, attempts: TaskAttempt[]) => {
    const peek = toPeek(attempts);
    setEntries((current) => new Map(current).set(taskID, { peek, at: Date.now() }));
  }, []);

  return useMemo(() => {
    const peeks = new Map<string, AttemptPeek>();
    for (const task of tasks) {
      const entry = entries.get(task.id);
      if (fits(entry, task)) peeks.set(task.id, entry.peek);
    }
    const running = tasks.filter((task) => task.state === "RUNNING");
    return { peeks, checked: { done: running.filter((task) => peeks.has(task.id)).length, total: running.length }, learn };
  }, [tasks, entries, learn]);
}
