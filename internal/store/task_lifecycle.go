package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
)

var (
	taskLifecyclePhases = []domain.TaskState{
		domain.TaskPlanned,
		domain.TaskWaitingForCapacity,
		domain.TaskQueued,
		domain.TaskDispatched,
		domain.TaskRunning,
		domain.TaskValidating,
		domain.TaskPublishing,
	}
	attemptLifecyclePhases = []domain.AttemptState{
		domain.AttemptStarting,
		domain.AttemptRunning,
	}
)

var ErrInvalidLifecycleTarget = errors.New("invalid non-terminal lifecycle target state")

// AdvanceTaskState advances a task forward along non-terminal lifecycle states
// up to target, emitting one task.<STATE> event per phase. It is idempotent and
// never alters tasks that have already reached target or a terminal state.
func (s *Store) AdvanceTaskState(ctx context.Context, taskID string, target domain.TaskState) error {
	return s.AdvanceAttemptLifecycle(ctx, taskID, "", target, "")
}

// AdvanceAttemptLifecycle advances the task and (when attemptID and
// targetAttempt are non-empty) its active attempt forward to the specified
// non-terminal states in one transaction, emitting matching lifecycle events.
// FinalizeAttemptSuccess remains the sole transition into SUCCEEDED/COMPLETED.
func (s *Store) AdvanceAttemptLifecycle(ctx context.Context, taskID, attemptID string, targetTask domain.TaskState, targetAttempt domain.AttemptState) error {
	if s == nil || s.db == nil || taskID == "" {
		return ErrTaskNotFound
	}
	taskTargetIdx := -1
	if targetTask != "" {
		taskTargetIdx = lifecycleIndex(taskLifecyclePhases, targetTask)
		if taskTargetIdx < 0 {
			return fmt.Errorf("%w: task=%s", ErrInvalidLifecycleTarget, targetTask)
		}
	}
	attemptTargetIdx := -1
	if targetAttempt != "" {
		if attemptID == "" {
			return ErrAttemptNotFound
		}
		attemptTargetIdx = lifecycleIndex(attemptLifecyclePhases, targetAttempt)
		if attemptTargetIdx < 0 {
			return fmt.Errorf("%w: attempt=%s", ErrInvalidLifecycleTarget, targetAttempt)
		}
	}
	if taskTargetIdx < 0 && attemptTargetIdx < 0 {
		return nil
	}

	tx, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return fmt.Errorf("begin lifecycle advancement: %w", err)
	}
	defer finish(false)

	task, err := getTask(ctx, tx, taskID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrTaskNotFound
	}
	if err != nil {
		return err
	}

	var attempt domain.Attempt
	attemptAdmitted := true
	if attemptID != "" {
		var loadErr error
		attempt, loadErr = getAttempt(ctx, tx, taskID, attemptID)
		if errors.Is(loadErr, sql.ErrNoRows) {
			return ErrAttemptNotFound
		}
		if loadErr != nil {
			return loadErr
		}
		if attempt.State == domain.AttemptUnknown || attempt.State == domain.AttemptCompleted || isTerminalAttemptStateExceptCompleted(attempt.State) {
			attemptAdmitted = false
		} else if err := checkExecutionAdmission(ctx, tx, taskID, attemptID); err != nil {
			attemptAdmitted = false
		}
	}
	if !attemptAdmitted {
		return nil
	}

	changed := false
	if taskTargetIdx >= 0 && !isTerminalTaskState(task.State) {
		currentIdx := lifecycleIndex(taskLifecyclePhases, task.State)
		if currentIdx < 0 && task.State != domain.TaskReceived {
			// Unknown/non-linear state; do not force a transition.
			currentIdx = taskTargetIdx
		}
		for i := currentIdx + 1; i <= taskTargetIdx; i++ {
			next := taskLifecyclePhases[i]
			if err := task.TransitionTo(next); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "UPDATE tasks SET state = ? WHERE id = ?", task.State, task.ID); err != nil {
				return fmt.Errorf("persist task lifecycle state: %w", err)
			}
			if err := insertNullableLifecycleEvent(ctx, tx, task.ID, attemptID, "task."+string(next)); err != nil {
				return err
			}
			changed = true
		}
	}

	if attemptTargetIdx >= 0 {
		currentIdx := lifecycleIndex(attemptLifecyclePhases, attempt.State)
		if currentIdx < 0 && attempt.State != domain.AttemptCreated {
			currentIdx = attemptTargetIdx
		}
		for i := currentIdx + 1; i <= attemptTargetIdx; i++ {
			next := attemptLifecyclePhases[i]
			if err := attempt.TransitionTo(next); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "UPDATE task_attempts SET state = ? WHERE id = ?", attempt.State, attempt.ID); err != nil {
				return fmt.Errorf("persist attempt lifecycle state: %w", err)
			}
			if err := insertLifecycleEvent(ctx, tx, task.ID, attempt.ID, "attempt."+string(next)); err != nil {
				return err
			}
			changed = true
		}
	}

	if !changed {
		return nil
	}
	if err := finish(true); err != nil {
		return fmt.Errorf("commit lifecycle advancement: %w", err)
	}
	return nil
}

func lifecycleIndex[S comparable](phases []S, current S) int {
	for i, phase := range phases {
		if phase == current {
			return i
		}
	}
	return -1
}

func isTerminalTaskState(state domain.TaskState) bool {
	return state == domain.TaskSucceeded || isTerminalTaskStateExceptSucceeded(state)
}

func insertNullableLifecycleEvent(ctx context.Context, tx *sql.Conn, taskID, attemptID, eventType string) error {
	var attempt sql.NullString
	if attemptID != "" {
		attempt = sql.NullString{String: attemptID, Valid: true}
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO task_events(id, task_id, attempt_id, event_type, payload_json, created_at) VALUES (?, ?, ?, ?, ?, ?)", newStoreID("event"), taskID, attempt, eventType, "{}", time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return fmt.Errorf("record lifecycle event: %w", err)
	}
	return nil
}
