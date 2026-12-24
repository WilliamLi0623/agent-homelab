import type { JSX } from "react";
import { useI18n, type I18n } from "../i18n/context";
import { useNow } from "./useNow";

const SKEW_MS = 60_000;

// A server clock slightly ahead of this one must not read as "in 3 seconds".
export function relativeText(format: I18n["format"], at: number, now: number): string {
  return format.relativeTime(new Date(at), at > now && at - now < SKEW_MS ? at : now);
}

// The value of {time} in messages: the time of day, with the date only when it
// is not today.
export function momentText(format: I18n["format"], at: number, now: number = Date.now()): string {
  const sameDay = new Date(at).toDateString() === new Date(now).toDateString();
  return format.dateTime(new Date(at), sameDay ? { timeStyle: "medium" } : { dateStyle: "medium", timeStyle: "short" });
}

export function TimeText({ value, show = "relative" }: { value: string | number; show?: "relative" | "absolute" | "both" }): JSX.Element {
  const { format } = useI18n();
  const now = useNow();
  const at = new Date(value).getTime();
  // An unparsable timestamp from the server is shown as received.
  if (Number.isNaN(at)) return <span>{String(value)}</span>;
  const absolute = format.dateTime(new Date(at));
  const relative = relativeText(format, at, now);
  return (
    <time dateTime={new Date(at).toISOString()}>
      {show === "absolute" ? absolute : show === "relative" ? relative : `${absolute} · ${relative}`}
    </time>
  );
}
