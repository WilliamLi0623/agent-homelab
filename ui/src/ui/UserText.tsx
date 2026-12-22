import { useLayoutEffect, useRef, useState, type JSX, type Ref } from "react";
import { useI18n } from "../i18n/context";
import { Button } from "./Button";

interface UserTextProps {
  value: string;
  as?: "p" | "span" | "h1" | "h2";
  id?: string;
  clamp?: 2 | 3;
  tabIndex?: -1;
}

// Text a person or an agent wrote. It may be long and in any direction. The
// toggle appears only when the clamp really cuts something off, and it is a
// sibling: a heading must not contain a button.
export function UserText({ value, as: Tag = "p", id, clamp, tabIndex }: UserTextProps): JSX.Element {
  const { t } = useI18n();
  const element = useRef<HTMLElement>(null);
  const [cut, setCut] = useState(false);
  // The expanded text, not a flag: another value starts clamped again.
  const [expandedValue, setExpandedValue] = useState<string>();
  const expanded = expandedValue === value;
  const clamped = clamp !== undefined && !expanded;

  useLayoutEffect(() => {
    const node = element.current;
    if (!node || !clamped) return;
    const measure = () => setCut(node.scrollHeight > node.clientHeight);
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(measure);
    observer.observe(node);
    return () => observer.disconnect();
  }, [clamped, value]);

  return (
    <>
      <Tag ref={element as Ref<never>} id={id} dir="auto" tabIndex={tabIndex} className={clamped ? `user-text clamp-${clamp}` : "user-text"}>{value}</Tag>
      {clamp !== undefined && (cut || expanded) && (
        <Button variant="quiet" className="user-text-toggle" onClick={() => setExpandedValue(expanded ? undefined : value)}>
          {expanded ? t("common.showLess") : t("common.showFull")}
        </Button>
      )}
    </>
  );
}
