import { useEffect, useState } from "react";
import { useI18n } from "../i18n/context";

interface CopyButtonProps {
  value: string;
  label?: string;
}

export default function CopyButton({ value, label }: CopyButtonProps) {
  const { t } = useI18n();
  const [status, setStatus] = useState<"idle" | "copied" | "failed">("idle");

  useEffect(() => {
    if (status === "idle") return;
    const timer = setTimeout(() => setStatus("idle"), 1800);
    return () => clearTimeout(timer);
  }, [status]);

  async function copy() {
    try {
      await navigator.clipboard.writeText(value);
      setStatus("copied");
    } catch {
      setStatus("failed");
    }
  }

  const text = status === "copied" ? t("common.copied") : status === "failed" ? t("common.copyFailed") : t("common.copy");
  return (
    <button
      type="button"
      className={status === "copied" ? "copy-button is-copied" : "copy-button"}
      aria-label={label ? `${text}: ${label}` : text}
      onClick={() => void copy()}
    >
      {text}
    </button>
  );
}
