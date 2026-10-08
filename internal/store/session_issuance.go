package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

var (
	// ErrIssuanceConflict indicates a decision tuple mismatch or a lost CAS race; no rows are written.
	ErrIssuanceConflict = errors.New("issuance conflict")
	// ErrIssuanceQuarantined indicates that the binding has foreign_write = 1 and cannot be operated on.
	ErrIssuanceQuarantined = errors.New("issuance quarantined")
	// ErrIssuanceInvalid indicates malformed input (bad kind, invalid evidence shape, invalid outcome, or empty IDs).
	ErrIssuanceInvalid = errors.New("issuance invalid")
)

// newOperationID generates a 128-bit random hex string.
// It is a package-level variable so tests can deterministically override it.
var newOperationID = func() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(fmt.Sprintf("crypto/rand: %v", err))
	}
	return hex.EncodeToString(b[:])
}

// issuanceAfterReadHook is a package-level test hook called in OpenBindingIssuance
// after reading the decision tuple and before validating/updating the binding.
var issuanceAfterReadHook func()

// BindingTuple is the decision tuple of one binding row, read in one statement.
type BindingTuple struct {
	ID, SessionID, EpochID, Generation, State, PendingOperation string
	VMID                                                        int
	Revision                                                    int64
	ForeignWrite                                                bool
	OpID, OpKind, TaskUPID                                      string // empty when no issuance is open
	OpVMID                                                      int
	OpIssuedRevision                                            int64  // zero when none
	TailOpID                                                    string // empty when none (column added by the R5-A1 set)
}

const selectBindingTupleSQL = `SELECT id, session_id, epoch_id, generation, state, pending_operation,
       COALESCE(vmid, 0), revision, foreign_write,
       COALESCE(pending_op_id, ''), COALESCE(pending_op_kind, ''), COALESCE(pending_task_upid, ''),
       COALESCE(pending_op_vmid, 0), COALESCE(pending_op_issued_revision, 0),
       COALESCE(tail_op_id, '')
FROM session_runtime_bindings WHERE id = ?`

func scanBindingTuple(scanner interface{ Scan(dest ...any) error }) (BindingTuple, error) {
	var tuple BindingTuple
	var foreignWrite int
	err := scanner.Scan(
		&tuple.ID,
		&tuple.SessionID,
		&tuple.EpochID,
		&tuple.Generation,
		&tuple.State,
		&tuple.PendingOperation,
		&tuple.VMID,
		&tuple.Revision,
		&foreignWrite,
		&tuple.OpID,
		&tuple.OpKind,
		&tuple.TaskUPID,
		&tuple.OpVMID,
		&tuple.OpIssuedRevision,
		&tuple.TailOpID,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return BindingTuple{}, ErrSessionRuntimeBindingNotFound
	}
	if err != nil {
		return BindingTuple{}, fmt.Errorf("scan binding tuple: %w", err)
	}
	tuple.ForeignWrite = foreignWrite != 0
	return tuple, nil
}

// ReadBindingTuple reads the decision tuple of one binding row in one statement.
func (s *Store) ReadBindingTuple(ctx context.Context, bindingID string) (BindingTuple, error) {
	if strings.TrimSpace(bindingID) == "" {
		return BindingTuple{}, fmt.Errorf("%w: binding ID is required", ErrIssuanceInvalid)
	}
	row := s.db.QueryRowContext(ctx, selectBindingTupleSQL, bindingID)
	return scanBindingTuple(row)
}

func (s *Store) beginImmediate(ctx context.Context) (*sql.Conn, func(commit bool) error, error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("acquire db connection: %w", err)
	}
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("begin immediate: %w", err)
	}

	var mu sync.Mutex
	var closed bool
	finish := func(commit bool) error {
		mu.Lock()
		defer mu.Unlock()
		if closed {
			return nil
		}
		closed = true
		defer conn.Close()
		if commit {
			if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
				_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
				return fmt.Errorf("commit immediate: %w", err)
			}
			return nil
		}
		if _, err := conn.ExecContext(context.Background(), "ROLLBACK"); err != nil {
			return fmt.Errorf("rollback immediate: %w", err)
		}
		return nil
	}

	return conn, finish, nil
}

func readBindingTupleConn(ctx context.Context, conn *sql.Conn, bindingID string) (BindingTuple, error) {
	row := conn.QueryRowContext(ctx, selectBindingTupleSQL, bindingID)
	return scanBindingTuple(row)
}

func validOpKind(kind string) bool {
	switch kind {
	case "clone", "config", "start", "stop", "destroy":
		return true
	default:
		return false
	}
}

// OpenIssuanceInput provides the input required to open an operation issuance on a binding.
type OpenIssuanceInput struct {
	BindingID string
	Expect    BindingTuple // compared field by field inside the transaction: ID, Generation, VMID, State, PendingOperation,
	// Revision, ForeignWrite=false, no open issuance (OpID == "")
	NewState, NewPendingOperation string
	Kind                          string // clone | config | start | stop | destroy
	Now                           time.Time
}

// checkBindingIssuanceChain enforces chain admission for binding issuances:
// - A succeeded clone cannot be replayed for the same binding and generation.
// - A failed clone (outcome "failed") may be retried.
// - Config requires a succeeded binding clone or an exactly linked COMPLETE replacement.
// - After a succeeded clone, only config may open until config has a settlement.
// - Any config settlement closes clone/config admission for that generation.
func checkBindingIssuanceChain(ctx context.Context, conn *sql.Conn, binding BindingTuple, kind, pendingCloneOutcome, pendingConfigOutcome string) error {
	rows, err := conn.QueryContext(ctx, `SELECT kind, outcome, vmid FROM session_op_settlements
		WHERE table_name = 'session_runtime_bindings' AND row_id = ?
		  AND row_generation = ?`, binding.ID, binding.Generation)
	if err != nil {
		return fmt.Errorf("query binding settlements: %w", err)
	}
	defer rows.Close()

	var (
		cloneSucceeded  bool
		configSucceeded bool
		configRecorded  bool
	)
	for rows.Next() {
		var k, outcome string
		var vmid int
		if err := rows.Scan(&k, &outcome, &vmid); err != nil {
			return fmt.Errorf("scan binding settlement: %w", err)
		}
		if k == "clone" && outcome == "succeeded" && vmid == binding.VMID {
			cloneSucceeded = true
		}
		if k == "config" && outcome == "succeeded" {
			configSucceeded = true
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate binding settlements: %w", err)
	}
	if err := conn.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM session_op_settlements
		WHERE table_name IN ('session_runtime_bindings', 'session_runtime_replacements')
		  AND row_id = ? AND row_generation = ? AND kind = 'config'
	)`, binding.ID, binding.Generation).Scan(&configRecorded); err != nil {
		return fmt.Errorf("query prior config settlement: %w", err)
	}
	if pendingCloneOutcome == "succeeded" {
		cloneSucceeded = true
	}
	if pendingConfigOutcome != "" {
		configRecorded = true
		configSucceeded = pendingConfigOutcome == "succeeded"
	}
	if kind == "config" && !cloneSucceeded {
		var replacementCloneSucceeded int
		err := conn.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM session_runtime_replacements r
			WHERE r.runtime_binding_id = ? AND r.target_generation = ? AND r.target_vmid = ?
			  AND r.state = 'COMPLETE' AND r.phase_op_id IS NULL AND r.foreign_write = 0
		)`, binding.ID, binding.Generation, binding.VMID).Scan(&replacementCloneSucceeded)
		if err != nil {
			return fmt.Errorf("query completed replacement clone proof: %w", err)
		}
		cloneSucceeded = replacementCloneSucceeded != 0
	}
	// Any config ledger row proves that the PUT was already issued, regardless of outcome.
	if configRecorded && (kind == "clone" || kind == "config") {
		return fmt.Errorf("%w: kind %q cannot open; create is complete for binding %s generation %s", ErrIssuanceInvalid, kind, binding.ID, binding.Generation)
	}

	// A succeeded clone constrains only the unfinished create chain. Once config
	// has been issued, later lifecycle operations are admitted according to their
	// own state rules; start still requires successful config evidence.
	if cloneSucceeded {
		if kind == "clone" {
			return fmt.Errorf("%w: kind %q cannot open; clone already succeeded for binding %s generation %s", ErrIssuanceInvalid, kind, binding.ID, binding.Generation)
		}
		if !configRecorded && kind != "config" {
			return fmt.Errorf("%w: kind %q cannot open; after succeeded clone only config may open for binding %s generation %s", ErrIssuanceInvalid, kind, binding.ID, binding.Generation)
		}
		if kind == "start" && !configSucceeded {
			return fmt.Errorf("%w: kind %q cannot open without succeeded config for binding %s generation %s", ErrIssuanceInvalid, kind, binding.ID, binding.Generation)
		}
	}
	if kind == "config" && !cloneSucceeded {
		return fmt.Errorf("%w: kind %q cannot open without succeeded clone proof for binding %s generation %s VMID %d", ErrIssuanceInvalid, kind, binding.ID, binding.Generation, binding.VMID)
	}

	return nil
}

// OpenBindingIssuance writes the first state write of an operation AND its issuance record in ONE UPDATE inside a
// BEGIN IMMEDIATE transaction that re-reads the tuple and compares it with Expect (any difference: ErrIssuanceConflict, no
// write). It returns the new tuple (revision = old + 1, pending_op_issued_revision = new revision); the tuple carries the op id.
// It returns ErrIssuanceInvalid if the requested issuance violates chain admission (such as replaying a succeeded clone,
// opening a kind other than config after a succeeded clone, or reopening clone/config after config settled succeeded or rejected).
func (s *Store) OpenBindingIssuance(ctx context.Context, in OpenIssuanceInput) (BindingTuple, error) {
	if strings.TrimSpace(in.BindingID) == "" {
		return BindingTuple{}, fmt.Errorf("%w: binding ID is required", ErrIssuanceInvalid)
	}
	if !validOpKind(in.Kind) {
		return BindingTuple{}, fmt.Errorf("%w: invalid kind %q", ErrIssuanceInvalid, in.Kind)
	}
	if in.NewState == "" {
		return BindingTuple{}, fmt.Errorf("%w: new state is required", ErrIssuanceInvalid)
	}
	if in.NewPendingOperation == "" {
		return BindingTuple{}, fmt.Errorf("%w: new pending operation is required", ErrIssuanceInvalid)
	}
	if in.Now.IsZero() {
		in.Now = time.Now().UTC()
	}

	conn, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return BindingTuple{}, fmt.Errorf("begin open issuance: %w", err)
	}
	defer finish(false)

	current, err := readBindingTupleConn(ctx, conn, in.BindingID)
	if err != nil {
		if errors.Is(err, ErrSessionRuntimeBindingNotFound) {
			return BindingTuple{}, ErrIssuanceConflict
		}
		return BindingTuple{}, fmt.Errorf("read binding tuple: %w", err)
	}

	if hook := issuanceAfterReadHook; hook != nil {
		hook()
	}

	if current.ForeignWrite {
		return BindingTuple{}, ErrIssuanceQuarantined
	}

	// Compare field by field: ID, Generation, VMID, State, PendingOperation,
	// Revision, ForeignWrite=false, no open issuance (OpID == "").
	if current.ID != in.Expect.ID ||
		current.Generation != in.Expect.Generation ||
		current.VMID != in.Expect.VMID ||
		current.State != in.Expect.State ||
		current.PendingOperation != in.Expect.PendingOperation ||
		current.Revision != in.Expect.Revision ||
		current.OpID != "" ||
		in.Expect.OpID != "" ||
		in.Expect.ForeignWrite {
		return BindingTuple{}, ErrIssuanceConflict
	}

	if err := checkBindingIssuanceChain(ctx, conn, current, in.Kind, "", ""); err != nil {
		return BindingTuple{}, err
	}

	opID := newOperationID()
	newRevision := current.Revision + 1

	result, err := conn.ExecContext(ctx, `UPDATE session_runtime_bindings SET
		state = ?,
		pending_operation = ?,
		pending_op_id = ?,
		pending_op_kind = ?,
		pending_op_vmid = ?,
		pending_op_issued_at = ?,
		pending_op_issued_revision = ?,
		pending_task_upid = NULL,
		tail_op_id = NULL,
		revision = ?,
		updated_at = ?
		WHERE id = ? AND revision = ? AND pending_op_id IS NULL AND foreign_write = 0`,
		in.NewState,
		in.NewPendingOperation,
		opID,
		in.Kind,
		current.VMID,
		formatSessionTime(in.Now),
		newRevision,
		newRevision,
		formatSessionTime(in.Now),
		in.BindingID,
		current.Revision,
	)
	if err != nil {
		return BindingTuple{}, fmt.Errorf("update open binding issuance: %w", err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return BindingTuple{}, fmt.Errorf("read open binding issuance rows affected: %w", err)
	}
	if rows != 1 {
		return BindingTuple{}, ErrIssuanceConflict
	}

	if err := finish(true); err != nil {
		return BindingTuple{}, fmt.Errorf("commit open binding issuance: %w", err)
	}

	return BindingTuple{
		ID:               current.ID,
		SessionID:        current.SessionID,
		EpochID:          current.EpochID,
		Generation:       current.Generation,
		State:            in.NewState,
		PendingOperation: in.NewPendingOperation,
		VMID:             current.VMID,
		Revision:         newRevision,
		ForeignWrite:     false,
		OpID:             opID,
		OpKind:           in.Kind,
		TaskUPID:         "",
		OpVMID:           current.VMID,
		OpIssuedRevision: newRevision,
		TailOpID:         "",
	}, nil
}

// RecordBindingTaskUPID stores the UPID of the open issuance (one UPDATE, revision + 1), CAS on the op id and an empty UPID.
func (s *Store) RecordBindingTaskUPID(ctx context.Context, bindingID, opID, upid string, now time.Time) (BindingTuple, error) {
	if strings.TrimSpace(bindingID) == "" || strings.TrimSpace(opID) == "" || strings.TrimSpace(upid) == "" {
		return BindingTuple{}, fmt.Errorf("%w: binding ID, op ID, and UPID are required", ErrIssuanceInvalid)
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}

	conn, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return BindingTuple{}, fmt.Errorf("begin record task upid: %w", err)
	}
	defer finish(false)

	current, err := readBindingTupleConn(ctx, conn, bindingID)
	if err != nil {
		if errors.Is(err, ErrSessionRuntimeBindingNotFound) {
			return BindingTuple{}, ErrIssuanceConflict
		}
		return BindingTuple{}, fmt.Errorf("read binding tuple: %w", err)
	}

	if current.ForeignWrite {
		return BindingTuple{}, ErrIssuanceQuarantined
	}

	// CAS on the op id and an empty UPID
	if current.OpID != opID || current.TaskUPID != "" {
		return BindingTuple{}, ErrIssuanceConflict
	}

	newRevision := current.Revision + 1
	result, err := conn.ExecContext(ctx, `UPDATE session_runtime_bindings SET
		pending_task_upid = ?,
		revision = ?,
		updated_at = ?
		WHERE id = ? AND pending_op_id = ? AND pending_task_upid IS NULL AND revision = ? AND foreign_write = 0`,
		upid,
		newRevision,
		formatSessionTime(now),
		bindingID,
		opID,
		current.Revision,
	)
	if err != nil {
		return BindingTuple{}, fmt.Errorf("update record task upid: %w", err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return BindingTuple{}, fmt.Errorf("read record task upid rows affected: %w", err)
	}
	if rows != 1 {
		return BindingTuple{}, ErrIssuanceConflict
	}

	if err := finish(true); err != nil {
		return BindingTuple{}, fmt.Errorf("commit record task upid: %w", err)
	}

	current.TaskUPID = upid
	current.Revision = newRevision
	return current, nil
}

// Evidence represents the settlement observation proof (S0 definite response or S1 correlated task end).
type Evidence struct {
	Kind    string // "S0" definite response, or "S1" correlated task end
	UPID    string // required exactly for S1
	Node    string // optional for S1
	Outcome string // S0: succeeded|rejected ; S1: succeeded|failed
}

// SettleInput provides parameters to settle an open operation issuance.
type SettleInput struct {
	BindingID, OpID     string
	Expect              BindingTuple // the tuple read before the observation; compared inside the transaction
	Evidence            Evidence
	NewState            string
	NewPendingOperation string // the resolved state written in the same UPDATE that clears the issuance
	KeepTail            bool   // set tail_op_id = op id (R5-A1 C3) when the operation continues with bootstrap or readiness
	DiscardWorkspace    string // optional workspace volume ID to clear from sessions table upon delete/discard
	Now                 time.Time
}

// SettleBindingIssuance, in one transaction: re-reads and compares the tuple, INSERTs the ledger row (ordinary INSERT, never
// REPLACE; settled_revision equals the binding revision BEFORE the settling UPDATE (OLD.revision; the schema trigger
// srb_issuance_settled requires it)), UPDATEs the binding clearing every issuance field and the UPID together with the
// resolved state (revision + 1, tail_op_id when KeepTail), commit. The UPID is consumed at most once (the ledger's UNIQUE).
func (s *Store) SettleBindingIssuance(ctx context.Context, in SettleInput) (BindingTuple, error) {
	if strings.TrimSpace(in.BindingID) == "" || strings.TrimSpace(in.OpID) == "" {
		return BindingTuple{}, fmt.Errorf("%w: binding ID and op ID are required", ErrIssuanceInvalid)
	}
	if in.Evidence.Kind != "S0" && in.Evidence.Kind != "S1" {
		return BindingTuple{}, fmt.Errorf("%w: invalid evidence kind %q", ErrIssuanceInvalid, in.Evidence.Kind)
	}
	if in.Evidence.Kind == "S0" {
		if in.Evidence.UPID != "" {
			return BindingTuple{}, fmt.Errorf("%w: S0 evidence must have empty UPID", ErrIssuanceInvalid)
		}
		if in.Evidence.Outcome != "succeeded" && in.Evidence.Outcome != "rejected" {
			return BindingTuple{}, fmt.Errorf("%w: invalid S0 outcome %q", ErrIssuanceInvalid, in.Evidence.Outcome)
		}
	} else { // S1
		if in.Evidence.UPID == "" {
			return BindingTuple{}, fmt.Errorf("%w: S1 evidence requires UPID", ErrIssuanceInvalid)
		}
		if in.Evidence.Outcome != "succeeded" && in.Evidence.Outcome != "failed" {
			return BindingTuple{}, fmt.Errorf("%w: invalid S1 outcome %q", ErrIssuanceInvalid, in.Evidence.Outcome)
		}
	}
	if in.Expect.OpKind == "config" && in.Evidence.Kind == "S0" && in.Evidence.Outcome == "rejected" {
		if in.NewState != "FAILED" || in.NewPendingOperation != "" {
			return BindingTuple{}, fmt.Errorf("%w: rejected config settlement requires NewState FAILED and empty NewPendingOperation", ErrIssuanceInvalid)
		}
	}
	if in.Now.IsZero() {
		in.Now = time.Now().UTC()
	}

	conn, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return BindingTuple{}, fmt.Errorf("begin settle binding issuance: %w", err)
	}
	defer finish(false)

	current, err := readBindingTupleConn(ctx, conn, in.BindingID)
	if err != nil {
		if errors.Is(err, ErrSessionRuntimeBindingNotFound) {
			return BindingTuple{}, ErrIssuanceConflict
		}
		return BindingTuple{}, fmt.Errorf("read binding tuple: %w", err)
	}

	if current.ForeignWrite {
		return BindingTuple{}, ErrIssuanceQuarantined
	}

	if current.OpID != in.OpID {
		return BindingTuple{}, ErrIssuanceConflict
	}

	if current.ID != in.Expect.ID ||
		current.Generation != in.Expect.Generation ||
		current.VMID != in.Expect.VMID ||
		current.State != in.Expect.State ||
		current.PendingOperation != in.Expect.PendingOperation ||
		current.Revision != in.Expect.Revision ||
		current.OpID != in.Expect.OpID ||
		current.OpKind != in.Expect.OpKind ||
		current.OpVMID != in.Expect.OpVMID ||
		current.OpIssuedRevision != in.Expect.OpIssuedRevision ||
		current.TaskUPID != in.Expect.TaskUPID ||
		current.TailOpID != in.Expect.TailOpID ||
		current.ForeignWrite != in.Expect.ForeignWrite {
		return BindingTuple{}, ErrIssuanceConflict
	}

	if current.OpKind == "config" && in.Evidence.Kind == "S0" && in.Evidence.Outcome == "rejected" {
		if in.NewState != "FAILED" || in.NewPendingOperation != "" {
			return BindingTuple{}, fmt.Errorf("%w: rejected config settlement requires NewState FAILED and empty NewPendingOperation", ErrIssuanceInvalid)
		}
	}

	if in.Evidence.Kind == "S1" && current.TaskUPID != in.Evidence.UPID {
		return BindingTuple{}, ErrIssuanceConflict
	}

	// INSERT ledger row: ordinary INSERT, never REPLACE
	var upidArg, nodeArg any
	if in.Evidence.Kind == "S1" {
		upidArg = in.Evidence.UPID
	}
	if in.Evidence.Node != "" {
		nodeArg = in.Evidence.Node
	}

	_, err = conn.ExecContext(ctx, `INSERT INTO session_op_settlements (
		op_id, table_name, row_id, row_generation,
		kind, vmid, issued_revision,
		evidence, upid, node, outcome,
		settled_revision, settled_at
	) VALUES (?, 'session_runtime_bindings', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		in.OpID,
		current.ID,
		current.Generation,
		current.OpKind,
		current.OpVMID,
		current.OpIssuedRevision,
		in.Evidence.Kind,
		upidArg,
		nodeArg,
		in.Evidence.Outcome,
		current.Revision,
		formatSessionTime(in.Now),
	)
	if err != nil {
		return BindingTuple{}, fmt.Errorf("insert settlement: %w", err)
	}
	if in.NewState == "DELETED" && current.State != "DELETED" && current.VMID > 0 {
		var createdAt, runtimeID sql.NullString
		_ = conn.QueryRowContext(ctx, `SELECT created_at, runtime_id FROM session_runtime_bindings WHERE id = ?`, current.ID).Scan(&createdAt, &runtimeID)
		_, err = conn.ExecContext(ctx, `INSERT INTO session_runtime_binding_history (runtime_binding_id, session_id, epoch_id, runtime_id, vmid, generation, final_state, created_at, deleted_at)
			VALUES (?, ?, ?, ?, ?, ?, 'DELETED', ?, ?)`, current.ID, current.SessionID, current.EpochID, runtimeID, current.VMID, current.Generation, createdAt.String, formatSessionTime(in.Now))
		if err != nil {
			return BindingTuple{}, fmt.Errorf("archive deleted runtime binding: %w", err)
		}
	}

	newRevision := current.Revision + 1
	var tailOpArg any
	if in.KeepTail {
		tailOpArg = in.OpID
	}

	result, err := conn.ExecContext(ctx, `UPDATE session_runtime_bindings SET
		state = ?,
		pending_operation = ?,
		pending_op_id = NULL,
		pending_op_kind = NULL,
		pending_op_vmid = NULL,
		pending_op_issued_at = NULL,
		pending_op_issued_revision = NULL,
		pending_task_upid = NULL,
		tail_op_id = ?,
		stopped_at = CASE WHEN ? = 'STOPPED' AND state != 'STOPPED' THEN ? ELSE stopped_at END,
		stopped_revision = CASE WHEN ? = 'STOPPED' AND state != 'STOPPED' THEN ? ELSE stopped_revision END,
		revision = ?,
		updated_at = ?
		WHERE id = ? AND revision = ? AND pending_op_id = ? AND foreign_write = 0`,
		in.NewState,
		in.NewPendingOperation,
		tailOpArg,
		in.NewState,
		formatSessionTime(in.Now),
		in.NewState,
		newRevision,
		newRevision,
		formatSessionTime(in.Now),
		in.BindingID,
		current.Revision,
		in.OpID,
	)
	if err != nil {
		return BindingTuple{}, fmt.Errorf("update settled binding: %w", err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return BindingTuple{}, fmt.Errorf("read settled binding rows affected: %w", err)
	}
	if rows != 1 {
		return BindingTuple{}, ErrIssuanceConflict
	}

	if in.DiscardWorkspace != "" {
		if !strings.HasPrefix(in.DiscardWorkspace, "pool:") {
			return BindingTuple{}, fmt.Errorf("%w: discarded workspace must be a pool volume", ErrIssuanceInvalid)
		}
		if _, err := conn.ExecContext(ctx, `UPDATE sessions SET revision = revision + 1, workspace_volume_id = NULL
			WHERE id = (SELECT session_id FROM session_runtime_bindings WHERE id = ?) AND workspace_volume_id = ?`, in.BindingID, in.DiscardWorkspace); err != nil {
			return BindingTuple{}, fmt.Errorf("discard session workspace record: %w", err)
		}
	}

	if err := finish(true); err != nil {
		return BindingTuple{}, fmt.Errorf("commit settle binding issuance: %w", err)
	}

	tailOpStr := ""
	if in.KeepTail {
		tailOpStr = in.OpID
	}
	return BindingTuple{
		ID:               current.ID,
		SessionID:        current.SessionID,
		EpochID:          current.EpochID,
		Generation:       current.Generation,
		State:            in.NewState,
		PendingOperation: in.NewPendingOperation,
		VMID:             current.VMID,
		Revision:         newRevision,
		ForeignWrite:     false,
		OpID:             "",
		OpKind:           "",
		TaskUPID:         "",
		OpVMID:           0,
		OpIssuedRevision: 0,
		TailOpID:         tailOpStr,
	}, nil
}

// HandoffInput specifies the parameters to settle one issuance and open the next one atomically.
type HandoffInput struct {
	Settle SettleInput
	Next   OpenIssuanceInput // Expect is ignored; the next issuance is opened against the tuple the settlement produces
}

// HandoffBindingIssuance settles the current issuance and opens the next one in ONE transaction (UPDATE 1 clear, UPDATE 2
// next issuance, R5 "Atomic handoff"), so a crash never leaves the gap where a created clone has no config issuance.
func (s *Store) HandoffBindingIssuance(ctx context.Context, in HandoffInput) (BindingTuple, error) {
	if strings.TrimSpace(in.Settle.BindingID) == "" || strings.TrimSpace(in.Settle.OpID) == "" {
		return BindingTuple{}, fmt.Errorf("%w: settle binding ID and op ID are required", ErrIssuanceInvalid)
	}
	if in.Next.BindingID == "" {
		in.Next.BindingID = in.Settle.BindingID
	} else if in.Next.BindingID != in.Settle.BindingID {
		return BindingTuple{}, fmt.Errorf("%w: settle and next binding IDs must match", ErrIssuanceInvalid)
	}
	isRejectedConfigHandoff := in.Settle.Expect.OpKind == "config" && in.Settle.Evidence.Kind == "S0" && in.Settle.Evidence.Outcome == "rejected"
	if isRejectedConfigHandoff {
		if in.Settle.NewState != "FAILED" || in.Settle.NewPendingOperation != "" {
			return BindingTuple{}, fmt.Errorf("%w: rejected config settlement requires NewState FAILED and empty NewPendingOperation", ErrIssuanceInvalid)
		}
	} else {
		if !validOpKind(in.Next.Kind) {
			return BindingTuple{}, fmt.Errorf("%w: invalid next kind %q", ErrIssuanceInvalid, in.Next.Kind)
		}
		if in.Next.NewState == "" {
			return BindingTuple{}, fmt.Errorf("%w: next state is required", ErrIssuanceInvalid)
		}
		if in.Next.NewPendingOperation == "" {
			return BindingTuple{}, fmt.Errorf("%w: next pending operation is required", ErrIssuanceInvalid)
		}
	}
	if in.Settle.Evidence.Kind != "S0" && in.Settle.Evidence.Kind != "S1" {
		return BindingTuple{}, fmt.Errorf("%w: invalid evidence kind %q", ErrIssuanceInvalid, in.Settle.Evidence.Kind)
	}
	if in.Settle.Evidence.Kind == "S0" {
		if in.Settle.Evidence.UPID != "" {
			return BindingTuple{}, fmt.Errorf("%w: S0 evidence must have empty UPID", ErrIssuanceInvalid)
		}
		if in.Settle.Evidence.Outcome != "succeeded" && in.Settle.Evidence.Outcome != "rejected" {
			return BindingTuple{}, fmt.Errorf("%w: invalid S0 outcome %q", ErrIssuanceInvalid, in.Settle.Evidence.Outcome)
		}
	} else { // S1
		if in.Settle.Evidence.UPID == "" {
			return BindingTuple{}, fmt.Errorf("%w: S1 evidence requires UPID", ErrIssuanceInvalid)
		}
		if in.Settle.Evidence.Outcome != "succeeded" && in.Settle.Evidence.Outcome != "failed" {
			return BindingTuple{}, fmt.Errorf("%w: invalid S1 outcome %q", ErrIssuanceInvalid, in.Settle.Evidence.Outcome)
		}
	}
	if in.Settle.Now.IsZero() {
		in.Settle.Now = time.Now().UTC()
	}
	if in.Next.Now.IsZero() {
		in.Next.Now = in.Settle.Now
	}

	conn, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return BindingTuple{}, fmt.Errorf("begin handoff binding issuance: %w", err)
	}
	defer finish(false)

	current, err := readBindingTupleConn(ctx, conn, in.Settle.BindingID)
	if err != nil {
		if errors.Is(err, ErrSessionRuntimeBindingNotFound) {
			return BindingTuple{}, ErrIssuanceConflict
		}
		return BindingTuple{}, fmt.Errorf("read binding tuple: %w", err)
	}

	if current.ForeignWrite {
		return BindingTuple{}, ErrIssuanceQuarantined
	}

	if current.OpID != in.Settle.OpID {
		return BindingTuple{}, ErrIssuanceConflict
	}

	// Compare with Settle.Expect
	if current.ID != in.Settle.Expect.ID ||
		current.Generation != in.Settle.Expect.Generation ||
		current.VMID != in.Settle.Expect.VMID ||
		current.State != in.Settle.Expect.State ||
		current.PendingOperation != in.Settle.Expect.PendingOperation ||
		current.Revision != in.Settle.Expect.Revision ||
		current.OpID != in.Settle.Expect.OpID ||
		current.OpKind != in.Settle.Expect.OpKind ||
		current.OpVMID != in.Settle.Expect.OpVMID ||
		current.OpIssuedRevision != in.Settle.Expect.OpIssuedRevision ||
		current.TaskUPID != in.Settle.Expect.TaskUPID ||
		current.TailOpID != in.Settle.Expect.TailOpID ||
		current.ForeignWrite != in.Settle.Expect.ForeignWrite {
		return BindingTuple{}, ErrIssuanceConflict
	}

	if in.Settle.Evidence.Kind == "S1" && current.TaskUPID != in.Settle.Evidence.UPID {
		return BindingTuple{}, ErrIssuanceConflict
	}

	if current.OpKind == "config" && in.Settle.Evidence.Kind == "S0" && in.Settle.Evidence.Outcome == "rejected" {
		if in.Settle.NewState != "FAILED" || in.Settle.NewPendingOperation != "" {
			return BindingTuple{}, fmt.Errorf("%w: rejected config settlement requires NewState FAILED and empty NewPendingOperation", ErrIssuanceInvalid)
		}
	}

	if !isRejectedConfigHandoff {
		pendingCloneOutcome := ""
		pendingConfigOutcome := ""
		if current.OpKind == "clone" && in.Settle.Evidence.Outcome == "succeeded" {
			pendingCloneOutcome = "succeeded"
		}
		if current.OpKind == "config" {
			pendingConfigOutcome = in.Settle.Evidence.Outcome
		}
		if err := checkBindingIssuanceChain(ctx, conn, current, in.Next.Kind, pendingCloneOutcome, pendingConfigOutcome); err != nil {
			return BindingTuple{}, err
		}
	}

	// INSERT ledger row
	var upidArg, nodeArg any
	if in.Settle.Evidence.Kind == "S1" {
		upidArg = in.Settle.Evidence.UPID
	}
	if in.Settle.Evidence.Node != "" {
		nodeArg = in.Settle.Evidence.Node
	}

	_, err = conn.ExecContext(ctx, `INSERT INTO session_op_settlements (
		op_id, table_name, row_id, row_generation,
		kind, vmid, issued_revision,
		evidence, upid, node, outcome,
		settled_revision, settled_at
	) VALUES (?, 'session_runtime_bindings', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		in.Settle.OpID,
		current.ID,
		current.Generation,
		current.OpKind,
		current.OpVMID,
		current.OpIssuedRevision,
		in.Settle.Evidence.Kind,
		upidArg,
		nodeArg,
		in.Settle.Evidence.Outcome,
		current.Revision,
		formatSessionTime(in.Settle.Now),
	)
	if err != nil {
		return BindingTuple{}, fmt.Errorf("insert handoff settlement: %w", err)
	}

	// UPDATE 1: Clear settled issuance
	midRevision := current.Revision + 1
	var tailOpArg any
	if in.Settle.KeepTail {
		tailOpArg = in.Settle.OpID
	}

	res1, err := conn.ExecContext(ctx, `UPDATE session_runtime_bindings SET
		state = ?,
		pending_operation = ?,
		pending_op_id = NULL,
		pending_op_kind = NULL,
		pending_op_vmid = NULL,
		pending_op_issued_at = NULL,
		pending_op_issued_revision = NULL,
		pending_task_upid = NULL,
		tail_op_id = ?,
		stopped_at = CASE WHEN ? = 'STOPPED' AND state != 'STOPPED' THEN ? ELSE stopped_at END,
		stopped_revision = CASE WHEN ? = 'STOPPED' AND state != 'STOPPED' THEN ? ELSE stopped_revision END,
		revision = ?,
		updated_at = ?
		WHERE id = ? AND revision = ? AND pending_op_id = ? AND foreign_write = 0`,
		in.Settle.NewState,
		in.Settle.NewPendingOperation,
		tailOpArg,
		in.Settle.NewState,
		formatSessionTime(in.Settle.Now),
		in.Settle.NewState,
		midRevision,
		midRevision,
		formatSessionTime(in.Settle.Now),
		in.Settle.BindingID,
		current.Revision,
		in.Settle.OpID,
	)
	if err != nil {
		return BindingTuple{}, fmt.Errorf("handoff update 1 clear issuance: %w", err)
	}
	rows1, err := res1.RowsAffected()
	if err != nil {
		return BindingTuple{}, fmt.Errorf("handoff update 1 rows affected: %w", err)
	}
	if rows1 != 1 {
		return BindingTuple{}, ErrIssuanceConflict
	}

	if current.OpKind == "config" && in.Settle.Evidence.Kind == "S0" && in.Settle.Evidence.Outcome == "rejected" {
		if err := finish(true); err != nil {
			return BindingTuple{}, fmt.Errorf("commit handoff rejected config settlement: %w", err)
		}
		tailOpStr := ""
		if in.Settle.KeepTail {
			tailOpStr = in.Settle.OpID
		}
		return BindingTuple{
			ID:               current.ID,
			SessionID:        current.SessionID,
			EpochID:          current.EpochID,
			Generation:       current.Generation,
			State:            "FAILED",
			PendingOperation: "",
			VMID:             current.VMID,
			Revision:         midRevision,
			ForeignWrite:     false,
			OpID:             "",
			OpKind:           "",
			TaskUPID:         "",
			OpVMID:           0,
			OpIssuedRevision: 0,
			TailOpID:         tailOpStr,
		}, nil
	}

	// UPDATE 2: Open next issuance
	nextOpID := newOperationID()
	finalRevision := midRevision + 1

	res2, err := conn.ExecContext(ctx, `UPDATE session_runtime_bindings SET
		state = ?,
		pending_operation = ?,
		pending_op_id = ?,
		pending_op_kind = ?,
		pending_op_vmid = ?,
		pending_op_issued_at = ?,
		pending_op_issued_revision = ?,
		pending_task_upid = NULL,
		tail_op_id = NULL,
		revision = ?,
		updated_at = ?
		WHERE id = ? AND revision = ? AND pending_op_id IS NULL AND foreign_write = 0`,
		in.Next.NewState,
		in.Next.NewPendingOperation,
		nextOpID,
		in.Next.Kind,
		current.VMID,
		formatSessionTime(in.Next.Now),
		finalRevision,
		finalRevision,
		formatSessionTime(in.Next.Now),
		in.Next.BindingID,
		midRevision,
	)
	if err != nil {
		return BindingTuple{}, fmt.Errorf("handoff update 2 next issuance: %w", err)
	}
	rows2, err := res2.RowsAffected()
	if err != nil {
		return BindingTuple{}, fmt.Errorf("handoff update 2 rows affected: %w", err)
	}
	if rows2 != 1 {
		return BindingTuple{}, ErrIssuanceConflict
	}

	if err := finish(true); err != nil {
		return BindingTuple{}, fmt.Errorf("commit handoff binding issuance: %w", err)
	}

	return BindingTuple{
		ID:               current.ID,
		SessionID:        current.SessionID,
		EpochID:          current.EpochID,
		Generation:       current.Generation,
		State:            in.Next.NewState,
		PendingOperation: in.Next.NewPendingOperation,
		VMID:             current.VMID,
		Revision:         finalRevision,
		ForeignWrite:     false,
		OpID:             nextOpID,
		OpKind:           in.Next.Kind,
		TaskUPID:         "",
		OpVMID:           current.VMID,
		OpIssuedRevision: finalRevision,
		TailOpID:         "",
	}, nil
}

// HasBindingSettlement checks whether a settlement ledger row exists for the given binding, generation, and operation kind.
func (s *Store) HasBindingSettlement(ctx context.Context, bindingID, generation, kind string) (bool, error) {
	var exists bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM session_op_settlements
		WHERE table_name = 'session_runtime_bindings' AND row_id = ? AND row_generation = ? AND kind = ?
	)`, bindingID, generation, kind).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("check binding settlement: %w", err)
	}
	return exists, nil
}
