import { useEffect, useRef, useState, type ReactNode } from "react";
import { useI18n } from "../i18n/context";
import type { MessageKey } from "../i18n/types";
import { Button } from "../ui/Button";
import { CodeText } from "../ui/CodeText";
import { CopyButton } from "../ui/CopyButton";
import { Icon } from "../ui/Icon";
import { Notice, type NoticeTone } from "../ui/Notice";
import { ScrollRegion } from "../ui/ScrollRegion";
import { Section } from "../ui/Section";
import type { SessionFeed } from "./sessionReducer";
import type { SessionSummary, TurnState } from "./types";

const connections: Readonly<Record<SessionFeed["connection"], { key: MessageKey; tone: NoticeTone }>> = {
  idle: { key: "session.connection.connecting", tone: "pending" },
  connecting: { key: "session.connection.connecting", tone: "pending" },
  connected: { key: "session.connection.connected", tone: "success" },
  reconnecting: { key: "session.connection.reconnecting", tone: "warning" },
  disconnected: { key: "session.connection.disconnected", tone: "warning" },
};

interface SessionHeaderProps {
  session: SessionSummary;
  connection: SessionFeed["connection"];
  retryAt?: number;
  turn: TurnState;
  gone: boolean;
  onInterrupt(): Promise<void>;
  onReconnect(): void;
  // Only where the list is not beside the conversation.
  onBack?(): void;
  details: ReactNode;
}

// The next try is seconds away, so this one line counts by itself. It is not
// live, and it runs only while the session is disconnected.
function Disconnected({ retryAt, onReconnect }: { retryAt?: number; onReconnect(): void }) {
  const { t, format } = useI18n();
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), 1_000);
    return () => clearInterval(timer);
  }, []);
  const next = Math.max(retryAt ?? now, now);
  return (
    <Notice tone="warning" actions={<Button onClick={onReconnect}>{t("common.reconnect")}</Button>}>
      {t("session.connection.disconnectedCopy", { relative: format.relativeTime(new Date(next), now) })}
    </Notice>
  );
}

function Interrupt({ turn, onInterrupt }: { turn: Extract<TurnState, { turnID: string }>; onInterrupt(): Promise<void> }) {
  const { t } = useI18n();
  const [busy, setBusy] = useState(false);
  const mounted = useRef(true);
  useEffect(() => {
    mounted.current = true;
    return () => { mounted.current = false; };
  }, []);
  async function press() {
    setBusy(true);
    await onInterrupt();
    if (mounted.current) setBusy(false);
  }
  return (
    <>
      <Button variant="danger" busy={busy} onClick={() => void press()}>{t("session.interrupt")}</Button>
      <span className="session-header__interrupt" role="status">
        {turn.interrupt === "requested" && t("session.interrupt.requested")}
        {turn.interrupt === "unconfirmed" && t("session.interrupt.unconfirmed")}
      </span>
    </>
  );
}

export function SessionHeader({ session, connection, retryAt, turn, gone, onInterrupt, onReconnect, onBack, details }: SessionHeaderProps) {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  const id = useRef<HTMLElement>(null);
  const { key, tone } = connections[connection];
  // Beside the back button on a narrow page, at the end of the bar otherwise.
  const interrupt = (turn.kind === "active" || turn.kind === "recovered") && <Interrupt key={turn.turnID} turn={turn} onInterrupt={onInterrupt} />;
  return (
    <header className="conversation-heading">
      <div className="session-header__bar">
        {onBack && <Button variant="quiet" onClick={onBack}><Icon name="back" />{t("session.back")}</Button>}
        {onBack && interrupt}
        <p className="eyebrow">{session.model} · {session.effort}</p>
        {!gone && <span className="chip" data-tone={tone}>{t.message({ key })}</span>}
        {!onBack && interrupt}
      </div>
      <div className="session-header__id">
        {/* Alone on a narrow page it is the heading of the page. */}
        <h2 aria-level={onBack ? 1 : 2} tabIndex={-1} data-pane-heading><CodeText value={session.id} ref={id} /></h2>
        <CopyButton value={session.id} targetRef={id} />
      </div>
      {connection === "disconnected" && <Disconnected retryAt={retryAt} onReconnect={onReconnect} />}
      <Section id="session-details" title={t("session.details")} level={3} open={open} onToggle={setOpen}>
        <ScrollRegion axis="y" className="session-header__details" label={t("session.details")}>{details}</ScrollRegion>
      </Section>
    </header>
  );
}
