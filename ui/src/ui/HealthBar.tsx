import { useEffect, useRef, type JSX } from "react";
import { useI18n } from "../i18n/context";
import type { MessageKey } from "../i18n/types";
import { useAnnounce } from "./Announcer";
import { errorCode } from "./errors";
import type { PageHealth } from "./health";
import { ToneIcon } from "./Icon";
import { RecoveryButton } from "./RegionState";
import { momentText } from "./TimeText";

interface HealthBarProps {
  health: PageHealth;
  page: "console" | "sessions";
  onRetry(): void;
}

// The bar stands above data that is no longer current. Without any data
// (asOf undefined) the region's own error is the only message.
function shownKind(health: PageHealth): "outage" | "expired" | "denied" | undefined {
  if (health.asOf === undefined) return undefined;
  return health.kind === "outage" || health.kind === "expired" || health.kind === "denied" ? health.kind : undefined;
}

export function HealthBar({ health, page, onRetry }: HealthBarProps): JSX.Element | null {
  const { t, format } = useI18n();
  const announce = useAnnounce();
  const kind = shownKind(health);
  const title: MessageKey | undefined = kind && (kind === "expired" ? "health.expired.title" : kind === "denied" ? "health.denied.title" : page === "sessions" ? "health.sessionOutage.title" : "health.outage.title");

  // Announced once per change of kind, and once when the data is current again.
  const announced = useRef<string | undefined>(undefined);
  useEffect(() => {
    if (title) {
      if (announced.current === title) return;
      announced.current = title;
      announce({ key: title }, title === "health.expired.title" || title === "health.denied.title" ? "assertive" : "polite");
    } else if (announced.current && health.kind === "ok") {
      announced.current = undefined;
      announce({ key: "fresh.recovered" });
    }
  }, [announce, health.kind, title]);

  if (!kind || !title || health.asOf === undefined) return null;
  const code = health.error && errorCode(health.error);
  return (
    <section className="health-bar" data-tone={kind === "outage" ? "warning" : "danger"} aria-label={t.message({ key: title })}>
      <ToneIcon tone={kind === "outage" ? "warning" : "danger"} />
      <div className="health-bar__text">
        <strong>{t.message({ key: title })}</strong>
        {kind === "denied" && health.error && <span>{t.message({ key: health.error.messageKey })}</span>}
        <span>{t("health.asOf", { time: momentText(format, health.asOf) })}</span>
        {kind === "outage" && <span>{t("health.retrying")}</span>}
        {code && <code className="notice__code">{code}</code>}
      </div>
      <RecoveryButton error={health.error} onRetry={onRetry} />
    </section>
  );
}
