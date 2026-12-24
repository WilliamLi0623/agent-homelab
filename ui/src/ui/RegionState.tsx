import type { JSX, ReactNode } from "react";
import { useI18n } from "../i18n/context";
import { Button } from "./Button";
import { errorCode, needsPageReload, type UIErrorLike } from "./errors";
import { Notice } from "./Notice";
import type { Region } from "./region";

// The one recovery button of a failed read: a page load when the sign-in is
// gone, another read otherwise.
export function RecoveryButton({ error, onRetry }: { error?: UIErrorLike; onRetry(): void }): JSX.Element {
  const { t } = useI18n();
  if (error && needsPageReload(error)) return <Button onClick={() => window.location.reload()}>{t("common.reloadPage")}</Button>;
  return <Button onClick={onRetry}>{t("common.tryAgain")}</Button>;
}

interface RegionStateProps<T> {
  region: Region<T>;
  loading: string;
  errorTitle: string;
  isEmpty?(data: T): boolean;
  empty?: ReactNode;
  onRetry(): void;
  // Replaces the default recovery button.
  errorActions?: ReactNode;
  children(data: T): ReactNode;
}

export function RegionState<T>({ region, loading, errorTitle, isEmpty, empty, onRetry, errorActions, children }: RegionStateProps<T>): JSX.Element {
  const { t } = useI18n();
  if (region.phase === "loading") return <p className="region-text">{loading}</p>;
  if (region.phase === "error") {
    const { error } = region;
    return (
      <Notice tone="danger" live="assertive" title={errorTitle} code={errorCode(error)} actions={errorActions ?? <RecoveryButton error={error} onRetry={onRetry} />}>
        {t.message({ key: error.messageKey })}
      </Notice>
    );
  }
  if (isEmpty?.(region.data)) return typeof empty === "string" ? <p className="region-text">{empty}</p> : <>{empty}</>;
  return <>{children(region.data)}</>;
}
