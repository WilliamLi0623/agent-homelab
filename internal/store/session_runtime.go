package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	SessionVMIDMin = 4000
	SessionVMIDMax = 4999
)

var (
	ErrSessionRuntimeBindingNotFound = errors.New("session runtime binding not found")
	ErrSessionRuntimeBindingConflict = errors.New("session runtime binding state conflict")
	ErrSessionRuntimeBindingInvalid  = errors.New("session runtime binding is invalid")
	ErrSessionRuntimeVMIDReserved    = errors.New("session runtime VMID is already reserved")
)

type SessionRuntimeBinding struct {
	ID               string
	SessionID        string
	EpochID          string
	RuntimeID        string
	VMID             int
	Generation       string
	State            string
	PendingOperation string
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

type SessionRuntimeBindingHistory struct {
	ID               int64
	RuntimeBindingID string
	SessionID        string
	EpochID          string
	RuntimeID        string
	VMID             int
	Generation       string
	FinalState       string
	CreatedAt        time.Time
	DeletedAt        time.Time
}

func (s *Store) CreateSessionRuntimeBinding(ctx context.Context, binding SessionRuntimeBinding) error {
	if strings.TrimSpace(binding.ID) != binding.ID || binding.ID == "" || strings.TrimSpace(binding.SessionID) != binding.SessionID || binding.SessionID == "" || strings.TrimSpace(binding.EpochID) != binding.EpochID || binding.EpochID == "" || binding.VMID < SessionVMIDMin || binding.VMID > SessionVMIDMax || strings.TrimSpace(binding.Generation) != binding.Generation || binding.Generation == "" || binding.State != "ALLOCATING" || binding.CreatedAt.IsZero() || binding.UpdatedAt.IsZero() {
		return fmt.Errorf("%w: id, session, epoch, reserved vmid, generation, ALLOCATING state, and timestamps are required", ErrSessionRuntimeBindingInvalid)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin session runtime binding: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `INSERT INTO session_runtime_bindings (id, session_id, epoch_id, runtime_id, vmid, generation, state, created_at, updated_at, pending_operation, revision, foreign_write)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'allocate', 1, 0)`, binding.ID, binding.SessionID, binding.EpochID, nullableString(binding.RuntimeID), binding.VMID, binding.Generation, binding.State, formatSessionTime(binding.CreatedAt), formatSessionTime(binding.UpdatedAt)); err != nil {
		return fmt.Errorf("insert session runtime binding: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE session_epochs SET revision = revision + 1, runtime_binding_id = ? WHERE id = ? AND session_id = ?`, binding.ID, binding.EpochID, binding.SessionID); err != nil {
		return fmt.Errorf("link epoch to runtime binding: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit session runtime binding: %w", err)
	}
	return nil
}

// ReserveSessionRuntimeBinding reserves one exact, preflighted VMID atomically.
// ErrSessionRuntimeVMIDReserved is returned only when another non-deleted
// binding already owns that VMID; callers may then probe the next candidate.
func (s *Store) ReserveSessionRuntimeBinding(ctx context.Context, binding SessionRuntimeBinding) (SessionRuntimeBinding, error) {
	if strings.TrimSpace(binding.ID) != binding.ID || binding.ID == "" || strings.TrimSpace(binding.SessionID) != binding.SessionID || binding.SessionID == "" || strings.TrimSpace(binding.EpochID) != binding.EpochID || binding.EpochID == "" || binding.VMID < SessionVMIDMin || binding.VMID > SessionVMIDMax || strings.TrimSpace(binding.Generation) != binding.Generation || binding.Generation == "" || binding.State != "ALLOCATING" || binding.CreatedAt.IsZero() || binding.UpdatedAt.IsZero() {
		return SessionRuntimeBinding{}, fmt.Errorf("%w: id, session, epoch, in-range vmid, generation, ALLOCATING state, and timestamps are required", ErrSessionRuntimeBindingInvalid)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SessionRuntimeBinding{}, fmt.Errorf("begin exact Session runtime reservation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	// One write statement takes the write lock directly; a separate read
	// first would let two connections deadlock upgrading their locks.
	result, err := tx.ExecContext(ctx, `INSERT INTO session_runtime_bindings (id, session_id, epoch_id, runtime_id, vmid, generation, state, created_at, updated_at, pending_operation, revision, foreign_write)
		SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?, 'allocate', 1, 0
		WHERE NOT EXISTS (SELECT 1 FROM session_runtime_replacements WHERE state = 'INTENT' AND target_vmid = ?)
		ON CONFLICT(vmid) WHERE vmid IS NOT NULL AND state != 'DELETED' DO NOTHING`, binding.ID, binding.SessionID, binding.EpochID, nullableString(binding.RuntimeID), binding.VMID, binding.Generation, binding.State, formatSessionTime(binding.CreatedAt), formatSessionTime(binding.UpdatedAt), binding.VMID)
	if err != nil {
		return SessionRuntimeBinding{}, fmt.Errorf("reserve exact Session VMID %d: %w", binding.VMID, err)
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return SessionRuntimeBinding{}, fmt.Errorf("read exact Session VMID %d reservation result: %w", binding.VMID, err)
	}
	if inserted == 0 {
		return SessionRuntimeBinding{}, fmt.Errorf("VMID %d: %w", binding.VMID, ErrSessionRuntimeVMIDReserved)
	}
	result, err = tx.ExecContext(ctx, `UPDATE session_epochs SET revision = revision + 1, runtime_binding_id = ? WHERE id = ? AND session_id = ?`, binding.ID, binding.EpochID, binding.SessionID)
	if err != nil {
		return SessionRuntimeBinding{}, fmt.Errorf("link exact Session runtime reservation to epoch: %w", err)
	}
	linked, err := result.RowsAffected()
	if err != nil {
		return SessionRuntimeBinding{}, fmt.Errorf("read exact Session runtime epoch link count: %w", err)
	}
	if linked != 1 {
		return SessionRuntimeBinding{}, fmt.Errorf("%w: epoch %q is not linked to session %q", ErrSessionRuntimeBindingInvalid, binding.EpochID, binding.SessionID)
	}
	if err := tx.Commit(); err != nil {
		return SessionRuntimeBinding{}, fmt.Errorf("commit exact Session runtime reservation: %w", err)
	}
	return binding, nil
}

// AllocateSessionRuntimeBinding atomically reserves the first available VMID
// in the dedicated interactive-session range and links it to its epoch.
func (s *Store) AllocateSessionRuntimeBinding(ctx context.Context, binding SessionRuntimeBinding) (SessionRuntimeBinding, error) {
	if strings.TrimSpace(binding.ID) != binding.ID || binding.ID == "" || strings.TrimSpace(binding.SessionID) != binding.SessionID || binding.SessionID == "" || strings.TrimSpace(binding.EpochID) != binding.EpochID || binding.EpochID == "" || binding.VMID != 0 || strings.TrimSpace(binding.Generation) != binding.Generation || binding.Generation == "" || binding.State != "ALLOCATING" || binding.CreatedAt.IsZero() || binding.UpdatedAt.IsZero() {
		return SessionRuntimeBinding{}, fmt.Errorf("%w: id, session, epoch, empty vmid, generation, ALLOCATING state, and timestamps are required", ErrSessionRuntimeBindingInvalid)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SessionRuntimeBinding{}, fmt.Errorf("begin session runtime allocation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, `SELECT vmid FROM session_runtime_bindings WHERE vmid BETWEEN ? AND ? AND state != 'DELETED'
		UNION SELECT target_vmid FROM session_runtime_replacements WHERE state = 'INTENT' AND target_vmid IS NOT NULL`, SessionVMIDMin, SessionVMIDMax)
	if err != nil {
		return SessionRuntimeBinding{}, fmt.Errorf("read reserved session VMIDs: %w", err)
	}
	reserved := make(map[int]struct{})
	for rows.Next() {
		var vmid int
		if err := rows.Scan(&vmid); err != nil {
			_ = rows.Close()
			return SessionRuntimeBinding{}, fmt.Errorf("scan reserved session VMID: %w", err)
		}
		reserved[vmid] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return SessionRuntimeBinding{}, fmt.Errorf("iterate reserved session VMIDs: %w", err)
	}
	if err := rows.Close(); err != nil {
		return SessionRuntimeBinding{}, fmt.Errorf("close reserved session VMIDs: %w", err)
	}
	for vmid := SessionVMIDMin; vmid <= SessionVMIDMax; vmid++ {
		if _, exists := reserved[vmid]; exists {
			continue
		}
		binding.VMID = vmid
		_, err = tx.ExecContext(ctx, `INSERT INTO session_runtime_bindings (id, session_id, epoch_id, runtime_id, vmid, generation, state, created_at, updated_at, pending_operation, revision, foreign_write)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'allocate', 1, 0)`, binding.ID, binding.SessionID, binding.EpochID, nullableString(binding.RuntimeID), binding.VMID, binding.Generation, binding.State, formatSessionTime(binding.CreatedAt), formatSessionTime(binding.UpdatedAt))
		if err != nil {
			return SessionRuntimeBinding{}, fmt.Errorf("reserve session VMID %d: %w", vmid, err)
		}
		result, err := tx.ExecContext(ctx, `UPDATE session_epochs SET revision = revision + 1, runtime_binding_id = ? WHERE id = ? AND session_id = ?`, binding.ID, binding.EpochID, binding.SessionID)
		if err != nil {
			return SessionRuntimeBinding{}, fmt.Errorf("link allocated runtime to epoch: %w", err)
		}
		linked, err := result.RowsAffected()
		if err != nil {
			return SessionRuntimeBinding{}, fmt.Errorf("read allocated runtime epoch link count: %w", err)
		}
		if linked != 1 {
			return SessionRuntimeBinding{}, fmt.Errorf("%w: epoch %q is not linked to session %q", ErrSessionRuntimeBindingInvalid, binding.EpochID, binding.SessionID)
		}
		if err := tx.Commit(); err != nil {
			return SessionRuntimeBinding{}, fmt.Errorf("commit session runtime allocation: %w", err)
		}
		return binding, nil
	}
	return SessionRuntimeBinding{}, fmt.Errorf("%w: reserved VMID range %d-%d is exhausted", ErrSessionRuntimeBindingConflict, SessionVMIDMin, SessionVMIDMax)
}

func (s *Store) GetSessionRuntimeBinding(ctx context.Context, sessionID, epochID string) (SessionRuntimeBinding, error) {
	return s.getSessionRuntimeBinding(ctx, `SELECT id, session_id, epoch_id, runtime_id, vmid, generation, state, created_at, updated_at, pending_operation
		FROM session_runtime_bindings WHERE session_id = ? AND epoch_id = ?`, sessionID, epochID)
}

func (s *Store) GetSessionRuntimeBindingByVMID(ctx context.Context, vmid int) (SessionRuntimeBinding, error) {
	return s.getSessionRuntimeBinding(ctx, `SELECT id, session_id, epoch_id, runtime_id, vmid, generation, state, created_at, updated_at, pending_operation
		FROM session_runtime_bindings WHERE vmid = ? AND state != 'DELETED'`, vmid)
}

func (s *Store) ListSessionRuntimeBindingHistory(ctx context.Context, sessionID, epochID string) ([]SessionRuntimeBindingHistory, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, runtime_binding_id, session_id, epoch_id, runtime_id, vmid, generation, final_state, created_at, deleted_at
		FROM session_runtime_binding_history WHERE session_id = ? AND epoch_id = ? ORDER BY id`, sessionID, epochID)
	if err != nil {
		return nil, fmt.Errorf("query Session runtime binding history: %w", err)
	}
	defer rows.Close()
	var history []SessionRuntimeBindingHistory
	for rows.Next() {
		var entry SessionRuntimeBindingHistory
		var runtimeID sql.NullString
		var createdAt, deletedAt string
		if err := rows.Scan(&entry.ID, &entry.RuntimeBindingID, &entry.SessionID, &entry.EpochID, &runtimeID, &entry.VMID, &entry.Generation, &entry.FinalState, &createdAt, &deletedAt); err != nil {
			return nil, fmt.Errorf("scan Session runtime binding history: %w", err)
		}
		entry.RuntimeID = runtimeID.String
		if entry.CreatedAt, err = parseSessionTime(createdAt); err != nil {
			return nil, fmt.Errorf("parse runtime history created_at: %w", err)
		}
		if entry.DeletedAt, err = parseSessionTime(deletedAt); err != nil {
			return nil, fmt.Errorf("parse runtime history deleted_at: %w", err)
		}
		history = append(history, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate Session runtime binding history: %w", err)
	}
	return history, nil
}

func (s *Store) getSessionRuntimeBinding(ctx context.Context, query string, args ...any) (SessionRuntimeBinding, error) {
	var binding SessionRuntimeBinding
	var runtimeID sql.NullString
	var createdAt, updatedAt string
	err := s.db.QueryRowContext(ctx, query, args...).Scan(&binding.ID, &binding.SessionID, &binding.EpochID, &runtimeID, &binding.VMID, &binding.Generation, &binding.State, &createdAt, &updatedAt, &binding.PendingOperation)
	if errors.Is(err, sql.ErrNoRows) {
		return SessionRuntimeBinding{}, ErrSessionRuntimeBindingNotFound
	}
	if err != nil {
		return SessionRuntimeBinding{}, fmt.Errorf("read session runtime binding: %w", err)
	}
	binding.RuntimeID = runtimeID.String
	if binding.CreatedAt, err = parseSessionTime(createdAt); err != nil {
		return SessionRuntimeBinding{}, fmt.Errorf("parse runtime binding created_at: %w", err)
	}
	if binding.UpdatedAt, err = parseSessionTime(updatedAt); err != nil {
		return SessionRuntimeBinding{}, fmt.Errorf("parse runtime binding updated_at: %w", err)
	}
	return binding, nil
}

func (s *Store) UpdateSessionRuntimeBindingState(ctx context.Context, id, expectedState, nextState, runtimeID string, updatedAt time.Time) error {
	return s.updateSessionRuntimeBindingState(ctx, id, expectedState, nextState, runtimeID, updatedAt, "")
}

// DeleteSessionRuntimeDiscardingWorkspace archives the binding as DELETED and,
// in the same transaction, clears the Session workspace record of the volume
// that was destroyed with the runtime (a no-op when already cleared).
func (s *Store) DeleteSessionRuntimeDiscardingWorkspace(ctx context.Context, id, expectedState, discardedVolumeID string, updatedAt time.Time) error {
	if discardedVolumeID != "" && !strings.HasPrefix(discardedVolumeID, "pool:") {
		return fmt.Errorf("%w: discarded workspace must be a pool volume", ErrSessionRuntimeBindingInvalid)
	}
	return s.updateSessionRuntimeBindingState(ctx, id, expectedState, "DELETED", "", updatedAt, discardedVolumeID)
}

func (s *Store) updateSessionRuntimeBindingState(ctx context.Context, id, expectedState, nextState, runtimeID string, updatedAt time.Time, discardedVolumeID string) error {
	if id == "" || !validSessionRuntimeBindingState(expectedState) || !validSessionRuntimeBindingState(nextState) || updatedAt.IsZero() {
		return fmt.Errorf("%w: id, valid states, and updated_at are required", ErrSessionRuntimeBindingInvalid)
	}
	if !validSessionRuntimeTransition(expectedState, nextState) {
		return fmt.Errorf("%w: transition %s -> %s is not allowed", ErrSessionRuntimeBindingInvalid, expectedState, nextState)
	}
	// Replacement intent is entered and resolved only by the dedicated
	// Begin/Complete operations so the target generation is never dropped;
	// the transition table therefore has no generic entry into REPLACING.
	if nextState == "REPLACING" {
		return fmt.Errorf("%w: use BeginSessionRuntimeReplacement to enter REPLACING", ErrSessionRuntimeBindingInvalid)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin runtime binding state update: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if expectedState != "DELETED" && nextState == "DELETED" {
		var binding SessionRuntimeBinding
		var createdAt string
		var oldRuntimeID sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT id, session_id, epoch_id, runtime_id, vmid, generation, state, created_at
			FROM session_runtime_bindings WHERE id = ? AND state = ? AND pending_operation != 'replace'`, id, expectedState).Scan(&binding.ID, &binding.SessionID, &binding.EpochID, &oldRuntimeID, &binding.VMID, &binding.Generation, &binding.State, &createdAt)
		if errors.Is(err, sql.ErrNoRows) {
			return s.runtimeBindingConflictOrNotFound(ctx, tx, id)
		}
		if err != nil {
			return fmt.Errorf("read runtime binding before archival: %w", err)
		}
		if binding.VMID > 0 {
			if _, err := tx.ExecContext(ctx, `INSERT INTO session_runtime_binding_history (runtime_binding_id, session_id, epoch_id, runtime_id, vmid, generation, final_state, created_at, deleted_at)
				VALUES (?, ?, ?, ?, ?, ?, 'DELETED', ?, ?)`, binding.ID, binding.SessionID, binding.EpochID, oldRuntimeID, binding.VMID, binding.Generation, createdAt, formatSessionTime(updatedAt)); err != nil {
				return fmt.Errorf("archive deleted runtime binding: %w", err)
			}
		}
	}
	pending_op := pendingOperationForState(nextState)
	result, err := tx.ExecContext(ctx, `UPDATE session_runtime_bindings SET revision = revision + 1, state = ?, runtime_id = CASE WHEN ? = '' THEN runtime_id ELSE ? END,
		pending_operation = CASE WHEN ? = 'UNKNOWN' THEN pending_operation ELSE ? END,
		tail_op_id = CASE WHEN ? = '' THEN NULL ELSE tail_op_id END,
		stopped_at = CASE WHEN ? = 'STOPPED' AND state != 'STOPPED' THEN ? ELSE stopped_at END,
		stopped_revision = CASE WHEN ? = 'STOPPED' AND state != 'STOPPED' THEN revision + 1 ELSE stopped_revision END,
		updated_at = ?
		WHERE id = ? AND state = ? AND (pending_operation != 'replace' OR ? = 'UNKNOWN') AND (? != 'ALLOCATING' OR pending_operation = 'allocate')`,
		nextState, runtimeID, runtimeID,
		nextState, pending_op, pending_op,
		nextState, formatSessionTime(updatedAt),
		nextState,
		formatSessionTime(updatedAt),
		id, expectedState, nextState, nextState)
	if err != nil {
		return fmt.Errorf("update session runtime binding state: %w", err)
	}
	updated, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read runtime binding update count: %w", err)
	}
	if updated != 1 {
		return s.runtimeBindingConflictOrNotFound(ctx, tx, id)
	}
	if discardedVolumeID != "" {
		if _, err := tx.ExecContext(ctx, `UPDATE sessions SET revision = revision + 1, workspace_volume_id = NULL
			WHERE id = (SELECT session_id FROM session_runtime_bindings WHERE id = ?) AND workspace_volume_id = ?`, id, discardedVolumeID); err != nil {
			return fmt.Errorf("discard Session workspace record: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit runtime binding state update: %w", err)
	}
	return nil
}

func pendingOperationForState(state string) string {
	switch state {
	case "ALLOCATING":
		// No clone has been requested for this generation yet.
		return "allocate"
	case "CREATING":
		return "create"
	case "STARTING", "RESUMING":
		return "start"
	case "STOPPING":
		return "stop"
	case "REPLACING":
		return "replace"
	case "DELETING":
		return "delete"
	default:
		return ""
	}
}

// SessionRuntimeReplacement is the durable intent to replace one exact
// Session runtime generation with one exact target generation on the same
// reserved VMID and persistent workspace volume. INTENT rows survive
// Controller restarts; COMPLETE rows are immutable audit evidence.
type SessionRuntimeReplacement struct {
	RuntimeBindingID  string
	SessionID         string
	EpochID           string
	VMID              int
	SourceGeneration  string
	TargetGeneration  string
	WorkspaceVolumeID string
	State             string
	CreatedAt         time.Time
	CompletedAt       time.Time
	// TargetVMID is the reserved Session VMID of the replacement generation;
	// zero until reserved. Phase records the last external step requested.
	TargetVMID              int
	Phase                   string
	TargetWorkspaceVolumeID string
}

// Replacement phases only advance. A *_requested phase is persisted before
// its single external step is issued, so an ambiguous outcome is resolved by
// observation and never by replaying the step.
const (
	ReplacementReserved         = "reserved"
	ReplacementTargetReserved   = "target_reserved"
	ReplacementCloneRequested   = "clone_requested"
	ReplacementMoveRequested    = "move_requested"
	ReplacementDestroyRequested = "destroy_requested"
)

var ErrSessionRuntimeReplacementNotFound = errors.New("session runtime replacement not found")

const sessionRuntimeReplacementColumns = `runtime_binding_id, session_id, epoch_id, vmid, source_generation, target_generation, workspace_volume_id, state, created_at, completed_at`

const sessionRuntimeReplacementReadColumns = sessionRuntimeReplacementColumns + `, COALESCE(target_vmid, 0), phase, COALESCE(target_workspace_volume_id, '')`

// BeginSessionRuntimeReplacement atomically records the replacement intent and
// moves the exact STOPPED source generation to REPLACING. It must commit before
// any external detach/delete so that an ambiguous outcome cannot lose the
// requested target generation.
func (s *Store) BeginSessionRuntimeReplacement(ctx context.Context, intent SessionRuntimeReplacement) error {
	if intent.RuntimeBindingID == "" || intent.SessionID == "" || intent.EpochID == "" || intent.VMID < SessionVMIDMin || intent.VMID > SessionVMIDMax || intent.SourceGeneration == "" || strings.TrimSpace(intent.TargetGeneration) != intent.TargetGeneration || intent.TargetGeneration == "" || intent.TargetGeneration == intent.SourceGeneration || intent.WorkspaceVolumeID == "" || intent.CreatedAt.IsZero() {
		return fmt.Errorf("%w: binding, session, epoch, VMID, distinct source/target generations, workspace volume, and created_at are required", ErrSessionRuntimeBindingInvalid)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin Session runtime replacement intent: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var sessionID, epochID, state, pending string
	var vmid sql.NullInt64
	var generation, workspace sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT b.session_id, b.epoch_id, b.vmid, b.generation, b.state, b.pending_operation, s.workspace_volume_id
		FROM session_runtime_bindings b JOIN sessions s ON s.id = b.session_id WHERE b.id = ?`, intent.RuntimeBindingID).Scan(&sessionID, &epochID, &vmid, &generation, &state, &pending, &workspace)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSessionRuntimeBindingNotFound
	}
	if err != nil {
		return fmt.Errorf("read Session runtime before replacement intent: %w", err)
	}
	if state != "STOPPED" || pending != "" || sessionID != intent.SessionID || epochID != intent.EpochID || int(vmid.Int64) != intent.VMID || generation.String != intent.SourceGeneration || workspace.String != intent.WorkspaceVolumeID {
		return fmt.Errorf("%w: replacement intent does not match the exact STOPPED source generation, VMID, and workspace", ErrSessionRuntimeBindingConflict)
	}
	var reused int
	err = tx.QueryRowContext(ctx, `SELECT 1 FROM session_runtime_binding_history WHERE runtime_binding_id = ? AND generation = ?
		UNION ALL SELECT 1 FROM session_runtime_replacements WHERE runtime_binding_id = ? AND (target_generation = ? OR source_generation = ? OR state = 'INTENT') LIMIT 1`,
		intent.RuntimeBindingID, intent.TargetGeneration, intent.RuntimeBindingID, intent.TargetGeneration, intent.SourceGeneration).Scan(&reused)
	if err == nil {
		return fmt.Errorf("%w: target generation was already used or another replacement is pending", ErrSessionRuntimeBindingConflict)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("check Session runtime generation reuse: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO session_runtime_replacements (`+sessionRuntimeReplacementColumns+`, revision, foreign_write)
		VALUES (?, ?, ?, ?, ?, ?, ?, 'INTENT', ?, NULL, 1, 0)`, intent.RuntimeBindingID, intent.SessionID, intent.EpochID, intent.VMID, intent.SourceGeneration, intent.TargetGeneration, intent.WorkspaceVolumeID, formatSessionTime(intent.CreatedAt)); err != nil {
		return fmt.Errorf("record Session runtime replacement intent: %w", err)
	}
	result, err := tx.ExecContext(ctx, `UPDATE session_runtime_bindings SET revision = revision + 1, state = 'REPLACING', pending_operation = 'replace', updated_at = ?
		WHERE id = ? AND state = 'STOPPED' AND pending_operation = '' AND generation = ?`, formatSessionTime(intent.CreatedAt), intent.RuntimeBindingID, intent.SourceGeneration)
	if err != nil {
		return fmt.Errorf("mark Session runtime REPLACING: %w", err)
	}
	if updated, err := result.RowsAffected(); err != nil {
		return fmt.Errorf("read Session runtime replacement update count: %w", err)
	} else if updated != 1 {
		return s.runtimeBindingConflictOrNotFound(ctx, tx, intent.RuntimeBindingID)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit Session runtime replacement intent: %w", err)
	}
	return nil
}

// GetPendingSessionRuntimeReplacement returns the binding's unresolved intent.
func (s *Store) GetPendingSessionRuntimeReplacement(ctx context.Context, bindingID string) (SessionRuntimeReplacement, error) {
	return s.getSessionRuntimeReplacement(ctx, `SELECT `+sessionRuntimeReplacementReadColumns+` FROM session_runtime_replacements WHERE runtime_binding_id = ? AND state = 'INTENT'`, bindingID)
}

// GetSessionRuntimeReplacement returns the replacement that targeted generation.
func (s *Store) GetSessionRuntimeReplacement(ctx context.Context, bindingID, targetGeneration string) (SessionRuntimeReplacement, error) {
	return s.getSessionRuntimeReplacement(ctx, `SELECT `+sessionRuntimeReplacementReadColumns+` FROM session_runtime_replacements WHERE runtime_binding_id = ? AND target_generation = ?`, bindingID, targetGeneration)
}

func (s *Store) getSessionRuntimeReplacement(ctx context.Context, query string, args ...any) (SessionRuntimeReplacement, error) {
	var intent SessionRuntimeReplacement
	var createdAt string
	var completedAt sql.NullString
	err := s.db.QueryRowContext(ctx, query, args...).Scan(&intent.RuntimeBindingID, &intent.SessionID, &intent.EpochID, &intent.VMID, &intent.SourceGeneration, &intent.TargetGeneration, &intent.WorkspaceVolumeID, &intent.State, &createdAt, &completedAt, &intent.TargetVMID, &intent.Phase, &intent.TargetWorkspaceVolumeID)
	if errors.Is(err, sql.ErrNoRows) {
		return SessionRuntimeReplacement{}, ErrSessionRuntimeReplacementNotFound
	}
	if err != nil {
		return SessionRuntimeReplacement{}, fmt.Errorf("read Session runtime replacement: %w", err)
	}
	if intent.CreatedAt, err = parseSessionTime(createdAt); err != nil {
		return SessionRuntimeReplacement{}, fmt.Errorf("parse replacement created_at: %w", err)
	}
	if completedAt.Valid {
		if intent.CompletedAt, err = parseSessionTime(completedAt.String); err != nil {
			return SessionRuntimeReplacement{}, fmt.Errorf("parse replacement completed_at: %w", err)
		}
	}
	return intent, nil
}

// ReserveSessionRuntimeReplacementTarget atomically records the exact,
// preflighted Session VMID the replacement generation will be cloned to. The
// VMID must be free of every live binding and every other pending target.
func (s *Store) ReserveSessionRuntimeReplacementTarget(ctx context.Context, bindingID, targetGeneration string, vmid int, at time.Time) error {
	if bindingID == "" || targetGeneration == "" || vmid < SessionVMIDMin || vmid > SessionVMIDMax || at.IsZero() {
		return fmt.Errorf("%w: binding, target generation, in-range VMID, and time are required", ErrSessionRuntimeBindingInvalid)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin replacement target reservation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var phase string
	var current sql.NullInt64
	err = tx.QueryRowContext(ctx, `SELECT phase, target_vmid FROM session_runtime_replacements WHERE runtime_binding_id = ? AND target_generation = ? AND state = 'INTENT'`, bindingID, targetGeneration).Scan(&phase, &current)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (phase != ReplacementReserved || current.Valid)) {
		return fmt.Errorf("%w: no unreserved pending replacement to %s", ErrSessionRuntimeBindingConflict, targetGeneration)
	}
	if err != nil {
		return fmt.Errorf("read pending replacement: %w", err)
	}
	var taken int
	err = tx.QueryRowContext(ctx, `SELECT 1 FROM session_runtime_bindings WHERE vmid = ? AND state != 'DELETED'
		UNION ALL SELECT 1 FROM session_runtime_replacements WHERE state = 'INTENT' AND target_vmid = ? LIMIT 1`, vmid, vmid).Scan(&taken)
	if err == nil {
		return fmt.Errorf("VMID %d: %w", vmid, ErrSessionRuntimeVMIDReserved)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("check replacement target VMID: %w", err)
	}
	result, err := tx.ExecContext(ctx, `UPDATE session_runtime_replacements SET revision = revision + 1, target_vmid = ?, phase = ? WHERE runtime_binding_id = ? AND target_generation = ? AND state = 'INTENT' AND phase = ? AND target_vmid IS NULL`,
		vmid, ReplacementTargetReserved, bindingID, targetGeneration, ReplacementReserved)
	if err != nil {
		return fmt.Errorf("reserve replacement target VMID: %w", err)
	}
	if updated, err := result.RowsAffected(); err != nil {
		return fmt.Errorf("read replacement target reservation count: %w", err)
	} else if updated != 1 {
		return fmt.Errorf("%w: replacement target was reserved concurrently", ErrSessionRuntimeBindingConflict)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit replacement target reservation: %w", err)
	}
	return nil
}

func replacementPhaseRank(phase string) int {
	switch phase {
	case ReplacementReserved:
		return 0
	case ReplacementTargetReserved:
		return 1
	case ReplacementCloneRequested:
		return 2
	case ReplacementMoveRequested:
		return 3
	case ReplacementDestroyRequested:
		return 4
	default:
		return -1
	}
}

// AdvanceSessionRuntimeReplacement moves a pending intent exactly one phase
// forward with compare-and-set. Entering destroy_requested records the
// workspace volume observed on the target guest after the move.
func (s *Store) AdvanceSessionRuntimeReplacement(ctx context.Context, bindingID, targetGeneration, from, to, targetWorkspace string) error {
	if bindingID == "" || targetGeneration == "" || replacementPhaseRank(from) < 1 || replacementPhaseRank(to) != replacementPhaseRank(from)+1 {
		return fmt.Errorf("%w: replacement may only advance one phase from a reserved target", ErrSessionRuntimeBindingInvalid)
	}
	if (to == ReplacementDestroyRequested) != (targetWorkspace != "") || (targetWorkspace != "" && !strings.HasPrefix(targetWorkspace, "pool:")) {
		return fmt.Errorf("%w: a pool workspace volume is required exactly when entering %s", ErrSessionRuntimeBindingInvalid, ReplacementDestroyRequested)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin replacement advance: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	result, err := tx.ExecContext(ctx, `UPDATE session_runtime_replacements SET
		revision = revision + 1,
		phase = ?,
		target_workspace_volume_id = CASE WHEN ? = '' THEN target_workspace_volume_id ELSE ? END
		WHERE runtime_binding_id = ? AND target_generation = ? AND state = 'INTENT' AND phase = ?`,
		to, targetWorkspace, targetWorkspace, bindingID, targetGeneration, from)
	if err != nil {
		return fmt.Errorf("advance Session runtime replacement: %w", err)
	}
	updated, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read replacement advance count: %w", err)
	}
	if updated != 1 {
		return fmt.Errorf("%w: replacement to %s is not in phase %s", ErrSessionRuntimeBindingConflict, targetGeneration, from)
	}
	return tx.Commit()
}

// CompleteSessionRuntimeReplacement resolves the exact pending intent after
// the caller has observed the target generation holding the moved workspace
// and the source guest missing. In one transaction it archives the source
// generation, rebinds the epoch to the target VMID/generation as CREATING
// (the clone already exists), moves the Session workspace record, and marks
// the intent COMPLETE.
func (s *Store) CompleteSessionRuntimeReplacement(ctx context.Context, id, sourceGeneration, targetGeneration string, updatedAt time.Time) error {
	if id == "" || sourceGeneration == "" || targetGeneration == "" || updatedAt.IsZero() {
		return fmt.Errorf("%w: binding id, source/target generations, and updated_at are required", ErrSessionRuntimeBindingInvalid)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin Session runtime replacement completion: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var sourceVMID, targetVMID int
	var sourceWorkspace, targetWorkspace, repState string
	var repRevision int64
	var phaseOpID sql.NullString
	var phaseOpIssuedRevision sql.NullInt64
	var phaseTaskUPID sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT vmid, workspace_volume_id, target_vmid, target_workspace_volume_id, state, revision, phase_op_id, phase_op_issued_revision, phase_task_upid FROM session_runtime_replacements
		WHERE runtime_binding_id = ? AND source_generation = ? AND target_generation = ? AND phase = ? AND target_vmid IS NOT NULL AND target_workspace_volume_id IS NOT NULL`,
		id, sourceGeneration, targetGeneration, ReplacementDestroyRequested).Scan(&sourceVMID, &sourceWorkspace, &targetVMID, &targetWorkspace, &repState, &repRevision, &phaseOpID, &phaseOpIssuedRevision, &phaseTaskUPID)
	if errors.Is(err, sql.ErrNoRows) || (repState != "INTENT" && repState != "COMPLETE") {
		return fmt.Errorf("%w: no replacement %s -> %s awaiting completion", ErrSessionRuntimeBindingConflict, sourceGeneration, targetGeneration)
	}
	if err != nil {
		return fmt.Errorf("read Session runtime replacement intent: %w", err)
	}
	var binding SessionRuntimeBinding
	var runtimeID sql.NullString
	var createdAt string
	err = tx.QueryRowContext(ctx, `SELECT id, session_id, epoch_id, runtime_id, vmid, generation, state, created_at FROM session_runtime_bindings
		WHERE id = ? AND state IN ('REPLACING', 'UNKNOWN') AND pending_operation = 'replace' AND generation = ? AND vmid = ?`, id, sourceGeneration, sourceVMID).Scan(&binding.ID, &binding.SessionID, &binding.EpochID, &runtimeID, &binding.VMID, &binding.Generation, &binding.State, &createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return s.runtimeBindingConflictOrNotFound(ctx, tx, id)
	}
	if err != nil {
		return fmt.Errorf("read replaced Session runtime generation: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO session_runtime_binding_history (runtime_binding_id, session_id, epoch_id, runtime_id, vmid, generation, final_state, created_at, deleted_at)
		VALUES (?, ?, ?, ?, ?, ?, 'DELETED', ?, ?)`, binding.ID, binding.SessionID, binding.EpochID, runtimeID, binding.VMID, binding.Generation, createdAt, formatSessionTime(updatedAt)); err != nil {
		return fmt.Errorf("archive replaced Session runtime generation: %w", err)
	}
	// Release the target reservation and complete the replacement.
	if repState == "INTENT" {
		if !phaseOpID.Valid || phaseOpID.String == "" {
			destroyOpID := fmt.Sprintf("op-destroy-%d", time.Now().UnixNano())
			issuedRev := repRevision + 1
			_, err = tx.ExecContext(ctx, `UPDATE session_runtime_replacements SET
				revision = ?,
				phase_op_id = ?,
				phase_op_kind = 'destroy',
				phase_target_vmid = ?,
				phase_op_issued_at = ?,
				phase_op_issued_revision = ?
				WHERE runtime_binding_id = ? AND target_generation = ? AND state = 'INTENT' AND revision = ?`,
				issuedRev, destroyOpID, sourceVMID, formatSessionTime(updatedAt), issuedRev, id, targetGeneration, repRevision)
			if err != nil {
				return fmt.Errorf("open destroy issuance on replacement: %w", err)
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO session_op_settlements (
				op_id, table_name, row_id, row_generation,
				kind, vmid, issued_revision,
				evidence, upid, node, outcome,
				settled_revision, settled_at
			) VALUES (?, 'session_runtime_replacements', ?, ?, 'destroy', ?, ?, 'S0', NULL, NULL, 'succeeded', ?, ?)`,
				destroyOpID, id, targetGeneration, sourceVMID, issuedRev, issuedRev, formatSessionTime(updatedAt))
			if err != nil {
				return fmt.Errorf("insert destroy settlement on replacement: %w", err)
			}
			_, err = tx.ExecContext(ctx, `UPDATE session_runtime_replacements SET
				revision = revision + 1,
				state = 'COMPLETE',
				phase_op_id = NULL,
				phase_op_kind = NULL,
				phase_target_vmid = NULL,
				phase_op_issued_at = NULL,
				phase_op_issued_revision = NULL,
				phase_task_upid = NULL,
				completed_at = ?
				WHERE runtime_binding_id = ? AND target_generation = ? AND state = 'INTENT' AND revision = ?`,
				formatSessionTime(updatedAt), id, targetGeneration, issuedRev)
			if err != nil {
				return fmt.Errorf("complete Session runtime replacement intent: %w", err)
			}
		} else {
			var upidArg any
			if phaseTaskUPID.Valid && phaseTaskUPID.String != "" {
				upidArg = phaseTaskUPID.String
			}
			evidenceKind := "S0"
			if upidArg != nil {
				evidenceKind = "S1"
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO session_op_settlements (
				op_id, table_name, row_id, row_generation,
				kind, vmid, issued_revision,
				evidence, upid, node, outcome,
				settled_revision, settled_at
			) VALUES (?, 'session_runtime_replacements', ?, ?, 'destroy', ?, ?, ?, ?, NULL, 'succeeded', ?, ?)`,
				phaseOpID.String, id, targetGeneration, sourceVMID, phaseOpIssuedRevision.Int64, evidenceKind, upidArg, repRevision, formatSessionTime(updatedAt))
			if err != nil {
				return fmt.Errorf("insert destroy settlement on replacement: %w", err)
			}
			_, err = tx.ExecContext(ctx, `UPDATE session_runtime_replacements SET
				revision = revision + 1,
				state = 'COMPLETE',
				phase_op_id = NULL,
				phase_op_kind = NULL,
				phase_target_vmid = NULL,
				phase_op_issued_at = NULL,
				phase_op_issued_revision = NULL,
				phase_task_upid = NULL,
				completed_at = ?
				WHERE runtime_binding_id = ? AND target_generation = ? AND state = 'INTENT' AND revision = ?`,
				formatSessionTime(updatedAt), id, targetGeneration, repRevision)
			if err != nil {
				return fmt.Errorf("complete Session runtime replacement intent: %w", err)
			}
		}
	}
	result, err := tx.ExecContext(ctx, `UPDATE session_runtime_bindings SET revision = revision + 1, vmid = ?, generation = ?, runtime_id = NULL, state = 'CREATING', pending_operation = 'create', updated_at = ?
		WHERE id = ? AND state = ? AND pending_operation = 'replace' AND generation = ? AND vmid = ?`, targetVMID, targetGeneration, formatSessionTime(updatedAt), id, binding.State, sourceGeneration, sourceVMID)
	if err != nil {
		return fmt.Errorf("rebind Session runtime to replacement VMID: %w", err)
	}
	if updated, err := result.RowsAffected(); err != nil {
		return fmt.Errorf("read Session runtime replacement update count: %w", err)
	} else if updated != 1 {
		return s.runtimeBindingConflictOrNotFound(ctx, tx, id)
	}
	result, err = tx.ExecContext(ctx, `UPDATE sessions SET revision = revision + 1, workspace_volume_id = ? WHERE id = ? AND workspace_volume_id = ?`, targetWorkspace, binding.SessionID, sourceWorkspace)
	if err != nil {
		return fmt.Errorf("move Session workspace record: %w", err)
	}
	if updated, err := result.RowsAffected(); err != nil {
		return fmt.Errorf("read Session workspace move count: %w", err)
	} else if updated != 1 {
		return fmt.Errorf("%w: Session workspace record changed during replacement", ErrSessionRuntimeBindingConflict)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit Session runtime replacement: %w", err)
	}
	return nil
}

// ClearSessionRuntimeReplacementUnknown records that observation proved the
// last ambiguous replacement step did not happen: UNKNOWN returns to
// REPLACING with the same pending intent, so the step may be issued again.
func (s *Store) ClearSessionRuntimeReplacementUnknown(ctx context.Context, id, sourceGeneration string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE session_runtime_bindings SET revision = revision + 1, state = 'REPLACING'
		WHERE id = ? AND state = 'UNKNOWN' AND pending_operation = 'replace' AND generation = ?
		AND EXISTS (SELECT 1 FROM session_runtime_replacements WHERE runtime_binding_id = ? AND source_generation = ? AND state = 'INTENT' AND phase = 'move_requested')`, id, sourceGeneration, id, sourceGeneration)
	if err != nil {
		return fmt.Errorf("clear Session runtime replacement UNKNOWN: %w", err)
	}
	if updated, err := result.RowsAffected(); err != nil {
		return fmt.Errorf("read replacement UNKNOWN clear count: %w", err)
	} else if updated != 1 {
		return fmt.Errorf("%w: no UNKNOWN pending replacement to clear", ErrSessionRuntimeBindingConflict)
	}
	return nil
}

// DiscardSessionWorkspaceVolume clears the Session workspace record after the
// volume was deliberately destroyed with its runtime. It is idempotent and
// refuses to clear a different volume than the one discarded.
func (s *Store) DiscardSessionWorkspaceVolume(ctx context.Context, sessionID, volumeID string) error {
	if sessionID == "" || !strings.HasPrefix(volumeID, "pool:") {
		return fmt.Errorf("%w: Session ID and discarded pool volume are required", ErrSessionInvalid)
	}
	result, err := s.db.ExecContext(ctx, `UPDATE sessions SET revision = revision + 1, workspace_volume_id = NULL WHERE id = ? AND workspace_volume_id = ?`, sessionID, volumeID)
	if err != nil {
		return fmt.Errorf("discard Session workspace record: %w", err)
	}
	if updated, err := result.RowsAffected(); err != nil {
		return fmt.Errorf("read Session workspace discard count: %w", err)
	} else if updated == 1 {
		return nil
	}
	var current sql.NullString
	if err := s.db.QueryRowContext(ctx, `SELECT workspace_volume_id FROM sessions WHERE id = ?`, sessionID).Scan(&current); errors.Is(err, sql.ErrNoRows) {
		return ErrSessionNotFound
	} else if err != nil {
		return fmt.Errorf("check Session workspace record: %w", err)
	}
	if current.Valid && current.String != "" {
		return fmt.Errorf("%w: Session workspace record is a different volume", ErrSessionInvalid)
	}
	return nil
}

func (s *Store) runtimeBindingConflictOrNotFound(ctx context.Context, tx *sql.Tx, id string) error {
	var exists int
	if err := tx.QueryRowContext(ctx, "SELECT 1 FROM session_runtime_bindings WHERE id = ?", id).Scan(&exists); errors.Is(err, sql.ErrNoRows) {
		return ErrSessionRuntimeBindingNotFound
	} else if err != nil {
		return fmt.Errorf("check runtime binding after state conflict: %w", err)
	}
	return ErrSessionRuntimeBindingConflict
}

func validSessionRuntimeBindingState(state string) bool {
	switch state {
	case "ALLOCATING", "CREATING", "STARTING", "READY", "STOPPING", "STOPPED", "RESUMING", "REPLACING", "UNKNOWN", "FAILED", "DELETING", "DELETED":
		return true
	default:
		return false
	}
}

func validSessionRuntimeTransition(from, to string) bool {
	if from == to {
		return true
	}
	allowed := map[string]map[string]bool{
		"ALLOCATING": {"CREATING": true, "UNKNOWN": true, "FAILED": true},
		"CREATING":   {"STARTING": true, "UNKNOWN": true, "FAILED": true},
		"STARTING":   {"READY": true, "STOPPING": true, "STOPPED": true, "UNKNOWN": true, "FAILED": true},
		"READY":      {"STOPPING": true, "UNKNOWN": true},
		"STOPPING":   {"STOPPED": true, "UNKNOWN": true},
		"STOPPED":    {"RESUMING": true, "DELETING": true, "UNKNOWN": true},
		"RESUMING":   {"READY": true, "STOPPED": true, "UNKNOWN": true, "FAILED": true},
		"REPLACING":  {"UNKNOWN": true},
		"UNKNOWN":    {"ALLOCATING": true, "CREATING": true, "STARTING": true, "READY": true, "STOPPING": true, "STOPPED": true, "FAILED": true, "DELETING": true, "DELETED": true},
		"FAILED":     {"DELETING": true},
		"DELETING":   {"DELETED": true, "UNKNOWN": true},
	}
	return allowed[from][to]
}
