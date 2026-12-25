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
	if err := commitTx(ctx, tx); err != nil {
		return fmt.Errorf("commit session runtime binding: %w", err)
	}
	return nil
}

// ReserveSessionRuntimeBinding reserves one exact, preflighted VMID atomically.
// ErrSessionRuntimeVMIDReserved is returned only when another non-deleted
// binding, replacement target or network hold owns that VMID; callers may
// then probe the next candidate.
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
		AND NOT EXISTS (SELECT 1 FROM session_vmid_net_holds WHERE vmid = ?)
		AND NOT EXISTS (SELECT 1 FROM session_runtime_bindings WHERE vmid = ? AND state != 'DELETED')
		ON CONFLICT(vmid) WHERE vmid IS NOT NULL AND state != 'DELETED' DO NOTHING`, binding.ID, binding.SessionID, binding.EpochID, nullableString(binding.RuntimeID), binding.VMID, binding.Generation, binding.State, formatSessionTime(binding.CreatedAt), formatSessionTime(binding.UpdatedAt), binding.VMID, binding.VMID, binding.VMID)
	if err != nil {
		if isHeldSessionVMIDConflict(err) {
			return SessionRuntimeBinding{}, fmt.Errorf("VMID %d: %w", binding.VMID, ErrSessionRuntimeVMIDReserved)
		}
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
	if err := commitTx(ctx, tx); err != nil {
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
		UNION SELECT target_vmid FROM session_runtime_replacements WHERE state = 'INTENT' AND target_vmid IS NOT NULL
		UNION SELECT vmid FROM session_vmid_net_holds`, SessionVMIDMin, SessionVMIDMax)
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
		if err := commitTx(ctx, tx); err != nil {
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
	result, err := tx.ExecContext(ctx, `UPDATE session_runtime_bindings SET revision = revision + 1, state = ?, runtime_id = CASE WHEN ? = '' THEN runtime_id ELSE ? END,
		pending_operation = CASE WHEN ? = 'UNKNOWN' THEN pending_operation ELSE ? END, updated_at = ?
		WHERE id = ? AND state = ? AND (pending_operation != 'replace' OR ? = 'UNKNOWN') AND (? != 'ALLOCATING' OR pending_operation = 'allocate')`, nextState, runtimeID, runtimeID, nextState, pendingOperationForState(nextState), formatSessionTime(updatedAt), id, expectedState, nextState, nextState)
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
	if err := commitTx(ctx, tx); err != nil {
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
	// This check shares the transaction with the REPLACING write. An earlier
	// Manager preflight alone cannot exclude an epoch identity change.
	var admitted int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM session_epochs e
		JOIN session_runtime_bindings b ON b.id=e.runtime_binding_id
		JOIN sessions s ON s.id=e.session_id
		WHERE e.id=? AND e.session_id=? AND b.id=?
		AND e.foreign_write=0 AND b.foreign_write=0 AND s.foreign_write=0
		AND e.thread_start_intent_at IS NULL AND e.provider_thread_id IS NULL
		AND e.thread_start_stray_thread_id IS NULL AND e.login_fence_generation IS NULL
		AND NOT EXISTS (SELECT 1 FROM session_epochs newer WHERE newer.session_id=e.session_id AND newer.sequence>e.sequence)`,
		intent.EpochID, intent.SessionID, intent.RuntimeBindingID).Scan(&admitted); err != nil {
		return err
	}
	if admitted != 1 {
		return fmt.Errorf("%w: replacement epoch is pinned, fenced, quarantined or superseded", ErrSessionRuntimeBindingConflict)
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
	if err := commitTx(ctx, tx); err != nil {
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

// GetSettledSessionRuntimeReplacement returns the replacement of
// sourceGeneration whose steps are all settled. While the binding still has
// that generation, CompleteSessionRuntimeReplacement has not committed yet.
func (s *Store) GetSettledSessionRuntimeReplacement(ctx context.Context, bindingID, sourceGeneration string) (SessionRuntimeReplacement, error) {
	return s.getSessionRuntimeReplacement(ctx, `SELECT `+sessionRuntimeReplacementReadColumns+` FROM session_runtime_replacements WHERE runtime_binding_id = ? AND source_generation = ? AND state = 'COMPLETE'`, bindingID, sourceGeneration)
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
// VMID must be free of every live binding, pending target and network hold.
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
		UNION ALL SELECT 1 FROM session_runtime_replacements WHERE state = 'INTENT' AND target_vmid = ?
		UNION ALL SELECT 1 FROM session_vmid_net_holds WHERE vmid = ? LIMIT 1`, vmid, vmid, vmid).Scan(&taken)
	if err == nil {
		return fmt.Errorf("VMID %d: %w", vmid, ErrSessionRuntimeVMIDReserved)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("check replacement target VMID: %w", err)
	}
	result, err := tx.ExecContext(ctx, `UPDATE session_runtime_replacements SET revision = revision + 1, target_vmid = ?, phase = ? WHERE runtime_binding_id = ? AND target_generation = ? AND state = 'INTENT' AND phase = ? AND target_vmid IS NULL`,
		vmid, ReplacementTargetReserved, bindingID, targetGeneration, ReplacementReserved)
	if err != nil {
		if isHeldSessionVMIDConflict(err) {
			return fmt.Errorf("VMID %d: %w", vmid, ErrSessionRuntimeVMIDReserved)
		}
		return fmt.Errorf("reserve replacement target VMID: %w", err)
	}
	if updated, err := result.RowsAffected(); err != nil {
		return fmt.Errorf("read replacement target reservation count: %w", err)
	} else if updated != 1 {
		return fmt.Errorf("%w: replacement target was reserved concurrently", ErrSessionRuntimeBindingConflict)
	}
	if err := commitTx(ctx, tx); err != nil {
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
	return fmt.Errorf("%w: replacement phase advances only through an issued and settled operation", ErrSessionRuntimeBindingConflict)
}

// CompleteSessionRuntimeReplacement finalizes a replacement whose external
// operations are already closed and proven by successful settlement rows. It
// never completes the replacement intent itself or infers success from a
// status/readback observation.
func (s *Store) CompleteSessionRuntimeReplacement(ctx context.Context, id, sourceGeneration, targetGeneration string, updatedAt time.Time) error {
	if id == "" || sourceGeneration == "" || targetGeneration == "" || updatedAt.IsZero() {
		return fmt.Errorf("%w: binding id, source/target generations, and updated_at are required", ErrSessionRuntimeBindingInvalid)
	}
	conn, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return fmt.Errorf("begin Session runtime replacement finalization: %w", err)
	}
	defer finish(false)

	var sessionID, epochID, rowSourceGeneration, rowTargetGeneration, sourceWorkspace, targetWorkspace, phase, state string
	var sourceVMID, targetVMID int
	var replacementForeignWrite int
	var phaseOpID sql.NullString
	err = conn.QueryRowContext(ctx, `SELECT session_id, epoch_id, vmid, source_generation, target_generation,
		workspace_volume_id, target_vmid, COALESCE(target_workspace_volume_id, ''), state, phase,
		foreign_write, phase_op_id
		FROM session_runtime_replacements WHERE runtime_binding_id = ? AND source_generation = ? AND target_generation = ?`,
		id, sourceGeneration, targetGeneration).Scan(&sessionID, &epochID, &sourceVMID, &rowSourceGeneration, &rowTargetGeneration,
		&sourceWorkspace, &targetVMID, &targetWorkspace, &state, &phase, &replacementForeignWrite, &phaseOpID)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: no replacement %s -> %s to finalize", ErrSessionRuntimeBindingConflict, sourceGeneration, targetGeneration)
	}
	if err != nil {
		return fmt.Errorf("read Session runtime replacement evidence: %w", err)
	}
	if replacementForeignWrite != 0 {
		return ErrIssuanceQuarantined
	}
	if rowSourceGeneration != sourceGeneration || rowTargetGeneration != targetGeneration || state != "COMPLETE" || phase != ReplacementDestroyRequested || phaseOpID.Valid || targetVMID <= 0 ||
		targetWorkspace == "" || strings.TrimSpace(targetWorkspace) != targetWorkspace || !strings.HasPrefix(targetWorkspace, "pool:") || len(strings.TrimPrefix(targetWorkspace, "pool:")) == 0 {
		return fmt.Errorf("%w: replacement lacks a closed successful destroy settlement and moved pool workspace", ErrSessionRuntimeBindingConflict)
	}

	for _, required := range []struct {
		kind string
		vmid int
	}{{"config", targetVMID}, {"move", targetVMID}, {"destroy", sourceVMID}} {
		var successes, matching int
		if err := conn.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(CASE WHEN vmid = ? THEN 1 ELSE 0 END), 0)
			FROM session_op_settlements WHERE table_name = 'session_runtime_replacements' AND row_id = ? AND row_generation = ? AND kind = ? AND outcome = 'succeeded'`,
			required.vmid, id, targetGeneration, required.kind).Scan(&successes, &matching); err != nil {
			return fmt.Errorf("read successful %s replacement settlement: %w", required.kind, err)
		}
		if successes != 1 || matching != 1 {
			return fmt.Errorf("%w: replacement requires exactly one successful %s settlement for VMID %d", ErrSessionRuntimeBindingConflict, required.kind, required.vmid)
		}
	}
	var attachSuccesses, matchingAttach int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(CASE WHEN vmid = ? THEN 1 ELSE 0 END), 0)
		FROM session_op_settlements WHERE table_name = 'session_runtime_replacements' AND row_id = ? AND row_generation = ? AND kind = 'attach' AND outcome = 'succeeded'`,
		targetVMID, id, targetGeneration).Scan(&attachSuccesses, &matchingAttach); err != nil {
		return fmt.Errorf("read successful attach replacement settlement: %w", err)
	}
	if attachSuccesses > 1 || attachSuccesses != matchingAttach {
		return fmt.Errorf("%w: replacement attach settlement does not match target VMID %d", ErrSessionRuntimeBindingConflict, targetVMID)
	}

	var bindingSessionID, bindingEpochID, bindingGeneration, bindingState, pendingOperation, createdAt string
	var runtimeID, pendingOpID sql.NullString
	var bindingVMID, bindingForeignWrite int
	var bindingRevision int64
	err = conn.QueryRowContext(ctx, `SELECT session_id, epoch_id, runtime_id, vmid, generation, state, pending_operation,
		created_at, revision, foreign_write, pending_op_id FROM session_runtime_bindings WHERE id = ?`, id).Scan(
		&bindingSessionID, &bindingEpochID, &runtimeID, &bindingVMID, &bindingGeneration, &bindingState, &pendingOperation,
		&createdAt, &bindingRevision, &bindingForeignWrite, &pendingOpID)
	if errors.Is(err, sql.ErrNoRows) {
		return s.runtimeBindingConflictOrNotFound(ctx, conn, id)
	}
	if err != nil {
		return fmt.Errorf("read source Session runtime binding: %w", err)
	}
	if bindingSessionID != sessionID || bindingEpochID != epochID || bindingGeneration != sourceGeneration || bindingVMID != sourceVMID ||
		(bindingState != "REPLACING" && bindingState != "UNKNOWN") || pendingOperation != "replace" || pendingOpID.Valid || bindingForeignWrite != 0 {
		if bindingForeignWrite != 0 {
			return ErrIssuanceQuarantined
		}
		return fmt.Errorf("%w: source binding tuple no longer matches replacement", ErrSessionRuntimeBindingConflict)
	}
	var sessionRevision int64
	var currentWorkspace sql.NullString
	var sessionForeignWrite, epochForeignWrite int
	if err := conn.QueryRowContext(ctx, `SELECT s.revision, s.workspace_volume_id, s.foreign_write, e.foreign_write FROM sessions s
		JOIN session_epochs e ON e.session_id = s.id AND e.id = ? WHERE s.id = ?`, epochID, sessionID).Scan(&sessionRevision, &currentWorkspace, &sessionForeignWrite, &epochForeignWrite); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: Session %s or epoch %s is missing", ErrSessionRuntimeBindingConflict, sessionID, epochID)
		}
		return fmt.Errorf("read Session workspace before replacement finalization: %w", err)
	}
	// Quarantine of the owning Session or epoch fences the cutover exactly
	// like quarantine of the binding or the replacement row.
	if sessionForeignWrite != 0 || epochForeignWrite != 0 {
		return ErrIssuanceQuarantined
	}
	if !currentWorkspace.Valid || currentWorkspace.String != sourceWorkspace {
		return fmt.Errorf("%w: Session workspace changed during replacement", ErrSessionRuntimeBindingConflict)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO session_runtime_binding_history (runtime_binding_id, session_id, epoch_id, runtime_id, vmid, generation, final_state, created_at, deleted_at)
		VALUES (?, ?, ?, ?, ?, ?, 'DELETED', ?, ?)`, id, bindingSessionID, bindingEpochID, runtimeID, bindingVMID, bindingGeneration, createdAt, formatSessionTime(updatedAt)); err != nil {
		return fmt.Errorf("archive replaced Session runtime generation: %w", err)
	}
	result, err := conn.ExecContext(ctx, `UPDATE session_runtime_bindings SET revision = revision + 1, vmid = ?, generation = ?, runtime_id = NULL, state = 'CREATING', pending_operation = 'create', updated_at = ?
		WHERE id = ? AND session_id = ? AND epoch_id = ? AND revision = ? AND state = ? AND pending_operation = 'replace' AND pending_op_id IS NULL
		AND generation = ? AND vmid = ? AND foreign_write = 0`, targetVMID, targetGeneration, formatSessionTime(updatedAt), id, sessionID, epochID, bindingRevision, bindingState, sourceGeneration, sourceVMID)
	if err != nil {
		return fmt.Errorf("rebind Session runtime to replacement VMID: %w", err)
	}
	if updated, err := result.RowsAffected(); err != nil {
		return fmt.Errorf("read Session runtime replacement update count: %w", err)
	} else if updated != 1 {
		return s.runtimeBindingConflictOrNotFound(ctx, conn, id)
	}
	result, err = conn.ExecContext(ctx, `UPDATE sessions SET revision = revision + 1, workspace_volume_id = ? WHERE id = ? AND revision = ? AND workspace_volume_id = ? AND foreign_write = 0
		AND EXISTS (SELECT 1 FROM session_epochs e WHERE e.id = ? AND e.session_id = sessions.id AND e.foreign_write = 0)`, targetWorkspace, sessionID, sessionRevision, sourceWorkspace, epochID)
	if err != nil {
		return fmt.Errorf("move Session workspace record: %w", err)
	}
	if updated, err := result.RowsAffected(); err != nil {
		return fmt.Errorf("read Session workspace move count: %w", err)
	} else if updated != 1 {
		return fmt.Errorf("%w: Session workspace record changed during replacement", ErrSessionRuntimeBindingConflict)
	}
	if err := finish(true); err != nil {
		return fmt.Errorf("commit Session runtime replacement finalization: %w", err)
	}
	return nil
}

// ClearSessionRuntimeReplacementUnknown records that observation proved the
// last ambiguous replacement step did not happen: UNKNOWN returns to
// REPLACING with the same pending intent, so the step may be issued again.
func (s *Store) ClearSessionRuntimeReplacementUnknown(ctx context.Context, id, sourceGeneration string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE session_runtime_bindings SET revision = revision + 1, state = 'REPLACING'
		WHERE id = ? AND state = 'UNKNOWN' AND pending_operation = 'replace' AND generation = ? AND foreign_write = 0
		AND EXISTS (SELECT 1 FROM sessions s JOIN session_epochs e ON e.session_id = s.id WHERE s.id = session_runtime_bindings.session_id AND e.id = session_runtime_bindings.epoch_id AND s.foreign_write = 0 AND e.foreign_write = 0)
		AND EXISTS (SELECT 1 FROM session_runtime_replacements WHERE runtime_binding_id = ? AND source_generation = ? AND state = 'INTENT' AND phase = 'move_requested' AND foreign_write = 0)`, id, sourceGeneration, id, sourceGeneration)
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

func (s *Store) runtimeBindingConflictOrNotFound(ctx context.Context, tx interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, id string) error {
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
