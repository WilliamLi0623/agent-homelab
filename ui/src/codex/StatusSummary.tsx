import { useEffect, useState } from "react";
import { useI18n, type I18n } from "../i18n/context";
import type { RoutingStatus } from "./types";

// Provider, model and effort names are identifiers and are not translated.
const NORMAL_ROUTE = "OpenAI · gpt-6-luna · high";
const FALLBACK_ROUTE = "Spark · muse-spark-1.3-contributor · xhigh";
const FALLBACK_PROVIDER = "Spark";

function observedLabel(status: RoutingStatus, { t, format }: I18n): string {
  if (!status.observed_at) return t("status.observed.none");
  const params = {
    time: format.dateTime(status.observed_at, { dateStyle: "medium", timeStyle: "short" }),
    relative: format.relativeTime(status.observed_at),
  };
  return status.fresh ? t("status.observed.fresh", params) : t("status.observed.stale", params);
}

function routeDescription(status: RoutingStatus, { t }: I18n): string {
  if (status.mode === "normal") {
    if (!status.can_start || !status.published) return t("status.route.notReady", { route: NORMAL_ROUTE });
    return status.fresh ? NORMAL_ROUTE : t("status.route.lastPublished", { route: NORMAL_ROUTE });
  }
  if (status.mode === "quota_fallback") {
    return status.fallback_enabled ? FALLBACK_ROUTE : t("status.route.fallbackDisabled", { provider: FALLBACK_PROVIDER });
  }
  return t("status.route.none");
}

export default function StatusSummary({ status }: { status: RoutingStatus }) {
  const i18n = useI18n();
  const { t } = i18n;
  // Re-render once a minute so the relative reading time does not go stale.
  const [, setTick] = useState(0);
  useEffect(() => {
    if (!status.observed_at) return undefined;
    const timer = setInterval(() => setTick((tick) => tick + 1), 60_000);
    return () => clearInterval(timer);
  }, [status.observed_at]);
  const label = status.mode === "normal" ? t("status.mode.normal") : status.mode === "quota_fallback" ? t("status.mode.fallback") : t("status.mode.unknown");
  return (
    <section className="route-summary" aria-label={t("status.label")}>
      <div className="route-summary__state">
        <span className={`route-indicator route-indicator--${status.mode}`} aria-hidden="true" />
        <div>
          <h2>{label}</h2>
          <p>{observedLabel(status, i18n)}</p>
        </div>
      </div>
      <div className="route-summary__selection">
        <span className="field-label">{t("status.nextSession")}</span>
        <p>{routeDescription(status, i18n)}</p>
      </div>
      <div className="route-summary__generation">
        <span className="field-label">{t("status.generation")}</span>
        <strong>{status.generation}</strong>
      </div>
    </section>
  );
}
