// The seams between the surfaces of the UI. A surface that renders another
// surface's component codes against these props and changes none of them.
import type { Message } from "./i18n/types";
import type { AttemptDiff, Task, TaskAttempt } from "./types";
import type { HealthEvent } from "./ui/health";

// The heading of the task view: always rendered, tabIndex -1, also while the
// task is loading and when it could not be read.
export const DETAIL_HEADING_ID = "detail-title";

export interface TaskDetailProps {
  taskID: string;
  // Default false.
  readOnly?: boolean;
  intakePaused?: boolean;
  // 1 below 64em, where the task view is the page.
  headingLevel?: 1 | 2;
  // The list row, shown while the first read runs.
  seed?: Task;
  // The state in the newest list poll.
  listState?: string;
  // A change asks for one catch-up read.
  refreshToken?: number;
  // Shown once above the actions, for example after a create.
  initialNotice?: Message;
  onTaskChanged(task: Task): void;
  onAttemptsRead?(taskID: string, attempts: TaskAttempt[]): void;
  onHealth?(event: HealthEvent): void;
  // A POST answered intake-paused or read-only: read /status again.
  onModeChanged?(): void;
  // The page already shows a Reload button for a lost sign-in: do not add one.
  reloadOffered?: boolean;
  // "All tasks" of the not-found state.
  onShowList?(): void;
}

export interface DiffViewProps {
  diff: string;
}

export interface HandoffCardProps {
  taskID: string;
  diff: AttemptDiff;
}

export interface RetryHandoffCardProps {
  task: Task;
  latestAttempt?: TaskAttempt;
}
