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
	if from == "START" && to == "READY" {
		claim, err := s.GetCapacityClaim(ctx, task, attempt)
		if err != nil {
			return err
		}
		return s.RecordCapacityReady(ctx, claim)
	}
	if from != "CLONE" || to != "CLONED" {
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

// ClearRefusedCapacityAdmission repairs only a legacy orphan RESERVED row:
// no clone admission or execution/release effect is attributable to that row.
// Orphan CLONE is unresolved; current definitive refusals use RefuseCapacityClaim.
func (s *Store) ClearRefusedCapacityAdmission(ctx context.Context, task, attempt string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM execution_capacity_admissions
 WHERE task_id=? AND attempt_id=? AND phase='RESERVED'
 AND NOT EXISTS(SELECT 1 FROM capacity_nodes WHERE task_id=? AND attempt_id=?)
 AND NOT EXISTS(SELECT 1 FROM execution_handles WHERE attempt_id=?)
 AND NOT EXISTS(SELECT 1 FROM execution_turns WHERE attempt_id=?)
 AND NOT EXISTS(SELECT 1 FROM release_progress WHERE task_id=? AND attempt_id=?)
 AND NOT EXISTS(SELECT 1 FROM execution_maintenance WHERE task_id=? AND attempt_id=?)`, task, attempt, task, attempt, attempt, attempt, task, attempt, task, attempt)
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

// RecordCapacityReady records either the original acknowledged start or an
// attributable readback of that same owned running worker. Both local outcome
// records commit together; a failed checkpoint leaves START unresolved.
func (s *Store) RecordCapacityReady(ctx context.Context, expected CapacityClaim) error {
	c, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return err
	}
	defer finish(false)
	if err = matchCapacityAdmission(ctx, c, expected, "START"); err != nil {
		return err
	}
	if expected.State != CapacityCreating && expected.State != CapacityClaimed && expected.State != CapacityUnknown {
		return ErrCapacityClaimConflict
	}
	if s.capacityStateUpdateHook != nil {
		if err = s.capacityStateUpdateHook(ctx, expected.TaskID, expected.AttemptID, CapacityClaimed); err != nil {
			return err
		}
	}
	if _, err = c.ExecContext(ctx, `UPDATE capacity_nodes SET state='CLAIMED' WHERE id=?`, expected.ID); err != nil {
		return err
	}
	if _, err = c.ExecContext(ctx, `UPDATE execution_capacity_admissions SET phase='READY' WHERE task_id=? AND attempt_id=? AND phase='START'`, expected.TaskID, expected.AttemptID); err != nil {
		return err
	}
	return finish(true)
}

// RecordCapacityStartFailed records that an admitted START did not leave a
// running worker: either the start was definitely refused (typed platform
// refusal, recorded by the provisioning owner with the claim still CREATING),
// or an attributable read-back observed the owned guest stopped after an
// unproven start (claim CREATING or UNKNOWN). The claim returns to CLAIMED with
// admission phase START_FAILED. That phase never admits another START
// (BeginCapacityMutation requires CLONED) and is never READY; cancellation
// settles it like CLONED, so the cloned guest goes through the normal release
// path. Nothing external is inferred or replayed here.
func (s *Store) RecordCapacityStartFailed(ctx context.Context, expected CapacityClaim) error {
	if expected.State != CapacityCreating && expected.State != CapacityUnknown {
		return ErrCapacityClaimConflict
	}
	c, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return err
	}
	defer finish(false)
	if err = matchCapacityAdmission(ctx, c, expected, "START"); err != nil {
		return err
	}
	if s.capacityStateUpdateHook != nil {
		if err = s.capacityStateUpdateHook(ctx, expected.TaskID, expected.AttemptID, CapacityClaimed); err != nil {
			return err
		}
	}
	if _, err = c.ExecContext(ctx, `UPDATE capacity_nodes SET state='CLAIMED' WHERE id=?`, expected.ID); err != nil {
		return err
	}
	if _, err = c.ExecContext(ctx, `UPDATE execution_capacity_admissions SET phase='START_FAILED' WHERE task_id=? AND attempt_id=? AND phase='START'`, expected.TaskID, expected.AttemptID); err != nil {
		return err
	}
	return finish(true)
}

// A durable REFUSED phase records a definite pre-effect refusal. If local
// deletion fails, restart may finish it without inferring an external outcome.
func (s *Store) RefuseCapacityClaim(ctx context.Context, expected CapacityClaim) error {
	c, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return err
	}
	defer finish(false)
	phase := "RESERVED"
	if expected.State == CapacityCreating {
		phase = "CLONE"
	} else if expected.State != CapacityClaimed {
		return ErrCapacityClaimConflict
	}
	if err = matchCapacityAdmission(ctx, c, expected, phase); err != nil {
		return err
	}
	if _, err = c.ExecContext(ctx, `UPDATE execution_capacity_admissions SET phase='REFUSED' WHERE task_id=? AND attempt_id=? AND phase=?`, expected.TaskID, expected.AttemptID, phase); err != nil {
		return err
	}
	if err = finish(true); err != nil {
		return err
	}
	return s.DeleteRefusedCapacityClaim(ctx, expected)
}
func (s *Store) DeleteRefusedCapacityClaim(ctx context.Context, expected CapacityClaim) error {
	c, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return err
	}
	defer finish(false)
	if err = matchCapacityAdmission(ctx, c, expected, "REFUSED"); err != nil {
		return err
	}
	if expected.State != CapacityClaimed && expected.State != CapacityCreating {
		return ErrCapacityClaimConflict
	}
	if _, err = c.ExecContext(ctx, `DELETE FROM capacity_nodes WHERE id=?`, expected.ID); err != nil {
		return err
	}
	if _, err = c.ExecContext(ctx, `DELETE FROM execution_capacity_admissions WHERE task_id=? AND attempt_id=? AND phase='REFUSED'`, expected.TaskID, expected.AttemptID); err != nil {
		return err
	}
	return finish(true)
}
func matchCapacityAdmission(ctx context.Context, c *sql.Conn, expected CapacityClaim, phase string) error {
	var matches int
	err := c.QueryRowContext(ctx, `SELECT count(*) FROM capacity_nodes n JOIN execution_capacity_admissions a ON a.task_id=n.task_id AND a.attempt_id=n.attempt_id WHERE n.id=? AND n.task_id=? AND n.attempt_id=? AND n.vmid=? AND n.generation=? AND n.state=? AND a.phase=?`, expected.ID, expected.TaskID, expected.AttemptID, expected.VMID, expected.Generation, expected.State, phase).Scan(&matches)
	if err != nil {
		return err
	}
	if matches != 1 {
		return ErrCapacityClaimConflict
	}
	return nil
}
