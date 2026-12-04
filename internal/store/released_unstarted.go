package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
)

// FailReleasedUnstartedAttempt records the terminal outcome of an attempt
// whose worker was released before any execution was admitted: the Job create
// was definitely refused (or never submitted), and the release then reached
// its durable DONE record and settled its admission. Such an attempt can never
// run again (a released attempt is not provisioned twice), so it is recorded
// EXECUTION_FAILED and its task FAILED, which makes a fresh attempt possible.
//
// The whole proof is read under the writer lock from the ledger itself: a
// completed release with its admission settled, no remaining claim, no
// cancellation or failure record, no completion, no turn and no pinned Job,
// Pod or seal. Anything else is refused and nothing is written. Repeating the
// call after it committed is a no-op.
func (s *Store) FailReleasedUnstartedAttempt(ctx context.Context, taskID, attemptID string) error {
	if taskID == "" || attemptID == "" {
		return ErrExecutionProtocolConflict
	}
	c, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return err
	}
	defer finish(false)
	eventID := "released-unstarted-" + attemptID
	attempt, err := getAttempt(ctx, c, taskID, attemptID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrExecutionProtocolNotFound
	}
	if err != nil {
		return err
	}
	if attempt.State == domain.AttemptExecutionFailed {
		var recorded int
		if err = c.QueryRowContext(ctx, `SELECT count(*) FROM task_events WHERE id=? AND attempt_id=?`, eventID, attemptID).Scan(&recorded); err != nil {
			return err
		}
		if recorded == 1 {
			return nil
		}
		return ErrExecutionProtocolConflict
	}
	if attempt.State == domain.AttemptUnknown {
		return ErrAttemptRequiresReconciliation
	}
	if attempt.State != domain.AttemptCreated && attempt.State != domain.AttemptStarting {
		return ErrExecutionProtocolConflict
	}
	if _, err = readMaintenance(ctx, c, "task_id=? AND attempt_id=?", taskID, attemptID); err == nil {
		// A cancellation or failure record owns this attempt's outcome.
		return ErrExecutionProtocolConflict
	} else if !errors.Is(err, ErrExecutionProtocolNotFound) {
		return err
	}
	in, err := readExecutionInput(ctx, c, taskID, attemptID)
	if err != nil {
		return ErrExecutionProtocolConflict
	}
	if in.CancelRequested || in.Revision != 0 || in.JobID != "" || in.Binding.JobUID != "" || in.PodName != "" || in.Binding.PodUID != "" || in.SealID != "" || in.Sealed != nil || in.CustodyReference != "" {
		return ErrExecutionProtocolConflict
	}
	completed, err := completedExecutionRelease(ctx, c, taskID, attemptID)
	if err != nil {
		return err
	}
	if !completed {
		return ErrExecutionProtocolConflict
	}
	var evidence struct{ turns, completions, claims, handles, released int }
	if err = c.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM execution_turns WHERE attempt_id=?),
 (SELECT count(*) FROM validation_results WHERE id=? OR attempt_id=?),
 (SELECT count(*) FROM capacity_nodes WHERE task_id=? AND attempt_id=?),
 (SELECT count(*) FROM execution_handles WHERE attempt_id=?),
 (SELECT count(*) FROM execution_handles WHERE attempt_id=? AND state=? AND op_id='' AND op_kind='')`,
		attemptID, "completion-"+attemptID, attemptID, taskID, attemptID, attemptID, attemptID, ExecutionHandleReleased).
		Scan(&evidence.turns, &evidence.completions, &evidence.claims, &evidence.handles, &evidence.released); err != nil {
		return err
	}
	if evidence.turns != 0 || evidence.completions != 0 || evidence.claims != 0 || evidence.handles != 1 || evidence.released != 1 {
		return ErrExecutionProtocolConflict
	}
	result, err := c.ExecContext(ctx, `UPDATE task_attempts SET state=? WHERE id=? AND task_id=? AND state=?`, domain.AttemptExecutionFailed, attemptID, taskID, attempt.State)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return ErrExecutionProtocolConflict
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	payload, _ := json.Marshal(map[string]string{"attempt_id": attemptID, "reason": "released_before_execution"})
	if _, err = c.ExecContext(ctx, `INSERT INTO task_events(id,task_id,attempt_id,event_type,payload_json,created_at) VALUES(?,?,?,?,?,?)`, eventID, taskID, attemptID, "attempt.execution_failed", string(payload), now); err != nil {
		return err
	}
	var newer int
	if err = c.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM task_attempts WHERE task_id=? AND attempt_number>?)`, taskID, attempt.Number).Scan(&newer); err != nil {
		return err
	}
	if newer == 0 {
		task, err := getTask(ctx, c, taskID)
		if err != nil {
			return err
		}
		if task.State != domain.TaskFailed && task.TransitionTo(domain.TaskFailed) == nil {
			if _, err = c.ExecContext(ctx, `UPDATE tasks SET state=? WHERE id=?`, domain.TaskFailed, taskID); err != nil {
				return err
			}
			if _, err = c.ExecContext(ctx, `INSERT INTO task_events(id,task_id,attempt_id,event_type,payload_json,created_at) VALUES(?,?,?,?,?,?)`, eventID+"-task", taskID, attemptID, "task.failed", string(payload), now); err != nil {
				return err
			}
		}
	}
	return finish(true)
}
