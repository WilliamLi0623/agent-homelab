import { useEffect, useRef, useState, type JSX, type ReactNode } from "react";
import { useI18n } from "../i18n/context";
import type { TaskMessage } from "../types";
import { Button } from "../ui/Button";
import { Freshness } from "../ui/Freshness";
import { RegionState } from "../ui/RegionState";
import type { Region } from "../ui/region";
import { TimeText } from "../ui/TimeText";
import { UserText } from "../ui/UserText";
import { roleKey } from "./labels";
import { useFocusArea } from "./useFocusArea";

const NEWEST = 5;

interface ConversationProps {
  region: Region<TaskMessage[]>;
  writable: boolean;
  // Requests that were set aside, and the form, in this order.
  parked: ReactNode;
  form?: ReactNode;
  onRetry(): void;
}

export function Conversation({ region, writable, parked, form, onRetry }: ConversationProps): JSX.Element {
  const { t } = useI18n();
  const requests = useFocusArea();
  return (
    <div className="conversation">
      <RegionState region={region} loading={t("common.loading")} errorTitle={t("detail.sectionFailed")} onRetry={onRetry} errorActions={<Button onClick={onRetry}>{t("common.tryAgain")}</Button>}
        isEmpty={(messages) => messages.length === 0} empty={t("detail.noMessages")}>
        {(messages) => <MessageList messages={messages} />}
      </RegionState>
      {region.phase === "ready" && region.failed && <Freshness at={region.loadedAt} failed />}
      {writable && <p className="region-text">{t("detail.message.deliveryNote")}</p>}
      <div {...requests} className="conversation__requests">{parked}{form}</div>
    </div>
  );
}

// Oldest first, as a conversation reads; only the newest are shown at first.
function MessageList({ messages }: { messages: TaskMessage[] }): JSX.Element {
  const { t } = useI18n();
  const [all, setAll] = useState(false);
  const list = useRef<HTMLOListElement>(null);
  // The button that revealed them is gone: continue at the first new one.
  useEffect(() => { if (all) list.current?.querySelector("li")?.focus(); }, [all]);
  const hidden = all ? 0 : Math.max(0, messages.length - NEWEST);
  return (
    <>
      {hidden > 0 && <Button variant="quiet" onClick={() => setAll(true)}>{t("detail.showEarlier", { count: hidden })}</Button>}
      <ol ref={list} className="conversation__list">
        {messages.slice(hidden).map((message) => {
          const role = roleKey(message.role);
          return (
            <li key={message.id} className="conversation__message" data-role={message.role} tabIndex={-1}>
              <p className="conversation__meta"><strong>{role ? t.message({ key: role }) : message.role}</strong> <TimeText value={message.created_at} show="both" /></p>
              <UserText value={message.body} />
            </li>
          );
        })}
      </ol>
    </>
  );
}
