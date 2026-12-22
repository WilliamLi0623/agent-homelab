import { useEffect, useState } from "react";

const TICK_MS = 30_000;
const listeners = new Set<() => void>();
let timer: ReturnType<typeof setInterval> | undefined;

function tick() {
  for (const listener of [...listeners]) listener();
}

// One timer for every relative time on the page. It stops while the page is
// hidden and ticks at once when the page is shown again.
function schedule() {
  clearInterval(timer);
  timer = undefined;
  if (listeners.size > 0 && document.visibilityState !== "hidden") timer = setInterval(tick, TICK_MS);
}

function onVisibility() {
  schedule();
  if (document.visibilityState !== "hidden") tick();
}

function subscribe(listener: () => void): () => void {
  if (listeners.size === 0) document.addEventListener("visibilitychange", onVisibility);
  listeners.add(listener);
  if (listeners.size === 1) schedule();
  return () => {
    listeners.delete(listener);
    if (listeners.size > 0) return;
    document.removeEventListener("visibilitychange", onVisibility);
    schedule();
  };
}

// The time of the last tick. `stepMs` makes a component re-render less often
// than the shared 30 s timer; it cannot make it more often.
export function useNow(stepMs: number = TICK_MS): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    return subscribe(() => setNow((current) => {
      const next = Date.now();
      // Half a tick of tolerance for timer drift; a clock set back also counts.
      return next < current || next - current >= stepMs - TICK_MS / 2 ? next : current;
    }));
  }, [stepMs]);
  return now;
}
