import { useId } from "react";
import type { RetryHandoffCardProps } from "../contracts";
import { useI18n } from "../i18n/context";
import { CommandBlock } from "../ui/CommandBlock";
import { deriveRetryIdempotencyKey, retryCardCommand } from "./publishCommand";
import "./diff.css";

// The reason of the failure stands directly above this card, so it is not
// repeated here.
export default function RetryHandoffCard({ task }: RetryHandoffCardProps) {
  const { t } = useI18n();
  const titleID = useId();

  return (
    <section className="handoff" aria-labelledby={titleID}>
      <h3 id={titleID}>{t("detail.retryHandoff.title")}</h3>
      <p className="handoff__hint">{t("detail.retryHandoff.hint")}</p>
      <CommandBlock label={t("detail.retryHandoff.command")} command={retryCardCommand(task.id)} copy />
      <div className="handoff__value">
        <CommandBlock label={t("detail.retryHandoff.nextKey")} command={deriveRetryIdempotencyKey(task.idempotency_key?.trim() || task.id)} copy />
      </div>
    </section>
  );
}
