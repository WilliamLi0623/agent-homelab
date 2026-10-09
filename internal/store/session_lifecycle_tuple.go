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
	ProviderThreadIDNull       bool
	ThreadModelProvider        string
	ThreadModelProviderNull    bool
	ThreadModel                string
	ThreadModelNull            bool
	ThreadEffort               string
	ThreadEffortNull           bool
	ThreadStartIntentAt        string
	ThreadStartIntentAtNull    bool
	ThreadStartGeneration      string
	ThreadStartGenerationNull  bool
	ThreadStartBindingRevision int64
	ThreadStartBindingRevNull  bool
	ThreadStartStrayThreadID   string
	ThreadStartStrayIDNull     bool
	LoginFenceGeneration       string
	LoginFenceGenerationNull   bool
	LoginFenceVMID             int
	LoginFenceVMIDNull         bool
	LoginFenceBindingRevision  int64
	LoginFenceBindingRevNull   bool
	ForeignWrite               bool
	HigherSequenceExists       bool
}

// LifecycleBinding holds the snapshot fields for the epoch's binding row.
type LifecycleBinding struct {
	ID                  string
	Generation          string
	VMID                int
	State               string
	Revision            int64
	PendingOperation    string
	PendingOpID         string
	PendingOpIDNull     bool
	PendingTaskUPID     string
	PendingTaskUPIDNull bool
	ForeignWrite        bool
	StoppedRevision     int64
	StoppedRevisionNull bool
}

// LifecycleReplacement holds the snapshot fields for an open replacement row (state INTENT).
type LifecycleReplacement struct {
	RuntimeBindingID  string
	TargetGeneration  string
	State             string
	Revision          int64
	Phase             string
	PhaseOpID         string
	PhaseOpIDNull     bool
	TargetVMID        int
	TargetVMIDNull    bool
	PhaseTaskUPID     string
	PhaseTaskUPIDNull bool
	ForeignWrite      bool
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
	var runtimeBindingID, providerThreadID, intentAt, threadGeneration, strayThreadID sql.NullString
	var threadBindingRevision, loginFenceVMID, loginFenceBindingRevision sql.NullInt64
	var threadModelProvider, threadModel, threadEffort, loginFenceGeneration sql.NullString
	err = conn.QueryRowContext(ctx, `SELECT id, sequence, state, revision, foreign_write,
			runtime_binding_id, provider_thread_id, thread_start_intent_at, thread_start_generation,
			thread_start_binding_revision, thread_start_stray_thread_id,
			thread_model_provider, thread_model, thread_effort,
			login_fence_generation, login_fence_vmid, login_fence_binding_revision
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
		&providerThreadID,
		&intentAt,
		&threadGeneration,
		&threadBindingRevision,
		&strayThreadID,
		&threadModelProvider,
		&threadModel,
		&threadEffort,
		&loginFenceGeneration,
		&loginFenceVMID,
		&loginFenceBindingRevision,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return LifecycleTuple{}, ErrLifecycleNoEpoch
		}
		return LifecycleTuple{}, fmt.Errorf("read current epoch tuple: %w", err)
	}
	tuple.Epoch.ForeignWrite = epochForeignWrite != 0
	tuple.Epoch.ProviderThreadID, tuple.Epoch.ProviderThreadIDNull = providerThreadID.String, !providerThreadID.Valid
	tuple.Epoch.ThreadModelProvider, tuple.Epoch.ThreadModelProviderNull = threadModelProvider.String, !threadModelProvider.Valid
	tuple.Epoch.ThreadModel, tuple.Epoch.ThreadModelNull = threadModel.String, !threadModel.Valid
	tuple.Epoch.ThreadEffort, tuple.Epoch.ThreadEffortNull = threadEffort.String, !threadEffort.Valid
	tuple.Epoch.ThreadStartIntentAt, tuple.Epoch.ThreadStartIntentAtNull = intentAt.String, !intentAt.Valid
	tuple.Epoch.ThreadStartGeneration, tuple.Epoch.ThreadStartGenerationNull = threadGeneration.String, !threadGeneration.Valid
	tuple.Epoch.ThreadStartBindingRevision, tuple.Epoch.ThreadStartBindingRevNull = threadBindingRevision.Int64, !threadBindingRevision.Valid
	tuple.Epoch.ThreadStartStrayThreadID, tuple.Epoch.ThreadStartStrayIDNull = strayThreadID.String, !strayThreadID.Valid
	tuple.Epoch.LoginFenceGeneration, tuple.Epoch.LoginFenceGenerationNull = loginFenceGeneration.String, !loginFenceGeneration.Valid
	tuple.Epoch.LoginFenceVMID, tuple.Epoch.LoginFenceVMIDNull = int(loginFenceVMID.Int64), !loginFenceVMID.Valid
	tuple.Epoch.LoginFenceBindingRevision, tuple.Epoch.LoginFenceBindingRevNull = loginFenceBindingRevision.Int64, !loginFenceBindingRevision.Valid
	tuple.Epoch.HigherSequenceExists = false // false by construction

	// 3. Binding (if the epoch has runtime_binding_id)
	if runtimeBindingID.Valid {
		var bindForeignWrite int
		var bindingEpochID string
		var pendingOpID, pendingTaskUPID sql.NullString
		var stoppedRevision sql.NullInt64
		err = conn.QueryRowContext(ctx, `SELECT id, epoch_id, generation, COALESCE(vmid, 0), state, revision,
				pending_operation,
				pending_op_id,
				pending_task_upid,
				foreign_write,
				stopped_revision
			FROM session_runtime_bindings
			WHERE id = ? AND session_id = ?`, runtimeBindingID.String, sessionID).Scan(
			&tuple.Binding.ID,
			&bindingEpochID,
			&tuple.Binding.Generation,
			&tuple.Binding.VMID,
			&tuple.Binding.State,
			&tuple.Binding.Revision,
			&tuple.Binding.PendingOperation,
			&pendingOpID,
			&pendingTaskUPID,
			&bindForeignWrite,
			&stoppedRevision,
		)
		if err != nil {
			if !errors.Is(err, sql.ErrNoRows) {
				return LifecycleTuple{}, fmt.Errorf("read binding tuple: %w", err)
			}
			return LifecycleTuple{}, fmt.Errorf("%w: epoch %s references missing binding %s", ErrSessionRuntimeBindingInvalid, tuple.Epoch.ID, runtimeBindingID.String)
		} else {
			if bindingEpochID != tuple.Epoch.ID {
				return LifecycleTuple{}, fmt.Errorf("%w: binding %s belongs to epoch %s, not %s", ErrSessionRuntimeBindingInvalid, runtimeBindingID.String, bindingEpochID, tuple.Epoch.ID)
			}
			tuple.HasBinding = true
			tuple.Binding.ForeignWrite = bindForeignWrite != 0
			tuple.Binding.PendingOpID, tuple.Binding.PendingOpIDNull = pendingOpID.String, !pendingOpID.Valid
			tuple.Binding.PendingTaskUPID, tuple.Binding.PendingTaskUPIDNull = pendingTaskUPID.String, !pendingTaskUPID.Valid
			tuple.Binding.StoppedRevision, tuple.Binding.StoppedRevisionNull = stoppedRevision.Int64, !stoppedRevision.Valid

			// 4. Open replacement row if any (state INTENT for that binding)
			var repForeignWrite int
			var phaseOpID, phaseTaskUPID sql.NullString
			var targetVMID sql.NullInt64
			err = conn.QueryRowContext(ctx, `SELECT runtime_binding_id, target_generation, state, revision, phase,
					phase_op_id,
					target_vmid,
					phase_task_upid,
					foreign_write
				FROM session_runtime_replacements
				WHERE runtime_binding_id = ? AND state = 'INTENT'
				LIMIT 1`, runtimeBindingID).Scan(
				&tuple.Replacement.RuntimeBindingID,
				&tuple.Replacement.TargetGeneration,
				&tuple.Replacement.State,
				&tuple.Replacement.Revision,
				&tuple.Replacement.Phase,
				&phaseOpID,
				&targetVMID,
				&phaseTaskUPID,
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
				tuple.Replacement.PhaseOpID, tuple.Replacement.PhaseOpIDNull = phaseOpID.String, !phaseOpID.Valid
				tuple.Replacement.TargetVMID, tuple.Replacement.TargetVMIDNull = int(targetVMID.Int64), !targetVMID.Valid
				tuple.Replacement.PhaseTaskUPID, tuple.Replacement.PhaseTaskUPIDNull = phaseTaskUPID.String, !phaseTaskUPID.Valid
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
