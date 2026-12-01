package store

import (
	"context"
	"database/sql"
	"errors"
)

// BeginCapacityMutation joins provisioning and cancellation on one database
// writer lock. No caller may submit a clone/start from an earlier preflight.
func (s *Store) BeginCapacityMutation(ctx context.Context, task, attempt, phase string) error {
	if phase != "CLONE" && phase != "START" {
		return ErrCapacityClaimInvalid
	}
	c, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return err
	}
	defer finish(false)
	if err = checkExecutionAdmission(ctx, c, task, attempt); err != nil {
		return err
	}
	var state string
	if err = c.QueryRowContext(ctx, `SELECT state FROM capacity_nodes WHERE task_id=? AND attempt_id=?`, task, attempt).Scan(&state); err != nil {
		return err
	}
	if phase == "CLONE" {
		if state != CapacityClaimed {
			return ErrCapacityClaimConflict
		}
		if s.capacityStateUpdateHook != nil {
			if err = s.capacityStateUpdateHook(ctx, task, attempt, CapacityCreating); err != nil {
				return err
			}
		}
		result, e := c.ExecContext(ctx, `UPDATE execution_capacity_admissions SET phase='CLONE' WHERE task_id=? AND attempt_id=? AND phase='RESERVED'`, task, attempt)
		if e != nil {
			return e
		}
		if n, _ := result.RowsAffected(); n != 1 {
			return ErrCapacityClaimConflict
		}
		if _, err = c.ExecContext(ctx, `UPDATE capacity_nodes SET state='CREATING' WHERE task_id=? AND attempt_id=? AND state='CLAIMED'`, task, attempt); err != nil {
			return err
		}
	} else {
		var old string
		if err = c.QueryRowContext(ctx, `SELECT phase FROM execution_capacity_admissions WHERE attempt_id=? AND task_id=?`, attempt, task).Scan(&old); err != nil || old != "CLONED" || state != CapacityCreating {
			return ErrCapacityClaimConflict
		}
		if _, err = c.ExecContext(ctx, `UPDATE execution_capacity_admissions SET phase='START' WHERE attempt_id=? AND phase='CLONED'`, attempt); err != nil {
			return err
		}
	}
	return finish(true)
}
func (s *Store) RecordCapacityMutation(ctx context.Context, task, attempt, from, to string) error {
	if !(from == "CLONE" && to == "CLONED" || from == "START" && to == "READY") {
		return ErrCapacityClaimInvalid
	}
	result, err := s.db.ExecContext(ctx, `UPDATE execution_capacity_admissions SET phase=? WHERE task_id=? AND attempt_id=? AND phase=?`, to, task, attempt, from)
	if err != nil {
		return err
	}
	n, _ := result.RowsAffected()
	if n != 1 {
		return ErrCapacityClaimConflict
	}
	return nil
}

// A definitive clone refusal permits a new capacity target. Unknown never does.
func (s *Store) ClearRefusedCapacityAdmission(ctx context.Context, task, attempt string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM execution_capacity_admissions WHERE task_id=? AND attempt_id=? AND phase IN ('CLONE','RESERVED') AND NOT EXISTS(SELECT 1 FROM capacity_nodes WHERE task_id=? AND attempt_id=?) AND NOT EXISTS(SELECT 1 FROM release_progress WHERE task_id=? AND attempt_id=?)`, task, attempt, task, attempt, task, attempt)
	return err
}
func (s *Store) CapacityAdmissionPhase(ctx context.Context, task, attempt string) (string, error) {
	var phase string
	err := s.db.QueryRowContext(ctx, `SELECT phase FROM execution_capacity_admissions WHERE task_id=? AND attempt_id=?`, task, attempt).Scan(&phase)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrExecutionProtocolNotFound
	}
	return phase, err
}
