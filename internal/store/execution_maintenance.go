package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

func (s *Store) BeginMaintenanceStop(ctx context.Context, id string) (wp.StopRequest, bool, error) {
	c, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return wp.StopRequest{}, false, err
	}
	defer finish(false)
	m, err := readMaintenance(ctx, c, "id=?", id)
	if err != nil {
		return wp.StopRequest{}, false, err
	}
	if m.StopRequest != nil {
		return *m.StopRequest, false, nil
	}
	if m.State != "REQUESTED" {
		return wp.StopRequest{}, false, ErrExecutionProtocolConflict
	}
	in, err := readExecutionInput(ctx, c, m.TaskID, m.AttemptID)
	if err != nil || !in.CancelRequested || in.CancellationID != id || in.Revision != m.Revision || in.Binding.Validate() != nil || !maintenanceBindingExtends(m.Binding, in.Binding) {
		return wp.StopRequest{}, false, ErrExecutionProtocolConflict
	}
	req := wp.StopRequest{Version: wp.Version, Binding: in.Binding, OperationID: id, PreviousRevision: m.PreviousRevision, Revision: m.Revision}
	if req.Validate() != nil {
		return req, false, ErrExecutionProtocol
	}
	raw, _ := json.Marshal(req)
	binding, _ := json.Marshal(in.Binding)
	if _, err = c.ExecContext(ctx, `UPDATE execution_maintenance SET stop_request_json=?,binding_json=?,state='SUBMITTING' WHERE id=? AND state='REQUESTED' AND stop_request_json=''`, string(raw), string(binding), id); err != nil {
		return req, false, err
	}
	if err = finish(true); err != nil {
		return req, false, err
	}
	return req, true, nil
}
func (s *Store) MarkMaintenanceUnknown(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE execution_maintenance SET state='UNKNOWN' WHERE id=? AND state='SUBMITTING'`, id)
	return err
}

func (s *Store) RecordMaintenanceQuiescence(ctx context.Context, id string, receipt wp.StopReceipt) error {
	c, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return err
	}
	defer finish(false)
	m, err := readMaintenance(ctx, c, "id=?", id)
	if err != nil {
		return err
	}
	if m.StopRequest == nil || receipt.ValidateFor(*m.StopRequest) != nil || receipt.State != wp.StopQuiescent {
		return ErrExecutionProtocolConflict
	}
	if m.StopReceipt != nil {
		if *m.StopReceipt == receipt {
			return nil
		}
		return ErrExecutionProtocolConflict
	}
	in, err := readExecutionInput(ctx, c, m.TaskID, m.AttemptID)
	if err != nil || !in.CancelRequested || in.CancellationID != id || in.Revision != m.Revision || in.Binding != receipt.Binding {
		return ErrExecutionProtocolConflict
	}
	h, err := protocolHandle(ctx, c, m.AttemptID)
	if err != nil {
		return err
	}
	if h.State == ExecutionHandleReleased || h.OperationKind == ExecutionOperationRelease {
		return ErrExecutionProtocolConflict
	}
	if h.OperationID != "" && (h.OperationID != m.OriginalOperationID || h.OperationKind != m.OriginalOperationKind) {
		return ErrExecutionProtocolConflict
	}
	if h.ExternalID != in.JobID {
		return ErrExecutionProtocolConflict
	}
	// This is explicit cancellation settlement, not inference that the prior
	// turn or seal succeeded. The original intent identity remains in the ledger.
	if _, err = c.ExecContext(ctx, `UPDATE execution_handles SET state='CANCELLED',op_id='',op_kind='' WHERE id=? AND op_id=?`, h.ID, h.OperationID); err != nil {
		return err
	}
	raw, _ := json.Marshal(receipt)
	m.State = "QUIESCENT"
	if _, err = c.ExecContext(ctx, `UPDATE execution_maintenance SET stop_receipt_json=?,state='QUIESCENT' WHERE id=?`, string(raw), id); err != nil {
		return err
	}
	if err = settleMaintenanceTerminal(ctx, c, &m, true); err != nil {
		return err
	}
	if _, err = c.ExecContext(ctx, `UPDATE execution_maintenance SET state='SETTLED' WHERE id=?`, id); err != nil {
		return err
	}
	return finish(true)
}

// SettleNeverStarted uses ledger evidence, never Job-name guessing. A capacity
// reservation with no clone admission is local; an unresolved external CREATE
// or capacity operation remains pending until its own evidence is recorded.
func (s *Store) SettleNeverStarted(ctx context.Context, id string) (bool, error) {
	c, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return false, err
	}
	defer finish(false)
	m, err := readMaintenance(ctx, c, "id=?", id)
	if err != nil {
		return false, err
	}
	if m.State == "SETTLED" {
		return true, nil
	}
	in, err := readExecutionInput(ctx, c, m.TaskID, m.AttemptID)
	if err != nil {
		return false, err
	}
	if !in.CancelRequested || in.CancellationID != id || in.Revision != m.Revision {
		return false, ErrExecutionProtocolConflict
	}
	var turns int
	if err = c.QueryRowContext(ctx, `SELECT count(*) FROM execution_turns WHERE attempt_id=?`, m.AttemptID).Scan(&turns); err != nil {
		return false, err
	}
	if turns != 0 {
		return false, nil
	}
	var state, op string
	err = c.QueryRowContext(ctx, `SELECT state,op_id FROM execution_handles WHERE attempt_id=?`, m.AttemptID).Scan(&state, &op)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if err == nil && (state == ExecutionHandleUnknown || op != "") {
		return false, nil
	}
	if err == nil && state != ExecutionHandleReleased && (in.Binding.JobUID == "" || in.JobID == "") {
		return false, nil
	}
	var capacityState string
	err = c.QueryRowContext(ctx, `SELECT state FROM capacity_nodes WHERE task_id=? AND attempt_id=?`, m.TaskID, m.AttemptID).Scan(&capacityState)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if err == nil {
		var phase string
		e := c.QueryRowContext(ctx, `SELECT phase FROM execution_capacity_admissions WHERE task_id=? AND attempt_id=?`, m.TaskID, m.AttemptID).Scan(&phase)
		if e == nil && state == "" && ((phase == "RESERVED" && (capacityState == CapacityClaimed || capacityState == CapacityUnknown)) || (phase == "REFUSED" && (capacityState == CapacityClaimed || capacityState == CapacityCreating))) {
			// RESERVED proves no clone admission; REFUSED records a definite
			// refusal. Delete both local records under the admission writer lock.
			if _, err = c.ExecContext(ctx, `DELETE FROM capacity_nodes WHERE task_id=? AND attempt_id=?`, m.TaskID, m.AttemptID); err != nil {
				return false, err
			}
			if _, err = c.ExecContext(ctx, `DELETE FROM execution_capacity_admissions WHERE task_id=? AND attempt_id=?`, m.TaskID, m.AttemptID); err != nil {
				return false, err
			}
		} else if e != nil || (phase != "CLONED" && phase != "READY" && !(phase == "START_FAILED" && capacityState == CapacityClaimed)) || capacityState == CapacityUnknown {
			// Not settleable here. START_FAILED (a recorded start refusal or a
			// stopped read-back of the owned clone, claim CLAIMED) is accepted
			// like CLONED: the worker never ran an execution and goes through
			// the normal release path.
			return false, nil
		} else if capacityState == CapacityCreating && phase == "CLONED" {
			if _, err = c.ExecContext(ctx, `UPDATE capacity_nodes SET state='CLAIMED' WHERE task_id=? AND attempt_id=? AND state='CREATING'`, m.TaskID, m.AttemptID); err != nil {
				return false, err
			}
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		// A missing claim is not absence of an admitted capacity effect. Only
		// an orphan RESERVED row proves that no clone was ever admitted.
		var phase string
		e := c.QueryRowContext(ctx, `SELECT phase FROM execution_capacity_admissions WHERE task_id=? AND attempt_id=?`, m.TaskID, m.AttemptID).Scan(&phase)
		if e == nil {
			if phase != "RESERVED" || state != "" {
				return false, nil
			}
			if _, e = c.ExecContext(ctx, `DELETE FROM execution_capacity_admissions WHERE task_id=? AND attempt_id=? AND phase='RESERVED'`, m.TaskID, m.AttemptID); e != nil {
				return false, e
			}
		} else if !errors.Is(e, sql.ErrNoRows) {
			return false, e
		}
	}
	if err = settleMaintenanceTerminal(ctx, c, &m, true); err != nil {
		return false, err
	}
	if err = finish(true); err != nil {
		return false, err
	}
	return true, nil
}

// QueueFailedTurn only trusts the current immutable failed receipt. It records
// business failure immediately and keeps cleanup selectable until quiescence.
func (s *Store) QueueFailedTurn(ctx context.Context, task, attempt string) (ExecutionMaintenance, error) {
	c, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return ExecutionMaintenance{}, err
	}
	defer finish(false)
	old, err := readMaintenance(ctx, c, "task_id=? AND attempt_id=?", task, attempt)
	if err == nil {
		return old, nil
	}
	if !errors.Is(err, ErrExecutionProtocolNotFound) {
		return old, err
	}
	in, err := readExecutionInput(ctx, c, task, attempt)
	if err != nil || in.CancelRequested {
		return old, ErrExecutionProtocolConflict
	}
	turn, err := readExecutionTurn(ctx, c, task, attempt, in.Revision)
	if err != nil || turn.State != wp.Failed || turn.Receipt == nil || turn.Receipt.ValidateFor(in.Binding, in.Revision, turn.Request.OperationID) != nil {
		return old, ErrExecutionProtocolConflict
	}
	outcome := "EXECUTION_FAILED"
	if turn.Receipt.ErrorCode == "validation_failed" {
		outcome = "VALIDATION_FAILED"
	}
	m := ExecutionMaintenance{ID: newStoreID("failure"), TaskID: task, AttemptID: attempt, RequestKey: "failure-" + turn.Request.OperationID, Outcome: outcome, State: "REQUESTED", CleanupState: "PENDING"}
	if err = s.insertMaintenance(ctx, c, &m); err != nil {
		return m, err
	}
	if err = settleMaintenanceTerminal(ctx, c, &m, false); err != nil {
		return m, err
	}
	if err = finish(true); err != nil {
		return m, err
	}
	return m, nil
}

func (s *Store) MaintenanceAllowsRelease(ctx context.Context, task, attempt string) error {
	return maintenanceAllowsReleaseQuery(ctx, s.db, task, attempt)
}

// The same proof predicate is used at the external cleanup's durable acquire,
// inside its writer transaction, as well as by the optional early gate.
func maintenanceAllowsReleaseQuery(ctx context.Context, q protocolQuery, task, attempt string) error {
	m, err := readMaintenance(ctx, q, "task_id=? AND attempt_id=?", task, attempt)
	if err != nil {
		return err
	}
	if m.State != "SETTLED" || !m.TerminalRecorded {
		return ErrExecutionProtocolConflict
	}
	in, err := readExecutionInput(ctx, q, task, attempt)
	if err != nil || !in.CancelRequested || in.CancellationID != m.ID || in.Revision != m.Revision {
		return ErrExecutionProtocolConflict
	}
	if m.AbsenceBinding != nil && *m.AbsenceBinding == in.Binding {
		return nil
	}
	if m.StopReceipt != nil && m.StopRequest != nil && m.StopReceipt.ValidateFor(*m.StopRequest) == nil && m.StopReceipt.State == wp.StopQuiescent && m.StopReceipt.Binding == in.Binding {
		return nil
	}
	// The marker binds the Job, not the Pod: a Pod pin that landed after it
	// names a Pod of the same failed Job.
	if _, failed, err := readPlatformTerminal(ctx, q, task, attempt); err != nil {
		return err
	} else if failed {
		return nil
	}
	if _, err = readExecutionTurn(ctx, q, task, attempt, 1); !errors.Is(err, ErrExecutionProtocolNotFound) {
		return ErrExecutionProtocolConflict
	}
	var state, op, kind string
	err = q.QueryRowContext(ctx, `SELECT state,op_id,op_kind FROM execution_handles WHERE attempt_id=?`, attempt).Scan(&state, &op, &kind)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if (state == ExecutionHandleUnknown || op != "") && kind != ExecutionOperationRelease {
		return ErrExecutionProtocolConflict
	}
	return nil
}

// Pending maintenance blocks every fresh external operation. Settled matching
// proof grants cleanup only; it never reopens model execution or observation.
func checkCleanupAcquire(ctx context.Context, q protocolQuery, attempt, kind string) error {
	m, err := readMaintenance(ctx, q, "attempt_id=?", attempt)
	if err == nil {
		if kind != ExecutionOperationCancel && kind != ExecutionOperationRelease {
			return ErrCancellationRequested
		}
		if err = maintenanceAllowsReleaseQuery(ctx, q, m.TaskID, attempt); err != nil {
			return ErrCancellationRequested
		}
		return nil
	}
	if !errors.Is(err, ErrExecutionProtocolNotFound) {
		return err
	}
	var cancelled int
	if err = q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM execution_inputs WHERE attempt_id=? AND cancel_requested=1)`, attempt).Scan(&cancelled); err != nil {
		return err
	}
	if cancelled != 0 {
		return ErrCancellationRequested
	}
	return nil
}

// Cleanup already acquired is the winner. A later new cancellation is refused
// without modifying its revision/flag; replay of an existing cancellation is
// handled before reaching this check. This preserves a lost cleanup ACK's owner.
func rejectAdmittedCleanup(ctx context.Context, q protocolQuery, task, attempt string) error {
	var owned int
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM execution_handles WHERE attempt_id=? AND (state='RELEASED' OR (op_id!='' AND op_kind IN ('CANCEL','RELEASE')))) OR EXISTS(SELECT 1 FROM release_progress WHERE task_id=? AND attempt_id=? AND NOT(step='NONE' AND state='PENDING'))`, attempt, task, attempt).Scan(&owned)
	if err != nil {
		return err
	}
	if owned != 0 {
		return ErrCancellationConflict
	}
	return nil
}

// RecordMaintenanceAbsence is the platform-readback settlement path. Its caller
// must have read the original Job as absent and a complete empty owned Pod list.
// It cannot manufacture a worker stop receipt or identify a legacy unknown UID.
func (s *Store) RecordMaintenanceAbsence(ctx context.Context, id string, binding wp.Binding) error {
	if binding.Validate() != nil {
		return ErrExecutionProtocol
	}
	c, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return err
	}
	defer finish(false)
	m, err := readMaintenance(ctx, c, "id=?", id)
	if err != nil {
		return err
	}
	in, err := readExecutionInput(ctx, c, m.TaskID, m.AttemptID)
	if err != nil || !in.CancelRequested || in.CancellationID != id || in.Revision != m.Revision || in.Binding != binding || !maintenanceBindingExtends(m.Binding, binding) {
		return ErrExecutionProtocolConflict
	}
	if m.AbsenceBinding != nil {
		if *m.AbsenceBinding == binding {
			return nil
		}
		return ErrExecutionProtocolConflict
	}
	h, err := protocolHandle(ctx, c, m.AttemptID)
	if err != nil || h.State == ExecutionHandleReleased || h.OperationKind == ExecutionOperationRelease || h.ExternalID != in.JobID {
		return ErrExecutionProtocolConflict
	}
	if h.OperationID != "" && (h.OperationID != m.OriginalOperationID || h.OperationKind != m.OriginalOperationKind) {
		return ErrExecutionProtocolConflict
	}
	if _, err = c.ExecContext(ctx, `UPDATE execution_handles SET state='CANCELLED',op_id='',op_kind='' WHERE id=? AND op_id=?`, h.ID, h.OperationID); err != nil {
		return err
	}
	raw, _ := json.Marshal(binding)
	if _, err = c.ExecContext(ctx, `UPDATE execution_maintenance SET absence_binding_json=?,binding_json=?,state='QUIESCENT' WHERE id=?`, string(raw), string(raw), id); err != nil {
		return err
	}
	if err = settleMaintenanceTerminal(ctx, c, &m, true); err != nil {
		return err
	}
	if _, err = c.ExecContext(ctx, `UPDATE execution_maintenance SET state='SETTLED' WHERE id=?`, id); err != nil {
		return err
	}
	return finish(true)
}

// RecordPreparationFailure settles only a failure before any external execution
// or capacity admission. Once an effect is possible, its own ledger owns recovery.
func (s *Store) RecordPreparationFailure(ctx context.Context, expected wp.Binding) error {
	task, attempt := expected.TaskID, expected.AttemptID
	c, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return err
	}
	defer finish(false)
	in, err := readExecutionInput(ctx, c, task, attempt)
	if err != nil || in.Binding != expected || in.CancelRequested || in.Revision != 0 {
		return ErrExecutionProtocolConflict
	}

	if _, err := readMaintenance(ctx, c, "task_id=? AND attempt_id=?", task, attempt); err == nil {
		return nil
	} else if !errors.Is(err, ErrExecutionProtocolNotFound) {
		return err
	}
	if err = checkExecutionAdmission(ctx, c, task, attempt); err != nil {
		return err
	}
	var effects int
	if err = c.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM capacity_nodes WHERE task_id=? AND attempt_id=?) + (SELECT count(*) FROM execution_handles WHERE attempt_id=?) + (SELECT count(*) FROM execution_capacity_admissions WHERE attempt_id=?)`, task, attempt, attempt, attempt).Scan(&effects); err != nil {
		return err
	}
	if effects != 0 {
		return ErrExecutionProtocolConflict
	}
	m := ExecutionMaintenance{ID: newStoreID("failure"), TaskID: task, AttemptID: attempt, RequestKey: "preparation-" + attempt, Outcome: "EXECUTION_FAILED", State: "REQUESTED", CleanupState: "PENDING"}
	if err = s.insertMaintenance(ctx, c, &m); err != nil {
		return err
	}
	if err = settleMaintenanceTerminal(ctx, c, &m, true); err != nil {
		return err
	}
	if _, err = c.ExecContext(ctx, `UPDATE execution_maintenance SET cleanup_state='DONE' WHERE id=?`, m.ID); err != nil {
		return err
	}
	return finish(true)
}

// RetainLegacyTerminalMaintenance makes old residual resources visible without
// guessing a stop proof or changing any old execution/capacity/release identity.
func (s *Store) RetainLegacyTerminalMaintenance(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO execution_maintenance(id,task_id,attempt_id,request_key,outcome,state,cleanup_state,terminal_recorded)
 SELECT 'legacy-maintenance-'||a.id,a.task_id,a.id,'legacy-'||a.id,a.state,'UNKNOWN','PENDING',1
 FROM task_attempts a WHERE a.state IN ('CANCELLED','PROVIDER_FAILED','EXECUTION_FAILED','VALIDATION_FAILED')
 AND NOT EXISTS(SELECT 1 FROM execution_maintenance m WHERE m.task_id=a.task_id AND m.attempt_id=a.id)
 AND (EXISTS(SELECT 1 FROM capacity_nodes c WHERE c.task_id=a.task_id AND c.attempt_id=a.id)
 OR EXISTS(SELECT 1 FROM release_progress r WHERE r.task_id=a.task_id AND r.attempt_id=a.id AND NOT(r.step='DONE' AND r.state='COMPLETED')))`)
	return err
}
