import { useI18n } from "../i18n/context";
import type { Task, TaskAttempt } from "../types";
import CopyButton from "./CopyButton";
import { deriveRetryIdempotencyKey, retryCardCommand } from "./publishCommand";

interface RetryHandoffCardProps {
  task: Task;
  latestAttempt?: TaskAttempt;
}

export default function RetryHandoffCard({ task, latestAttempt }: RetryHandoffCardProps) {
  const { t } = useI18n();
  const failureState = latestAttempt?.state || task.state;
  const nextKey = deriveRetryIdempotencyKey(task.idempotency_key?.trim() || task.id);
  const command = retryCardCommand(task.id);

  return (
    <section className="handoff-card handoff-card--retry" aria-labelledby="retry-handoff-title">
      <div className="subsection-heading">
        <h4 id="retry-handoff-title">{t("detail.retryHandoff.title")}</h4>
      </div>
      <p className="helper-text">{t("detail.retryHandoff.hint")}</p>
      <div className="handoff-rows">
        <div className="handoff-row">
          <span className="handoff-label">{t("detail.retryHandoff.failureClass")}</span>
          <code className="handoff-command mono">{failureState}</code>
        </div>
        <div className="handoff-row">
          <span className="handoff-label">{t("detail.retryHandoff.nextKey")}</span>
          <code className="handoff-command mono">{nextKey}</code>
          <CopyButton value={nextKey} label={t("detail.retryHandoff.nextKey")} />
        </div>
        <div className="handoff-row">
          <span className="handoff-label">{t("detail.retryHandoff.command")}</span>
          <code className="handoff-command mono">{command}</code>
          <CopyButton value={command} label={t("detail.retryHandoff.command")} />
        </div>
      </div>
    </section>
  );
}
