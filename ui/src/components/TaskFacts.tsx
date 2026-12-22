import type { JSX, ReactNode } from "react";
import { useI18n } from "../i18n/context";
import type { Task } from "../types";
import { CodeText } from "../ui/CodeText";
import { TimeText } from "../ui/TimeText";
import { CopyableID } from "./TaskVerdict";

function Fact({ label, children }: { label: string; children: ReactNode }): JSX.Element {
  return <div className="facts__row"><dt>{label}</dt><dd>{children}</dd></div>;
}

export function TaskFacts({ task }: { task: Task }): JSX.Element {
  const { t } = useI18n();
  return (
    <dl className="facts">
      <Fact label={t("detail.repository")}><CodeText value={task.repository} /></Fact>
      <Fact label={t("detail.baseRef")}><CodeText value={task.base_ref} /></Fact>
      <Fact label={t("detail.execution")}><CodeText value={task.execution_class} /></Fact>
      <Fact label={t("detail.taskId")}><CopyableID value={task.id} label={t("detail.taskId")} /></Fact>
      {task.created_at && <Fact label={t("detail.createdAt")}><TimeText value={task.created_at} show="both" /></Fact>}
      {task.idempotency_key && <Fact label={t("detail.idempotencyKey")}><CopyableID value={task.idempotency_key} label={t("detail.idempotencyKey")} /></Fact>}
    </dl>
  );
}
