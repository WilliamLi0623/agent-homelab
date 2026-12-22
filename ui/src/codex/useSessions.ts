import { useCallback, useEffect, useReducer, useRef, useState } from "react";
import { asUIError } from "../ui/errors";
import { INITIAL_HEALTH, pageHealth, reduceHealth, type HealthSource, type PageHealth } from "../ui/health";
import type { Region } from "../ui/region";
import { useNow } from "../ui/useNow";
import { getRoutingStatus, listSessions } from "./api";
import type { RoutingStatus, SessionSummary } from "./types";

const REFRESH_MS = 30_000;

function useRead<T>(source: HealthSource, read: () => Promise<T>, onHealth: (event: Parameters<typeof reduceHealth>[1]) => void) {
  const [region, setRegion] = useState<Region<T>>({ phase: "loading" });
  const latest = useRef(0);
  const alive = useRef(true);
  useEffect(() => {
    alive.current = true;
    return () => { alive.current = false; };
  }, []);
  const refresh = useCallback(async () => {
    const turn = ++latest.current;
    // A slower, older reply must not replace a newer one.
    const current = () => alive.current && latest.current === turn;
    try {
      const data = await read();
      if (!current()) return;
      const at = Date.now();
      setRegion({ phase: "ready", data, loadedAt: at });
      onHealth({ source, at, type: "success" });
    } catch (cause: unknown) {
      if (!current()) return;
      const error = asUIError(cause, "error.session.generic");
      setRegion((present) => present.phase === "ready" ? { ...present, failed: error } : { phase: "error", error });
      onHealth({ source, at: Date.now(), type: "failure", error });
    }
  }, [onHealth, read, source]);
  // Also makes a read that is under way stale: it does not know this change.
  const change = useCallback((update: (data: T | undefined) => T) => {
    latest.current++;
    setRegion((present) => present.phase === "ready" ? { ...present, data: update(present.data) } : { phase: "ready", data: update(undefined), loadedAt: Date.now() });
  }, []);
  return { region, refresh, change };
}

// The session list and the route status: two independent reads, so a missing
// quota reading never hides the sessions.
export function useSessions(): {
  sessions: Region<SessionSummary[]>;
  status: Region<RoutingStatus>;
  health: PageHealth;
  refresh(): void;
  refreshList(): Promise<void>;
  add(session: SessionSummary): void;
} {
  const [health, report] = useReducer(reduceHealth, INITIAL_HEALTH);
  const list = useRead("list", listSessions, report);
  const status = useRead("status", getRoutingStatus, report);
  const now = useNow();
  const { refresh: refreshList, change } = list;
  const { refresh: refreshStatus } = status;

  const refresh = useCallback(() => {
    void refreshStatus();
    void refreshList();
  }, [refreshList, refreshStatus]);

  useEffect(() => {
    refresh();
    const whenVisible = () => { if (document.visibilityState !== "hidden") refresh(); };
    const timer = window.setInterval(whenVisible, REFRESH_MS);
    document.addEventListener("visibilitychange", whenVisible);
    return () => {
      window.clearInterval(timer);
      document.removeEventListener("visibilitychange", whenVisible);
    };
  }, [refresh]);

  const add = useCallback((session: SessionSummary) => {
    change((sessions = []) => [session, ...sessions.filter(({ id }) => id !== session.id)]);
  }, [change]);

  return { sessions: list.region, status: status.region, health: pageHealth(health, Math.max(now, Date.now())), refresh, refreshList, add };
}
