import { useI18n } from "../i18n/context";
import type { AttemptDiff } from "../types";
import CopyButton from "./CopyButton";
import { confirmCommand, dryRunCommand } from "./publishCommand";

interface HandoffCardProps {
  taskID: string;
  diff: AttemptDiff;
}

function safeHTTPSURL(raw?: string): string | undefined {
  if (!raw) return undefined;
  try {
    const u = new URL(raw);
    return u.protocol === "https:" ? u.toString() : undefined;
  } catch {
    return undefined;
  }
}

export default function HandoffCard({ taskID, diff }: HandoffCardProps) {
  const { t } = useI18n();
  const dryRun = dryRunCommand(taskID);
  const confirmCmd = confirmCommand(taskID);
  const prURL = safeHTTPSURL(diff.pull_request_url);

  return (
    <section className="handoff-card" aria-labelledby="handoff-title">
      <div className="subsection-heading">
        <h4 id="handoff-title">{t("detail.handoff.title")}</h4>
        <span className="muted-label">{diff.remote_state && prURL ? diff.remote_state : t("detail.handoff.notPushed")}</span>
      </div>
      <p className="helper-text">{t("detail.handoff.hint")}</p>
      <div className="handoff-rows">
        {prURL && (
          <div className="handoff-row">
            <span className="handoff-label">{t("detail.handoff.pullRequest")}</span>
            <a className="handoff-command handoff-link mono" href={prURL} target="_blank" rel="noopener noreferrer">{prURL}</a>
          </div>
        )}
        <div className="handoff-row">
          <span className="handoff-label">{t("detail.handoff.taskId")}</span>
          <code className="handoff-command mono">{taskID}</code>
          <CopyButton value={taskID} label={t("detail.handoff.taskId")} />
        </div>
        <div className="handoff-row">
          <span className="handoff-label">{t("detail.handoff.commit")}</span>
          <code className="handoff-command mono">{diff.commit_sha}</code>
          <CopyButton value={diff.commit_sha} label={t("detail.handoff.commit")} />
        </div>
        {diff.branch && (
          <div className="handoff-row">
            <span className="handoff-label">{t("detail.handoff.branch")}</span>
            <code className="handoff-command mono">{diff.branch}</code>
            <CopyButton value={diff.branch} label={t("detail.handoff.branch")} />
          </div>
        )}
        <div className="handoff-row">
          <span className="handoff-label">{t("detail.handoff.dryRun")}</span>
          <code className="handoff-command mono">{dryRun}</code>
          <CopyButton value={dryRun} label={t("detail.handoff.dryRun")} />
        </div>
        <div className="handoff-row handoff-row--readonly">
          <span className="handoff-label">{t("detail.handoff.confirmNote")}</span>
          <code className="handoff-command mono">{confirmCmd}</code>
        </div>
      </div>
    </section>
  );
}
