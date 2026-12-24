import type { JSX } from "react";
import { useI18n } from "../i18n/context";
import { Button } from "../ui/Button";
import { Icon } from "../ui/Icon";

interface TaskBarProps {
  onBack(): void;
  next?: { count: number; onNext(): void };
}

// Replaces the top bar while a narrow page shows one task or the new-task form.
export function TaskBar({ onBack, next }: TaskBarProps): JSX.Element {
  const { t } = useI18n();
  return (
    <header className="task-bar">
      <Button variant="quiet" onClick={onBack}><Icon name="back" />{t("console.backToList")}</Button>
      {next && next.count > 0 && <Button variant="quiet" onClick={next.onNext}>{t("console.nextAttention", { count: next.count })}</Button>}
    </header>
  );
}
