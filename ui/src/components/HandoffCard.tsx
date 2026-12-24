import { useId } from "react";
import type { HandoffCardProps } from "../contracts";
import { useI18n } from "../i18n/context";
import { CodeText } from "../ui/CodeText";
import { CommandBlock } from "../ui/CommandBlock";
import { Icon } from "../ui/Icon";
import { confirmCommand, dryRunCommand, safeHTTPSURL } from "./publishCommand";
import "./diff.css";

export default function HandoffCard({ taskID, diff }: HandoffCardProps) {
  const { t } = useI18n();
  const titleID = useId();
  const prURL = safeHTTPSURL(diff.pull_request_url);
  const pushed = Boolean(diff.remote_state) && diff.remote_state !== "LOCAL";

  return (
    <section className="handoff" aria-labelledby={titleID}>
      <div className="handoff__heading">
        <h3 id={titleID}>{t("detail.handoff.title")}</h3>
        {/* A pull request without a remote state is not called unpublished. */}
        {pushed ? <CodeText value={diff.remote_state!} /> : !prURL && <span className="handoff__hint">{t("detail.handoff.notPushed")}</span>}
      </div>
      {prURL && (
        <p className="handoff__link">
          <span>{t("detail.handoff.pullRequest")}</span>
          <a href={prURL} target="_blank" rel="noopener noreferrer"><CodeText value={prURL} /></a>
        </p>
      )}
      <CommandBlock label={t("detail.handoff.dryRun")} command={dryRunCommand(taskID)} copy note={t("detail.handoff.hint")} />
      <CommandBlock label={t("detail.handoff.confirmNote")} command={confirmCommand(taskID)} copy={false} note={t("detail.handoff.confirmWhy")} />
      <details className="handoff__more">
        <summary><Icon name="chevron" />{t("detail.handoff.identifiers")}</summary>
        <div className="handoff__value">
          <CommandBlock label={t("detail.handoff.commit")} command={diff.commit_sha} copy />
          {diff.branch && <CommandBlock label={t("detail.handoff.branch")} command={diff.branch} copy />}
        </div>
      </details>
    </section>
  );
}
