package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// ResultInvalidReason is the fixed reason recorded for an attempt whose sealed
// result bytes match the seal but fail Controller custody verification.
const ResultInvalidReason = "result_invalid"

// QueueInvalidResult records the terminal failure of an attempt whose settled
// seal was refused by Controller custody as invalid (a deterministic verdict on
// the sealed bytes, never a read error or a timeout). It uses the failed-turn
// path: the attempt becomes EXECUTION_FAILED and the task FAILED in the same
// transaction (so an explicit retry creates a new attempt), the worker stop is
// requested through the revision fence, and the maintenance loop releases
// capacity once the stop is proven. It never repeats a worker or platform
// mutation itself and is idempotent for the same seal.
func (s *Store) QueueInvalidResult(ctx context.Context, task, attempt string) (ExecutionMaintenance, error) {
	c, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return ExecutionMaintenance{}, err
	}
	defer finish(false)
	in, err := readExecutionInput(ctx, c, task, attempt)
	if err != nil {
		return ExecutionMaintenance{}, ErrExecutionProtocolConflict
	}
	old, err := readMaintenance(ctx, c, "task_id=? AND attempt_id=?", task, attempt)
	if err == nil {
		if in.Sealed != nil {
			if expected := resultInvalidRequestKey(in.Sealed.SealID); old.RequestKey == expected {
				return old, nil
			}
		}
		return old, ErrExecutionProtocolConflict
	}
	if !errors.Is(err, ErrExecutionProtocolNotFound) {
		return old, err
	}
	if in.CancelRequested || in.Sealed == nil || in.SealID != in.Sealed.SealID || in.CustodyReference != "" {
		return ExecutionMaintenance{}, ErrExecutionProtocolConflict
	}
	m := ExecutionMaintenance{ID: newStoreID("failure"), TaskID: task, AttemptID: attempt, RequestKey: resultInvalidRequestKey(in.Sealed.SealID), Outcome: "EXECUTION_FAILED", State: "REQUESTED", CleanupState: "PENDING"}
	if err = s.insertMaintenance(ctx, c, &m); err != nil {
		return m, err
	}
	if err = settleMaintenanceTerminal(ctx, c, &m, false); err != nil {
		return m, err
	}
	payload, _ := json.Marshal(map[string]string{"reason": ResultInvalidReason, "maintenance_id": m.ID, "seal_id": in.Sealed.SealID, "artifact_sha256": in.Sealed.Artifact.SHA256})
	if _, err = c.ExecContext(ctx, `INSERT INTO task_events(id,task_id,attempt_id,event_type,payload_json,created_at) VALUES(?,?,?,'attempt.result_invalid',?,?)`, m.ID+"-result-invalid", task, attempt, string(payload), time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return m, err
	}
	if err = finish(true); err != nil {
		return m, err
	}
	return m, nil
}

// resultInvalidRequestKey is the idempotency key of the terminal maintenance
// for one seal: "result_invalid-<seal id>".
func resultInvalidRequestKey(sealID string) string {
	return ResultInvalidReason + "-" + sealID
}
