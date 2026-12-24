import type { JSX, ReactNode, Ref } from "react";
import { useI18n } from "../i18n/context";

interface ScrollRegionProps {
  label: string;
  axis: "x" | "y";
  className?: string;
  children: ReactNode;
  ref?: Ref<HTMLDivElement>;
}

// A named, focusable scroller, so a keyboard can reach what overflows.
export function ScrollRegion({ label, axis, className, children, ref }: ScrollRegionProps): JSX.Element {
  const { t } = useI18n();
  return (
    <div ref={ref} role="region" tabIndex={0} aria-label={t("common.scrollRegion", { name: label })} className={className ? `scroll-${axis} ${className}` : `scroll-${axis}`}>
      {children}
    </div>
  );
}
