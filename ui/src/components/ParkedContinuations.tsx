import type { JSX } from "react";
import { useI18n } from "../i18n/context";
import type { TaskAttempt } from "../types";
import { Button } from "../ui/Button";
import { Notice } from "../ui/Notice";
import { UserText } from "../ui/UserText";
import type { ContinuationIntent } from "./continuationStore";
import { ResultSlot } from "./TaskActions";
import type { ActionResult } from "./uncertainRequests";
import { latestOf } from "./verdict";

interface ParkedContinuationsProps {
  requests: readonly ContinuationIntent[];
  attempts: readonly TaskAttempt[];
  // Of the last check. It stays when the request it settled has left the list.
  result?: ActionResult;
  busy: boolean;
  // Why nothing can be checked now.
  blocked?: string;
  // Absent in read-only mode.
  onCheck?(request: ContinuationIntent): void;
}

// Unconfirmed instructions of attempts that a later one has replaced. They do
// not hold the form; each one can only be sent again as it was.
export function ParkedContinuations({ requests, attempts, result, busy, blocked, onCheck }: ParkedContinuationsProps): JSX.Element {
  const { t } = useI18n();
  const latest = latestOf(attempts);
  return (
    <>
      {requests.map((request) => {
        const number = attempts.find((attempt) => attempt.id === request.attemptID)?.number ?? request.attemptID;
        return (
          <Notice key={request.key} tone="unknown" title={t("detail.continuation.parkedTitle", { number })}
            actions={onCheck && <Button busy={busy} unavailable={blocked} onClick={() => onCheck(request)}>{t("detail.continuation.checkParked", { number })}</Button>}>
            {latest && <p>{t("detail.continuation.parkedBody", { number, latest: latest.number })}</p>}
            <UserText value={request.body} />
          </Notice>
        );
      })}
      <ResultSlot result={result} />
    </>
  );
}
