import { useId, type JSX, type ReactNode, type Ref } from "react";
import { useI18n } from "../i18n/context";
import { Button } from "./Button";
import { ToneIcon } from "./Icon";

export type NoticeTone = "info" | "success" | "warning" | "danger" | "unknown" | "pending";

export interface NoticeProps {
  tone: NoticeTone;
  title?: string;
  code?: string;
  children?: ReactNode;
  actions?: ReactNode;
  onDismiss?(): void;
  // A notice with a ref can take focus. It must not set `live` as well: it
  // would be read twice.
  ref?: Ref<HTMLDivElement>;
  // Only for the direct result of a user action.
  live?: "polite" | "assertive";
}

export function Notice({ tone, title, code, children, actions, onDismiss, ref, live }: NoticeProps): JSX.Element {
  const { t } = useI18n();
  // Several notices have the same button: each one names its own text.
  const textID = useId();
  return (
    <div ref={ref} className="notice" data-tone={tone} tabIndex={ref ? -1 : undefined} role={live === "assertive" ? "alert" : live === "polite" ? "status" : undefined}>
      <ToneIcon tone={tone === "info" ? "active" : tone} />
      <div className="notice__body">
        {title && <strong className="notice__title">{title}</strong>}
        {children && <div id={textID} className="notice__text">{children}</div>}
        {code && <code className="notice__code">{code}</code>}
        {(actions || onDismiss) && (
          <div className="notice__actions">
            {actions}
            {onDismiss && <Button variant="quiet" aria-describedby={children ? textID : undefined} onClick={onDismiss}>{t("common.dismiss")}</Button>}
          </div>
        )}
      </div>
    </div>
  );
}
