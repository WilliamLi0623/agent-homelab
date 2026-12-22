import type { JSX } from "react";
import { useI18n } from "../i18n/context";
import type { TaskAttempt } from "../types";
import { StateBadge } from "../ui/StateBadge";
import { FailureReasons } from "./TaskVerdict";
import { failureReasons } from "./verdict";

export function formatHistoricalAttemptProfile(profile: string): string {
  return profile;
}

export function AttemptList({ attempts }: { attempts: readonly TaskAttempt[] }): JSX.Element {
  const { t } = useI18n();
  if (attempts.length === 0) return <p className="region-text">{t("detail.noAttempts")}</p>;
  return (
    <ol className="attempts" reversed>
      {attempts.slice().sort((a, b) => b.number - a.number).map((attempt) => (
        <li key={attempt.id} className="attempts__item">
          <div className="attempts__head"><strong>{t("detail.attemptNumber", { number: attempt.number })}</strong><StateBadge kind="attempt" code={attempt.state} /></div>
          <span className={attempt.model_profile === "worker-strong" ? "profile-badge profile-badge--strong mono" : "profile-badge mono"}>{t("detail.historicalProfile", { profile: formatHistoricalAttemptProfile(attempt.model_profile) })}</span>
          {attempt.route && <p className="attempts__route mono">{t("detail.routeSummary", { provider: attempt.route.provider, model: attempt.route.model, effort: attempt.route.reasoning_effort, mode: attempt.route.mode })}</p>}
          <FailureReasons reasons={failureReasons(attempt)} />
        </li>
      ))}
    </ol>
  );
}
