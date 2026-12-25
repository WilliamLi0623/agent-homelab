package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// ValidateBindingTail requires the lineage marker to name a successful final
// issuance for this exact binding, generation, VMID and pending operation.
func (s *Store) ValidateBindingTail(ctx context.Context, expect BindingTuple) error {
	current, err := s.ReadBindingTuple(ctx, expect.ID)
	if err != nil {
		return err
	}
	if current != expect {
		return ErrIssuanceConflict
	}
	return validateBindingTail(ctx, s.db, current)
}

func validateBindingTail(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, tuple BindingTuple) error {
	if tuple.ForeignWrite {
		return ErrIssuanceQuarantined
	}
	if tuple.OpID != "" || tuple.TailOpID == "" {
		return ErrIssuanceInvalid
	}
	kind := map[string]string{"start": "start", "stop": "stop", "delete": "destroy"}[tuple.PendingOperation]
	if kind == "" {
		return ErrIssuanceInvalid
	}
	var found bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM session_op_settlements WHERE op_id=? AND table_name='session_runtime_bindings' AND row_id=? AND row_generation=? AND vmid=? AND kind=? AND outcome='succeeded' AND settled_revision<?)`, tuple.TailOpID, tuple.ID, tuple.Generation, tuple.VMID, kind, tuple.Revision).Scan(&found)
	if err != nil {
		return err
	}
	if !found {
		return ErrIssuanceInvalid
	}
	return nil
}

// FinishBindingTail ends only an exact successful tail; it cannot establish
// success from guest status or use a settlement from an earlier generation.
func (s *Store) FinishBindingTail(ctx context.Context, expect BindingTuple, newState string, now time.Time) (BindingTuple, error) {
	if now.IsZero() {
		return BindingTuple{}, ErrIssuanceInvalid
	}
	if (expect.PendingOperation == "start" && newState != "READY") || (expect.PendingOperation == "stop" && newState != "STOPPED") || (expect.PendingOperation == "delete" && newState != "DELETED") {
		return BindingTuple{}, ErrIssuanceInvalid
	}
	conn, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return BindingTuple{}, err
	}
	defer finish(false)
	current, err := readBindingTupleConn(ctx, conn, expect.ID)
	if err != nil {
		return BindingTuple{}, err
	}
	if current != expect {
		return BindingTuple{}, ErrIssuanceConflict
	}
	if err := validateBindingTail(ctx, conn, current); err != nil {
		return BindingTuple{}, err
	}
	if current.PendingOperation == "delete" {
		if _, err := conn.ExecContext(ctx, `INSERT INTO session_runtime_binding_history(runtime_binding_id,session_id,epoch_id,runtime_id,vmid,generation,final_state,created_at,deleted_at) SELECT id,session_id,epoch_id,runtime_id,vmid,generation,'DELETED',created_at,? FROM session_runtime_bindings WHERE id=? AND revision=?`, formatSessionTime(now), current.ID, current.Revision); err != nil {
			return BindingTuple{}, fmt.Errorf("archive deletion tail: %w", err)
		}
		result, err := conn.ExecContext(ctx, `UPDATE sessions SET workspace_volume_id=NULL,revision=revision+1,updated_at=? WHERE id=? AND foreign_write=0`, formatSessionTime(now), current.SessionID)
		if err != nil {
			return BindingTuple{}, err
		}
		rows, err := result.RowsAffected()
		if err != nil {
			return BindingTuple{}, err
		}
		if rows != 1 {
			return BindingTuple{}, ErrIssuanceQuarantined
		}
	}
	result, err := conn.ExecContext(ctx, `UPDATE session_runtime_bindings SET state=?,pending_operation='',tail_op_id=NULL,revision=revision+1,updated_at=?,stopped_at=CASE WHEN ?='STOPPED' THEN ? ELSE stopped_at END,stopped_revision=CASE WHEN ?='STOPPED' THEN revision+1 ELSE stopped_revision END WHERE id=? AND revision=? AND foreign_write=0 AND pending_op_id IS NULL AND tail_op_id=?`, newState, formatSessionTime(now), newState, formatSessionTime(now), newState, current.ID, current.Revision, current.TailOpID)
	if err != nil {
		return BindingTuple{}, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return BindingTuple{}, err
	}
	if n != 1 {
		return BindingTuple{}, ErrIssuanceConflict
	}
	var clearedLogin *OwnedSessionLogin
	if newState == "STOPPED" {
		clearedLogin, err = s.clearOwnedLoginAfterStop(ctx, conn, current, current.TailOpID, now)
		if err != nil {
			return BindingTuple{}, err
		}
	}
	if err := finish(true); err != nil {
		return BindingTuple{}, err
	}
	s.forgetOwnedSessionLogin(clearedLogin)
	current.State, current.PendingOperation, current.TailOpID = newState, "", ""
	current.Revision++
	return current, nil
}

// SuccessfulReplacementConfigOp names the unique config settlement consumed
// by StartReplacedGeneration's own full-tuple transaction.
func (s *Store) SuccessfulReplacementConfigOp(ctx context.Context, tuple ReplacementTuple) (string, error) {

	var op string
	err := s.db.QueryRowContext(ctx, `SELECT op_id FROM session_op_settlements WHERE table_name='session_runtime_replacements' AND row_id=? AND row_generation=? AND vmid=? AND kind='config' AND outcome='succeeded'`, tuple.RuntimeBindingID, tuple.TargetGeneration, tuple.TargetVMID).Scan(&op)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrIssuanceInvalid
	}
	return op, err
}

// SuccessfulBindingConfigOp returns the succeeded config op id for a binding
// generation, or ErrIssuanceInvalid when none is recorded. Continuations use
// it to distinguish a settled config (open the never-sent start) from a
// config that was never sent.
func (s *Store) SuccessfulBindingConfigOp(ctx context.Context, tuple BindingTuple) (string, error) {
	var op string
	err := s.db.QueryRowContext(ctx, `SELECT op_id FROM session_op_settlements WHERE table_name='session_runtime_bindings' AND row_id=? AND row_generation=? AND vmid=? AND kind='config' AND outcome='succeeded'`, tuple.ID, tuple.Generation, tuple.VMID).Scan(&op)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrIssuanceInvalid
	}
	return op, err
}

func (s *Store) ReplacementKindSucceeded(ctx context.Context, tuple ReplacementTuple, kind string) (bool, error) {
	vmid := tuple.TargetVMID
	if kind == "destroy" {
		vmid = tuple.VMID
	}
	var found bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM session_op_settlements WHERE table_name='session_runtime_replacements' AND row_id=? AND row_generation=? AND vmid=? AND kind=? AND outcome='succeeded')`, tuple.RuntimeBindingID, tuple.TargetGeneration, vmid, kind).Scan(&found)
	return found, err
}

// ReplacementKindUnsuccessful reports whether the ledger proves that every
// settled issuance of kind was rejected or failed. No ledger row is not proof:
// an issuance from before the ledger may still have taken effect.
func (s *Store) ReplacementKindUnsuccessful(ctx context.Context, tuple ReplacementTuple, kind string) (bool, error) {
	vmid := tuple.TargetVMID
	if kind == "destroy" {
		vmid = tuple.VMID
	}
	var settled, succeeded int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(CASE WHEN outcome='succeeded' THEN 1 ELSE 0 END), 0) FROM session_op_settlements WHERE table_name='session_runtime_replacements' AND row_id=? AND row_generation=? AND vmid=? AND kind=?`, tuple.RuntimeBindingID, tuple.TargetGeneration, vmid, kind).Scan(&settled, &succeeded)
	return err == nil && settled > 0 && succeeded == 0, err
}
