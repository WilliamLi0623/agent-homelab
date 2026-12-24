import type { JSX } from "react";
import { useI18n } from "../i18n/context";
import type { ConsoleMode } from "./useUIStatus";

interface AboutConsoleProps {
  mode: ConsoleMode;
  toolchains: string[];
  shortcutsOn: boolean;
  onShortcuts(on: boolean): void;
}

export function AboutConsole({ mode, toolchains, shortcutsOn, onShortcuts }: AboutConsoleProps): JSX.Element {
  const { t } = useI18n();
  return (
    <details className="about">
      <summary>{t("console.about.title")}</summary>
      <div className="about__body">
        {mode !== "writable" && <p>{t(mode === "readOnly" ? "console.readOnly.banner" : "console.mode.unconfirmedHint")}</p>}
        {toolchains.length > 0 && <p>{t("console.toolchains")}<br /><span className="mono" translate="no">{t("console.toolchainsList", { names: toolchains.join(", ") })}</span></p>}
        <div>
          <label className="about__switch">
            <input type="checkbox" checked={shortcutsOn} aria-describedby="shortcuts-help" onChange={(event) => onShortcuts(event.target.checked)} />
            {t("console.shortcuts.toggle")}
          </label>
          <p id="shortcuts-help">{t("console.shortcuts.help")}</p>
        </div>
      </div>
    </details>
  );
}
