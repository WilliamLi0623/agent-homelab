import type { JSX } from "react";
import { useI18n } from "../i18n/context";
import { momentText, relativeText } from "./TimeText";
import { useNow } from "./useNow";

// One quiet line about the age of a region's data; never live. It stays empty
// before the first success, because the region itself says what is happening.
export function Freshness({ at, failed }: { at?: number; failed?: boolean }): JSX.Element {
  const { t, format } = useI18n();
  const now = useNow();
  return (
    <p className="freshness" data-failed={failed || undefined}>
      {at === undefined ? null : failed ? t("fresh.failed", { time: momentText(format, at) }) : t("fresh.updated", { relative: relativeText(format, at, now) })}
    </p>
  );
}
