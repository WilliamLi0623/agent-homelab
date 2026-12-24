import { useEffect, useRef, useState, type JSX } from "react";
import type { StreamStatus } from "../api/events";
import { useI18n } from "../i18n/context";
import type { MessageKey } from "../i18n/types";
import type { TaskEvent } from "../types";
import { Button } from "../ui/Button";
import { Freshness } from "../ui/Freshness";
import { Notice } from "../ui/Notice";
import { RegionState } from "../ui/RegionState";
import type { Region } from "../ui/region";
import { TimeText } from "../ui/TimeText";

const NEWEST = 10;

const streamStatusKey: Record<StreamStatus, MessageKey> = {
  connecting: "detail.stream.connecting",
  live: "detail.stream.live",
  reconnecting: "detail.stream.reconnecting",
  ended: "detail.stream.ended",
  failed: "detail.stream.failed",
};

// Shown beside the section heading, so it is visible while the section is closed.
export function StreamChip({ stream, sessionExpired }: { stream: StreamStatus; sessionExpired: boolean }): JSX.Element {
  const { t } = useI18n();
  if (sessionExpired) return <span className="conn-state conn-state--expired">{t("detail.stream.sessionExpired")}</span>;
  return <span className={`conn-state conn-state--${stream}`}>{t.message({ key: streamStatusKey[stream] })}</span>;
}

interface EventTimelineProps {
  region: Region<TaskEvent[]>;
  stream: StreamStatus;
  // The stream delivered an unreadable event; the history is read again.
  malformed: boolean;
  onReconnect(): void;
  onRetry(): void;
}

export function EventTimeline({ region, stream, malformed, onReconnect, onRetry }: EventTimelineProps): JSX.Element {
  const { t } = useI18n();
  return (
    <div className="timeline">
      {malformed && <Notice tone="warning">{t("error.events.malformed")}</Notice>}
      {stream === "failed" && <Button onClick={onReconnect}>{t("common.reconnect")}</Button>}
      <RegionState region={region} loading={t("common.loading")} errorTitle={t("detail.sectionFailed")} onRetry={onRetry} errorActions={<Button onClick={onRetry}>{t("common.tryAgain")}</Button>}
        isEmpty={(events) => events.length === 0} empty={t("detail.noEvents")}>
        {(events) => <EventList events={events} />}
      </RegionState>
      {region.phase === "ready" && region.failed && <Freshness at={region.loadedAt} failed />}
    </div>
  );
}

function EventList({ events }: { events: TaskEvent[] }): JSX.Element {
  const { t } = useI18n();
  const [all, setAll] = useState(false);
  const list = useRef<HTMLOListElement>(null);
  useEffect(() => { if (all) list.current?.querySelectorAll("li")[NEWEST]?.focus(); }, [all]);
  const newestFirst = events.slice().reverse();
  const hidden = all ? 0 : Math.max(0, events.length - NEWEST);
  return (
    <>
      <ol ref={list} className="timeline__list">
        {newestFirst.slice(0, events.length - hidden).map((event) => (
          <li key={event.id} className="timeline__event" tabIndex={-1}>
            <code className="code">{event.type}</code>
            <TimeText value={event.created_at} show="both" />
          </li>
        ))}
      </ol>
      {hidden > 0 && <Button variant="quiet" onClick={() => setAll(true)}>{t("detail.showEarlier", { count: hidden })}</Button>}
    </>
  );
}
