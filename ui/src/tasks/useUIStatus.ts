import { useCallback, useEffect, useRef, useState } from "react";
import { getUIStatus } from "../api/controller";
import { asUIError } from "../ui/errors";
import type { HealthEvent } from "../ui/health";
import { POLL_INTERVAL_MS } from "./useTaskList";

// "unconfirmed" until the first answer. Only "writable" shows a control that
// changes anything.
export type ConsoleMode = "unconfirmed" | "readOnly" | "writable";

const REREAD_MS = 60_000;

interface StatusValue {
  mode: ConsoleMode;
  intakePaused: boolean;
  toolchains: string[];
  // Successful reads so far: tells whether an answer is newer than an event.
  reads: number;
}

export interface UIStatusState extends StatusValue {
  // Never rejects.
  refresh(): Promise<void>;
}

export function useUIStatus(onHealth: (event: HealthEvent) => void): UIStatusState {
  const [value, setValue] = useState<StatusValue>({ mode: "unconfirmed", intakePaused: false, toolchains: [], reads: 0 });
  const order = useRef(0);
  const applied = useRef(0);
  const lastRead = useRef<number | undefined>(undefined);
  const alive = useRef(false);

  const refresh = useCallback(async () => {
    const startedAt = ++order.current;
    try {
      const status = await getUIStatus();
      if (!alive.current || startedAt < applied.current) return;
      applied.current = startedAt;
      lastRead.current = Date.now();
      setValue((current) => ({
        // Fail closed: anything but an explicit false is read-only.
        mode: status.read_only === false ? "writable" : "readOnly",
        intakePaused: Boolean(status.intake_paused),
        toolchains: Array.isArray(status.toolchains) ? status.toolchains : [],
        reads: current.reads + 1,
      }));
      onHealth({ source: "status", type: "success", at: Date.now() });
    } catch (cause: unknown) {
      // The last known mode stays; without one the console stays read-only.
      if (alive.current && startedAt >= applied.current) onHealth({ source: "status", type: "failure", at: Date.now(), error: asUIError(cause, "error.controller.unavailable") });
    }
  }, [onHealth]);

  useEffect(() => {
    alive.current = true;
    void refresh();
    const timer = window.setInterval(() => {
      if (document.visibilityState === "hidden") return;
      // Every list tick until the first answer, then once a minute. The second
      // of tolerance is for timer drift.
      if (lastRead.current === undefined || Date.now() - lastRead.current >= REREAD_MS - 1_000) void refresh();
    }, POLL_INTERVAL_MS);
    const handleVisibility = () => { if (document.visibilityState !== "hidden") void refresh(); };
    document.addEventListener("visibilitychange", handleVisibility);
    return () => {
      alive.current = false;
      window.clearInterval(timer);
      document.removeEventListener("visibilitychange", handleVisibility);
    };
  }, [refresh]);

  return { ...value, refresh };
}
