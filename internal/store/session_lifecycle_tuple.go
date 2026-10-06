package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

var (
	// ErrLifecycleNoEpoch indicates that the session exists but has no epoch rows.
	ErrLifecycleNoEpoch = errors.New("lifecycle: session has no epoch")
	// ErrLifecycleConflict indicates a decision tuple mismatch or a lost CAS race.
	ErrLifecycleConflict = errors.New("lifecycle: conflict")
)

// LifecycleSession holds the snapshot fields for a Session row.
type LifecycleSession struct {
	ID                  string
	State               string
	Revision            int64
	WorkspaceVolumeNull bool
	ForeignWrite        bool
}

// LifecycleEpoch holds the snapshot fields for the current epoch row.
type LifecycleEpoch struct {
	ID                         string
	Sequence                   int
	State                      string
	Revision                   int64
	ProviderThreadID           string
	ThreadStartIntentAt        string
	ThreadStartGeneration      string
	ThreadStartBindingRevision int64
	ThreadStartStrayThreadID   string
	ForeignWrite               bool
	HigherSequenceExists       bool
}

// LifecycleBinding holds the snapshot fields for the epoch's binding row.
type LifecycleBinding struct {
	ID               string
	Generation       string
	VMID             int
	State            string
	Revision         int64
	PendingOperation string
	PendingOpID      string
	PendingTaskUPID  string
	ForeignWrite     bool
	StoppedRevision  int64
}

// LifecycleReplacement holds the snapshot fields for an open replacement row (state INTENT).
type LifecycleReplacement struct {
	RuntimeBindingID string
	TargetGeneration string
	State            string
	Revision         int64
	Phase            string
	PhaseOpID        string
	TargetVMID       int
	PhaseTaskUPID    string
	ForeignWrite     bool
}

// LifecycleTuple represents the complete decision tuple for session projection.
// It is comparable with == because all nested fields are comparable types without pointers or slices.
type LifecycleTuple struct {
	Session        LifecycleSession
	Epoch          LifecycleEpoch
	HasBinding     bool
	Binding        LifecycleBinding
	HasReplacement bool
	Replacement    LifecycleReplacement
}

func readLifecycleTupleConn(ctx context.Context, conn *sql.Conn, sessionID string) (LifecycleTuple, error) {
	var tuple LifecycleTuple

	// 1. Session: id, state, revision, workspace_volume_id IS NULL, foreign_write
	var foreignWrite int
	var wsNull bool
	err := conn.QueryRowContext(ctx, `SELECT id, state, revision, (workspace_volume_id IS NULL), foreign_write
		FROM sessions WHERE id = ?`, sessionID).Scan(
		&tuple.Session.ID,
		&tuple.Session.State,
		&tuple.Session.Revision,
		&wsNull,
		&foreignWrite,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return LifecycleTuple{}, ErrSessionNotFound
		}
		return LifecycleTuple{}, fmt.Errorf("read session tuple: %w", err)
	}
	tuple.Session.WorkspaceVolumeNull = wsNull
	tuple.Session.ForeignWrite = foreignWrite != 0

	// 2. Current epoch (highest sequence)
	var epochForeignWrite int
	var runtimeBindingID string
	err = conn.QueryRowContext(ctx, `SELECT id, sequence, state, revision, foreign_write,
			COALESCE(runtime_binding_id, ''),
			COALESCE(provider_thread_id, ''),
			COALESCE(thread_start_intent_at, ''),
			COALESCE(thread_start_generation, ''),
			COALESCE(thread_start_binding_revision, 0),
			COALESCE(thread_start_stray_thread_id, '')
		FROM session_epochs
		WHERE session_id = ?
		ORDER BY sequence DESC
		LIMIT 1`, sessionID).Scan(
		&tuple.Epoch.ID,
		&tuple.Epoch.Sequence,
		&tuple.Epoch.State,
		&tuple.Epoch.Revision,
		&epochForeignWrite,
		&runtimeBindingID,
		&tuple.Epoch.ProviderThreadID,
		&tuple.Epoch.ThreadStartIntentAt,
		&tuple.Epoch.ThreadStartGeneration,
		&tuple.Epoch.ThreadStartBindingRevision,
		&tuple.Epoch.ThreadStartStrayThreadID,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return LifecycleTuple{}, ErrLifecycleNoEpoch
		}
		return LifecycleTuple{}, fmt.Errorf("read current epoch tuple: %w", err)
	}
	tuple.Epoch.ForeignWrite = epochForeignWrite != 0
	tuple.Epoch.HigherSequenceExists = false // false by construction

	// 3. Binding (if the epoch has runtime_binding_id)
	if runtimeBindingID != "" {
		var bindForeignWrite int
		var bindingEpochID string
		err = conn.QueryRowContext(ctx, `SELECT id, epoch_id, generation, COALESCE(vmid, 0), state, revision,
				pending_operation,
				COALESCE(pending_op_id, ''),
				COALESCE(pending_task_upid, ''),
				foreign_write,
				COALESCE(stopped_revision, 0)
			FROM session_runtime_bindings
			WHERE id = ? AND session_id = ?`, runtimeBindingID, sessionID).Scan(
			&tuple.Binding.ID,
			&bindingEpochID,
			&tuple.Binding.Generation,
			&tuple.Binding.VMID,
			&tuple.Binding.State,
			&tuple.Binding.Revision,
			&tuple.Binding.PendingOperation,
			&tuple.Binding.PendingOpID,
			&tuple.Binding.PendingTaskUPID,
			&bindForeignWrite,
			&tuple.Binding.StoppedRevision,
		)
		if err != nil {
			if !errors.Is(err, sql.ErrNoRows) {
				return LifecycleTuple{}, fmt.Errorf("read binding tuple: %w", err)
			}
			return LifecycleTuple{}, fmt.Errorf("%w: epoch %s references missing binding %s", ErrSessionRuntimeBindingInvalid, tuple.Epoch.ID, runtimeBindingID)
		} else {
			if bindingEpochID != tuple.Epoch.ID {
				return LifecycleTuple{}, fmt.Errorf("%w: binding %s belongs to epoch %s, not %s", ErrSessionRuntimeBindingInvalid, runtimeBindingID, bindingEpochID, tuple.Epoch.ID)
			}
			tuple.HasBinding = true
			tuple.Binding.ForeignWrite = bindForeignWrite != 0

			// 4. Open replacement row if any (state INTENT for that binding)
			var repForeignWrite int
			err = conn.QueryRowContext(ctx, `SELECT runtime_binding_id, target_generation, state, revision, phase,
					COALESCE(phase_op_id, ''),
					COALESCE(target_vmid, 0),
					COALESCE(phase_task_upid, ''),
					foreign_write
				FROM session_runtime_replacements
				WHERE runtime_binding_id = ? AND state = 'INTENT'
				LIMIT 1`, runtimeBindingID).Scan(
				&tuple.Replacement.RuntimeBindingID,
				&tuple.Replacement.TargetGeneration,
				&tuple.Replacement.State,
				&tuple.Replacement.Revision,
				&tuple.Replacement.Phase,
				&tuple.Replacement.PhaseOpID,
				&tuple.Replacement.TargetVMID,
				&tuple.Replacement.PhaseTaskUPID,
				&repForeignWrite,
			)
			if err != nil {
				if !errors.Is(err, sql.ErrNoRows) {
					return LifecycleTuple{}, fmt.Errorf("read replacement tuple: %w", err)
				}
				tuple.HasReplacement = false
			} else {
				tuple.HasReplacement = true
				tuple.Replacement.ForeignWrite = repForeignWrite != 0
			}
		}
	}

	return tuple, nil
}

// ReadLifecycleTuple reads the decision tuple in ONE snapshot (a single read transaction on one dedicated connection).
func (s *Store) ReadLifecycleTuple(ctx context.Context, sessionID string) (LifecycleTuple, error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return LifecycleTuple{}, fmt.Errorf("acquire db connection: %w", err)
	}
	defer conn.Close()

	if _, err := conn.ExecContext(ctx, "BEGIN"); err != nil {
		return LifecycleTuple{}, fmt.Errorf("begin read snapshot: %w", err)
	}
	defer func() {
		_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
	}()

	return readLifecycleTupleConn(ctx, conn, sessionID)
}
