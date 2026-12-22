import { useEffect, useState, type JSX, type RefObject } from "react";
import { useI18n } from "../i18n/context";
import { useAnnounce } from "./Announcer";
import { Button } from "./Button";

const FEEDBACK_MS = 1_800;

interface CopyButtonProps {
  value: string;
  // What is copied; part of the accessible name ("Copy: Task ID").
  label?: string;
  block?: boolean;
  // The element that shows the value: selected when the clipboard refuses, so
  // the device's own copy command works.
  targetRef?: RefObject<HTMLElement | null>;
}

function selectText(element: HTMLElement): boolean {
  const selection = window.getSelection?.();
  if (!selection) return false;
  const range = document.createRange();
  range.selectNodeContents(element);
  selection.removeAllRanges();
  selection.addRange(range);
  return true;
}

export function CopyButton({ value, label, block, targetRef }: CopyButtonProps): JSX.Element {
  const { t } = useI18n();
  const announce = useAnnounce();
  const [status, setStatus] = useState<"idle" | "copied" | "failed">("idle");

  useEffect(() => {
    if (status === "idle") return;
    const timer = setTimeout(() => setStatus("idle"), FEEDBACK_MS);
    return () => clearTimeout(timer);
  }, [status]);

  async function copy() {
    try {
      await navigator.clipboard.writeText(value);
      setStatus("copied");
      announce(label ? { key: "common.copiedLabel", params: { label } } : { key: "common.copied" });
    } catch {
      setStatus("failed");
      const selected = targetRef?.current ? selectText(targetRef.current) : false;
      announce({ key: selected ? "common.copySelected" : "common.copyFailed" });
    }
  }

  const text = status === "copied" ? t("common.copied") : status === "failed" ? t("common.copyFailed") : t("common.copy");
  return (
    <Button block={block} className="copy" data-status={status} aria-label={label ? `${text}: ${label}` : text} onClick={() => void copy()}>
      {text}
    </Button>
  );
}
