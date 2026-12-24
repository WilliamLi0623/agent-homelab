import { useI18n, type I18n } from "../i18n/context";
import type { Message } from "../i18n/types";
import type { Region } from "../ui/region";
import { useNow } from "../ui/useNow";
import type { RoutingStatus } from "./types";

function modeLabel(status: RoutingStatus): Message {
  return { key: status.mode === "normal" ? "status.mode.normal" : status.mode === "quota_fallback" ? "status.mode.fallback" : "status.mode.unknown" };
}

function observedLabel(status: RoutingStatus, now: number, { t, format }: I18n): string {
  if (!status.observed_at) return t("status.observed.none");
  const params = {
    time: format.dateTime(status.observed_at, { dateStyle: "medium", timeStyle: "short" }),
    relative: format.relativeTime(status.observed_at, now),
  };
  return status.fresh ? t("status.observed.fresh", params) : t("status.observed.stale", params);
}

// What the next new session gets. The service picks the model when it starts
// one, so no model is named here.
function nextRoute(status: RoutingStatus): Message {
  if (status.mode !== "normal" && status.mode !== "quota_fallback") return { key: "status.route.none" };
  if (status.mode === "quota_fallback" && !status.fallback_enabled) return { key: "status.next.fallbackDisabled" };
  if (!status.can_start || !status.published) return { key: "status.next.notReady" };
  return { key: status.mode === "normal" ? "status.next.normal" : "status.next.fallback" };
}

export default function StatusSummary({ region, variant }: { region: Region<RoutingStatus>; variant: "line" | "full" }) {
  const i18n = useI18n();
  const { t, format } = i18n;
  const now = useNow();
  const Heading = variant === "line" ? "h2" : "h3";
  return (
    <section className={`route-status route-status--${variant}`} aria-label={t("status.label")}>
      {region.phase === "loading" && <p>{t("common.loading")}</p>}
      {region.phase === "ready" && <>
        <Heading>{t.message(modeLabel(region.data))}</Heading>
        <p>{observedLabel(region.data, now, i18n)}</p>
        <p>{t.message(nextRoute(region.data))}</p>
        {variant === "full" && <p>{t("status.generation")} <strong className="route-status__number">{format.number(region.data.generation)}</strong></p>}
      </>}
      {(region.phase === "error" || (region.phase === "ready" && region.failed)) && <p className="route-status__failed">{t("status.readFailed")}</p>}
    </section>
  );
}
