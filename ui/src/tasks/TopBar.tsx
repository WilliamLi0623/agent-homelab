import type { JSX } from "react";
import { useI18n } from "../i18n/context";
import LanguageSwitcher from "../i18n/LanguageSwitcher";
import { Button } from "../ui/Button";
import type { ConsoleMode } from "./useUIStatus";

interface TopBarProps {
  mode: ConsoleMode;
  intakePaused: boolean;
  // Present only on a writable console.
  onNew?(): void;
}

export function TopBar({ mode, intakePaused, onNew }: TopBarProps): JSX.Element {
  const { t } = useI18n();
  return (
    <header className="top-bar">
      <span className="brand-mark" aria-hidden="true" />
      <h1 id="page-title" tabIndex={-1}>{t("console.intro.title")}</h1>
      {mode !== "writable" && <span className="chip">{t(mode === "readOnly" ? "console.mode.readOnly" : "console.mode.unconfirmed")}</span>}
      {intakePaused && <span className="chip" data-tone="warning">{t("console.intakePaused")}</span>}
      <div className="top-bar__end">
        {onNew && <Button variant="primary" onClick={onNew}>{t("console.newTask")}</Button>}
        <LanguageSwitcher />
      </div>
    </header>
  );
}
