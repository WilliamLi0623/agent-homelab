import { useRef, type JSX, type ReactNode } from "react";
import { useI18n } from "../i18n/context";
import type { AttemptDiff, Task, TaskEvent } from "../types";
import { CodeText } from "../ui/CodeText";
import { CopyButton } from "../ui/CopyButton";
import { StateBadge } from "../ui/StateBadge";
import { TimeText } from "../ui/TimeText";
import HandoffCard from "./HandoffCard";
import RetryHandoffCard from "./RetryHandoffCard";
import type { Verdict, VerdictReason } from "./verdict";

export function CopyableID({ value, label }: { value: string; label: string }): JSX.Element {
  const target = useRef<HTMLElement>(null);
  return <span className="copyable"><CodeText value={value} ref={target} /><CopyButton value={value} label={label} targetRef={target} /></span>;
}

// The worker's failure tokens: a translated label when the token is known, and
// always the raw token, which operators search for.
export function FailureReasons({ reasons }: { reasons: readonly VerdictReason[] }): JSX.Element | null {
  const { t } = useI18n();
  if (reasons.length === 0) return null;
  return (
    <div className="reasons">
      {reasons.map(({ label, parts, code }) => (
        <p key={code} className="reasons__item">
          {label && <span>{t("detail.failure", { label: t.message(label) })}</span>}
          {parts && <span>{t("detail.failureDetail", { stage: t.message(parts.stage), cause: t.message(parts.cause) })}</span>}
          <CodeText value={code} />
        </p>
      ))}
    </div>
  );
}

// Without a failure code there is no failure to name: the attempt's own state
// is shown, or that there never was an attempt.
function StopReasons({ verdict }: { verdict: Verdict }): JSX.Element {
  const { t } = useI18n();
  const { attempt, reasons } = verdict;
  if (attempt?.failure_code) return <FailureReasons reasons={reasons} />;
  if (!attempt) return <>{reasons.map(({ label }) => label && <p key={label.key}>{t.message(label)}</p>)}</>;
  return <><p>{t("detail.reason.none")}</p><p><StateBadge kind="attempt" code={attempt.state} /></p></>;
}

interface TaskVerdictProps {
  verdict: Verdict;
  task: Task;
  diff?: AttemptDiff;
  readOnly: boolean;
  latestEvent?: TaskEvent;
  headingLevel: 2 | 3;
  // Absent in read-only mode.
  actions?: ReactNode;
}

export function TaskVerdict({ verdict, task, diff, readOnly, latestEvent, headingLevel, actions }: TaskVerdictProps): JSX.Element {
  const { t } = useI18n();
  const { kind, attempt } = verdict;
  const Heading = headingLevel === 2 ? "h2" : "h3";
  const stopped = kind === "failed" || kind === "blocked";

  function body(): ReactNode {
    switch (kind) {
      case "unknown":
        return (
          <>
            <Heading className="verdict__title">{t("detail.verdict.unknown", { number: attempt!.number })}</Heading>
            <p>{t("detail.reconcileHold")}</p>
            <p>{t("detail.verdict.unknownIds")}</p>
            <dl className="facts">
              <div className="facts__row"><dt>{t("detail.taskId")}</dt><dd><CopyableID value={task.id} label={t("detail.taskId")} /></dd></div>
              <div className="facts__row"><dt>{t("detail.attemptNumber", { number: attempt!.number })}</dt><dd><CopyableID value={attempt!.id} label={t("detail.attemptNumber", { number: attempt!.number })} /></dd></div>
            </dl>
          </>
        );
      case "failed":
      case "blocked":
      case "cancelled":
        return (
          <>
            <div className="verdict__head">
              <Heading className="verdict__title">{kind === "cancelled" ? t("detail.verdict.cancelled") : t("detail.reason.title")}</Heading>
              {attempt && <span className="verdict__attempt">{t("detail.attemptNumber", { number: attempt.number })}</span>}
            </div>
            {kind === "blocked" && <p>{t("detail.reason.blocked")}</p>}
            {(kind === "failed" || !attempt || attempt.failure_code) && <StopReasons verdict={verdict} />}
          </>
        );
      case "succeeded":
        return <Heading className="verdict__title">{verdict.published ? t("detail.verdict.published") : t("detail.verdict.succeeded")}</Heading>;
      default: {
        const running = kind === "running" && attempt?.state === "RUNNING";
        const text = kind === "finishing" && attempt ? t("detail.verdict.finishing", { number: attempt.number })
          : running ? t("detail.verdict.running", { number: attempt.number }) : t("detail.verdict.waiting");
        return (
          <>
            <Heading className="verdict__title">{text}</Heading>
            {attempt && <p className="verdict__line"><span>{t("detail.attemptNumber", { number: attempt.number })}</span> <StateBadge kind="attempt" code={attempt.state} /></p>}
            {latestEvent && <p className="verdict__line"><span>{t("detail.verdict.latestEvent")}</span> <CodeText value={latestEvent.type} /> <TimeText value={latestEvent.created_at} /></p>}
          </>
        );
      }
    }
  }

  return (
    <section className="verdict" data-tone={verdict.tone} data-kind={kind} aria-label={t("detail.verdict.title")}>
      {body()}
      {kind === "succeeded" && diff && <HandoffCard taskID={task.id} diff={diff} />}
      {readOnly && (kind === "failed" || kind === "cancelled") && <RetryHandoffCard task={task} latestAttempt={attempt} />}
      {readOnly && stopped && <p className="verdict__note">{t("detail.handleInHermes")}</p>}
      {actions}
    </section>
  );
}
