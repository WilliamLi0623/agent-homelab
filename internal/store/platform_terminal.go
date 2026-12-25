package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

const platformTerminalEvent = "execution.platform_terminal"

// platformTerminalMarker is the durable platform-terminal proof of one attempt:
// the platform's own record said that exactly this Job failed and that none of
// its Pods can still run. It is one append-only task event, so it can be
// neither duplicated nor deleted; its payload is checked again on every use.
// Reason is the platform's condition reason and is informational only.
type platformTerminalMarker struct {
	AttemptID  string `json:"attempt_id"`
	HandleID   string `json:"handle_id"`
	JobID      string `json:"job_id"`
	JobUID     string `json:"job_uid"`
	SpecSHA256 string `json:"spec_sha256"`
	Reason     string `json:"reason"`
}

func platformTerminalID(attempt string) string { return "platform-terminal-" + attempt }

// readPlatformTerminal is the single reader of the marker. present reports a
// row under the marker's identity; valid additionally requires it to bind the
// attempt's current input and execution handle. An invalid row is no proof.
func readPlatformTerminal(ctx context.Context, q protocolQuery, task, attempt string) (present, valid bool, err error) {
	var eventTask, eventAttempt, eventType, payload string
	err = q.QueryRowContext(ctx, `SELECT task_id,COALESCE(attempt_id,''),event_type,payload_json FROM task_events WHERE id=?`, platformTerminalID(attempt)).Scan(&eventTask, &eventAttempt, &eventType, &payload)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	var marker platformTerminalMarker
	if eventTask != task || eventAttempt != attempt || eventType != platformTerminalEvent || wp.DecodeCanonical([]byte(payload), &marker) != nil || marker.AttemptID != attempt {
		return true, false, nil
	}
	in, err := readExecutionInput(ctx, q, task, attempt)
	if err != nil {
		return true, false, err
	}
	h, err := protocolHandle(ctx, q, attempt)
	if err != nil {
		return true, false, err
	}
	valid = in.JobID != "" && in.Binding.JobUID != "" &&
		marker.JobID == in.JobID && marker.JobUID == in.Binding.JobUID && marker.SpecSHA256 == in.Binding.SpecSHA256 &&
		marker.HandleID == h.ID && h.ExternalID == in.JobID
	return true, valid, nil
}

// RecordPlatformTerminal records that the attempt's original Job failed on the
// platform and that no Pod of it can still run, together with everything that
// follows from it, in one transaction. Its caller must have read that from the
// platform for exactly the observed input; the store cannot check it.
//
// Maintenance that waits for a worker settles with its own recorded outcome.
// Without maintenance the attempt becomes EXECUTION_FAILED, also when its turn
// succeeded: the result was not retained and is lost. Turn, seal and stop
// evidence stays as it is, nothing is sent, and no attempt is started. The
// revision fence refuses every later turn, seal and custody write.
//
// marked reports that a valid marker and its effects are durable, now or from
// an earlier call. marked=false without an error means that the maintenance was
// already settled by another proof. On an error nothing was written.
func (s *Store) RecordPlatformTerminal(ctx context.Context, observed ExecutionInput, reason string) (m ExecutionMaintenance, marked bool, err error) {
	task, attempt := observed.Spec.TaskID, observed.Spec.AttemptID
	c, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return m, false, err
	}
	defer finish(false)
	in, err := readExecutionInput(ctx, c, task, attempt)
	if err != nil {
		return m, false, err
	}
	if in.JobID == "" || in.Binding.JobUID == "" || in.JobID != observed.JobID || in.Binding.JobUID != observed.Binding.JobUID || in.Binding.SpecSHA256 != observed.Binding.SpecSHA256 {
		return m, false, ErrExecutionProtocolConflict
	}
	m, err = readMaintenance(ctx, c, "task_id=? AND attempt_id=?", task, attempt)
	exists := err == nil
	if err != nil && !errors.Is(err, ErrExecutionProtocolNotFound) {
		return m, false, err
	}
	// The marker is checked before the handle: a replay after the release
	// admission still finds its own proof.
	present, valid, err := readPlatformTerminal(ctx, c, task, attempt)
	if err != nil {
		return m, false, err
	}
	if present {
		if !valid || !exists || m.State != "SETTLED" {
			return m, false, ErrExecutionProtocolConflict
		}
		return m, true, nil
	}
	if exists && m.State == "SETTLED" {
		return m, false, nil
	}
	h, err := protocolHandle(ctx, c, attempt)
	if err != nil {
		return m, false, err
	}
	if h.ExternalID != in.JobID || h.State == ExecutionHandleReleased || h.OperationKind == ExecutionOperationRelease || h.OperationKind == ExecutionOperationCancel || h.OperationKind == ExecutionOperationCreate {
		return m, false, ErrExecutionProtocolConflict
	}
	if exists {
		if !in.CancelRequested || in.CancellationID != m.ID || in.Revision != m.Revision || !maintenanceBindingExtends(m.Binding, in.Binding) {
			return m, false, ErrExecutionProtocolConflict
		}
		if h.OperationID != "" && (h.OperationID != m.OriginalOperationID || h.OperationKind != m.OriginalOperationKind) {
			return m, false, ErrExecutionProtocolConflict
		}
	} else {
		if err = platformTerminalAdmits(ctx, c, in, observed, h); err != nil {
			return m, false, err
		}
		m = ExecutionMaintenance{ID: newStoreID("failure"), TaskID: task, AttemptID: attempt, RequestKey: platformTerminalID(attempt), Outcome: "EXECUTION_FAILED", State: "REQUESTED", CleanupState: "PENDING"}
		if err = s.insertMaintenance(ctx, c, &m); err != nil {
			return m, false, err
		}
	}
	if !wp.ValidID(reason) {
		reason = ""
	}
	payload, _ := json.Marshal(platformTerminalMarker{AttemptID: attempt, HandleID: h.ID, JobID: in.JobID, JobUID: in.Binding.JobUID, SpecSHA256: in.Binding.SpecSHA256, Reason: reason})
	if _, err = c.ExecContext(ctx, `INSERT INTO task_events(id,task_id,attempt_id,event_type,payload_json,created_at) VALUES(?,?,?,?,?,?)`, platformTerminalID(attempt), task, attempt, platformTerminalEvent, string(payload), time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return m, false, err
	}
	state := "FAILED"
	if m.Outcome == "CANCELLED" {
		state = "CANCELLED"
	}
	if _, err = c.ExecContext(ctx, `UPDATE execution_handles SET state=?,op_id='',op_kind='' WHERE id=? AND op_id=?`, state, h.ID, h.OperationID); err != nil {
		return m, false, err
	}
	if err = settleMaintenanceTerminal(ctx, c, &m, true); err != nil {
		return m, false, err
	}
	// A failed turn recorded its outcome earlier; only its cleanup was waiting.
	if _, err = c.ExecContext(ctx, `UPDATE execution_maintenance SET state='SETTLED' WHERE id=?`, m.ID); err != nil {
		return m, false, err
	}
	if err = finish(true); err != nil {
		return m, false, err
	}
	m.State = "SETTLED"
	return m, true, nil
}

// platformTerminalAdmits checks an attempt without maintenance: it is exactly
// the one the proof was taken for, nothing of its result is retained, its
// worker reported no failure of its own, and any open operation is one that
// the lost worker can no longer answer.
func platformTerminalAdmits(ctx context.Context, c *sql.Conn, in, observed ExecutionInput, h ExecutionHandle) error {
	task, attempt := in.Spec.TaskID, in.Spec.AttemptID
	if in.CancelRequested || in.CustodyReference != "" || in.Revision != observed.Revision || in.SealID != observed.SealID || (in.Sealed == nil) != (observed.Sealed == nil) {
		return ErrExecutionProtocolConflict
	}
	var completed int
	if err := c.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM validation_results WHERE id=?)`, "completion-"+attempt).Scan(&completed); err != nil {
		return err
	}
	if completed != 0 {
		return ErrExecutionProtocolConflict
	}
	turnID := ""
	if in.Revision > 0 {
		turn, err := readExecutionTurn(ctx, c, task, attempt, in.Revision)
		if err != nil {
			return err
		}
		if turn.State == wp.Failed {
			return ErrExecutionProtocolConflict
		}
		turnID = turn.Request.OperationID
	}
	a, err := getAttempt(ctx, c, task, attempt)
	if err != nil {
		return err
	}
	if a.State == domain.AttemptUnknown {
		return ErrAttemptRequiresReconciliation
	}
	if a.State == domain.AttemptCompleted || isTerminalAttemptStateExceptCompleted(a.State) {
		return ErrExecutionProtocolConflict
	}
	switch {
	case h.OperationID == "", h.OperationKind == ExecutionOperationObserve:
	case h.OperationKind == ExecutionOperationMessage && h.OperationID == turnID:
	case h.OperationKind == ExecutionOperationSeal && h.OperationID == in.SealID:
	default:
		return ErrExecutionProtocolConflict
	}
	return nil
}
