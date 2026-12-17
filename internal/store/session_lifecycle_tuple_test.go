package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestLifecycle_ReadLifecycleTuple_Comprehensive(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_tuple.sqlite"))
	defer s.Close()

	now := time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC)
	formattedNow := formatSessionTime(now)
	sessionID := "s-tuple-1"
	epochID := "e-tuple-1"
	bindingID := "b-tuple-1"

	// 1. Insert session with revision=1, foreign_write=0, workspace_volume_id NULL
	_, err := s.db.ExecContext(ctx, `INSERT INTO sessions (
		id, title, state, preferred_backend, created_at, updated_at, revision, foreign_write, workspace_volume_id
	) VALUES (?, 'Tuple Test', 'PROVISIONING', 'codex-a', ?, ?, 1, 0, NULL)`,
		sessionID, formattedNow, formattedNow,
	)
	if err != nil {
		t.Fatalf("insert session: %v", err)
	}

	// 2. Insert epoch with revision=1, foreign_write=0, sequence=1, NULL runtime_binding_id, provider_thread_id, thread_start_*
	_, err = s.db.ExecContext(ctx, `INSERT INTO session_epochs (
		id, session_id, sequence, backend, identity_id, state, started_at,
		revision, foreign_write, runtime_binding_id, provider_thread_id,
		thread_start_intent_at, thread_start_generation, thread_start_binding_revision, thread_start_stray_thread_id
	) VALUES (?, ?, 1, 'codex-a', 'id-a', 'STARTING', ?,
		1, 0, NULL, 'th-1',
		?, 'gen-1', 1, ''
	)`, epochID, sessionID, formattedNow, formattedNow)
	if err != nil {
		t.Fatalf("insert epoch: %v", err)
	}

	// 3. Insert binding with revision=1, foreign_write=0, pending_operation, pending_op_id, stopped_revision
	_, err = s.db.ExecContext(ctx, `INSERT INTO session_runtime_bindings (
		id, session_id, epoch_id, vmid, generation, state, pending_operation,
		created_at, updated_at, revision, foreign_write,
		pending_op_id, pending_op_kind, pending_op_vmid, pending_op_issued_at, pending_op_issued_revision,
		stopped_at, stopped_revision
	) VALUES (?, ?, ?, 4001, 'gen-1', 'READY', 'create',
		?, ?, 1, 0,
		'op-1', 'clone', 4001, ?, 1,
		?, 1
	)`, bindingID, sessionID, epochID, formattedNow, formattedNow, formattedNow, formattedNow)
	if err != nil {
		t.Fatalf("insert binding: %v", err)
	}

	_, err = s.db.ExecContext(ctx, `UPDATE session_epochs SET runtime_binding_id = ? WHERE id = ?`, bindingID, epochID)
	if err != nil {
		t.Fatalf("link epoch to binding: %v", err)
	}

	// 4. Insert replacement with state='INTENT', revision=1, foreign_write=0, phase='clone_requested', phase_op_id
	_, err = s.db.ExecContext(ctx, `INSERT INTO session_runtime_replacements (
		runtime_binding_id, session_id, epoch_id, vmid, source_generation, target_generation,
		workspace_volume_id, state, created_at, target_vmid, phase,
		revision, foreign_write, phase_op_id, phase_op_kind, phase_target_vmid, phase_op_issued_at, phase_op_issued_revision
	) VALUES (?, ?, ?, 4001, 'gen-1', 'gen-2',
		'pool:ws-1', 'INTENT', ?, 4002, 'clone_requested',
		1, 0, 'pop-1', 'clone', 4002, ?, 1
	)`, bindingID, sessionID, epochID, formattedNow, formattedNow)
	if err != nil {
		t.Fatalf("insert replacement: %v", err)
	}

	// Read tuple
	tuple1, err := s.ReadLifecycleTuple(ctx, sessionID)
	if err != nil {
		t.Fatalf("ReadLifecycleTuple: %v", err)
	}

	// Verify all fields populated
	if tuple1.Session.ID != sessionID || tuple1.Session.State != "PROVISIONING" || tuple1.Session.Revision != 1 || !tuple1.Session.WorkspaceVolumeNull || tuple1.Session.ForeignWrite {
		t.Fatalf("unexpected Session fields: %+v", tuple1.Session)
	}
	if tuple1.Epoch.ID != epochID || tuple1.Epoch.Sequence != 1 || tuple1.Epoch.State != "STARTING" || tuple1.Epoch.Revision != 1 ||
		tuple1.Epoch.ProviderThreadID != "th-1" || tuple1.Epoch.ThreadStartGeneration != "gen-1" || tuple1.Epoch.ThreadStartBindingRevision != 1 ||
		tuple1.Epoch.ForeignWrite || tuple1.Epoch.HigherSequenceExists {
		t.Fatalf("unexpected Epoch fields: %+v", tuple1.Epoch)
	}
	if !tuple1.HasBinding || tuple1.Binding.ID != bindingID || tuple1.Binding.Generation != "gen-1" || tuple1.Binding.VMID != 4001 ||
		tuple1.Binding.State != "READY" || tuple1.Binding.Revision != 1 || tuple1.Binding.PendingOperation != "create" ||
		tuple1.Binding.PendingOpID != "op-1" || tuple1.Binding.ForeignWrite || tuple1.Binding.StoppedRevision != 1 {
		t.Fatalf("unexpected Binding fields: has=%v %+v", tuple1.HasBinding, tuple1.Binding)
	}
	if !tuple1.HasReplacement || tuple1.Replacement.RuntimeBindingID != bindingID || tuple1.Replacement.TargetGeneration != "gen-2" ||
		tuple1.Replacement.State != "INTENT" || tuple1.Replacement.Revision != 1 || tuple1.Replacement.Phase != "clone_requested" ||
		tuple1.Replacement.PhaseOpID != "pop-1" || tuple1.Replacement.TargetVMID != 4002 || tuple1.Replacement.ForeignWrite {
		t.Fatalf("unexpected Replacement fields: has=%v %+v", tuple1.HasReplacement, tuple1.Replacement)
	}

	// Two reads of unchanged rows must be comparable with == and evaluate to true
	tuple2, err := s.ReadLifecycleTuple(ctx, sessionID)
	if err != nil {
		t.Fatalf("ReadLifecycleTuple second: %v", err)
	}
	if tuple1 != tuple2 {
		t.Fatalf("expected tuple1 == tuple2, got difference: %+v vs %+v", tuple1, tuple2)
	}

	// Modifying session revision makes tuple differ
	_, err = s.db.ExecContext(ctx, `UPDATE sessions SET revision = 2 WHERE id = ?`, sessionID)
	if err != nil {
		t.Fatalf("bump session revision: %v", err)
	}
	tSessBump, err := s.ReadLifecycleTuple(ctx, sessionID)
	if err != nil {
		t.Fatalf("re-read after session bump: %v", err)
	}
	if tSessBump == tuple1 {
		t.Fatalf("expected tuple to differ after session revision bump")
	}
	// Restore session revision for next checks
	_, _ = s.db.ExecContext(ctx, `UPDATE sessions SET revision = 1 WHERE id = ?`, sessionID)

	// Modifying epoch revision makes tuple differ
	_, err = s.db.ExecContext(ctx, `UPDATE session_epochs SET revision = 2 WHERE id = ?`, epochID)
	if err != nil {
		t.Fatalf("bump epoch revision: %v", err)
	}
	tEpochBump, err := s.ReadLifecycleTuple(ctx, sessionID)
	if err != nil {
		t.Fatalf("re-read after epoch bump: %v", err)
	}
	if tEpochBump == tuple1 {
		t.Fatalf("expected tuple to differ after epoch revision bump")
	}
	// Restore epoch revision
	_, _ = s.db.ExecContext(ctx, `UPDATE session_epochs SET revision = 1 WHERE id = ?`, epochID)

	// Modifying binding revision makes tuple differ
	_, err = s.db.ExecContext(ctx, `UPDATE session_runtime_bindings SET revision = 2 WHERE id = ?`, bindingID)
	if err != nil {
		t.Fatalf("bump binding revision: %v", err)
	}
	tBindBump, err := s.ReadLifecycleTuple(ctx, sessionID)
	if err != nil {
		t.Fatalf("re-read after binding bump: %v", err)
	}
	if tBindBump == tuple1 {
		t.Fatalf("expected tuple to differ after binding revision bump")
	}
	// Restore binding revision
	_, _ = s.db.ExecContext(ctx, `UPDATE session_runtime_bindings SET revision = 1 WHERE id = ?`, bindingID)

	// Modifying replacement revision makes tuple differ
	_, err = s.db.ExecContext(ctx, `UPDATE session_runtime_replacements SET revision = 2 WHERE runtime_binding_id = ? AND target_generation = 'gen-2'`, bindingID)
	if err != nil {
		t.Fatalf("bump replacement revision: %v", err)
	}
	tRepBump, err := s.ReadLifecycleTuple(ctx, sessionID)
	if err != nil {
		t.Fatalf("re-read after replacement bump: %v", err)
	}
	if tRepBump == tuple1 {
		t.Fatalf("expected tuple to differ after replacement revision bump")
	}
}

func TestLifecycle_ReadLifecycleTuple_NoBinding(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_nobind.sqlite"))
	defer s.Close()

	now := time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC)
	formattedNow := formatSessionTime(now)
	sessionID := "s-nobind"
	epochID := "e-nobind"

	_, err := s.db.ExecContext(ctx, `INSERT INTO sessions (
		id, title, state, preferred_backend, created_at, updated_at, revision, foreign_write, workspace_volume_id
	) VALUES (?, 'No Bind', 'PROVISIONING', 'codex-a', ?, ?, 1, 0, NULL)`,
		sessionID, formattedNow, formattedNow,
	)
	if err != nil {
		t.Fatalf("insert session: %v", err)
	}

	_, err = s.db.ExecContext(ctx, `INSERT INTO session_epochs (
		id, session_id, sequence, backend, identity_id, state, started_at, revision, foreign_write
	) VALUES (?, ?, 1, 'codex-a', 'id-a', 'STARTING', ?, 1, 0)`,
		epochID, sessionID, formattedNow,
	)
	if err != nil {
		t.Fatalf("insert epoch: %v", err)
	}

	tuple1, err := s.ReadLifecycleTuple(ctx, sessionID)
	if err != nil {
		t.Fatalf("ReadLifecycleTuple: %v", err)
	}

	if tuple1.HasBinding {
		t.Fatalf("expected HasBinding = false")
	}
	if tuple1.HasReplacement {
		t.Fatalf("expected HasReplacement = false")
	}

	tuple2, err := s.ReadLifecycleTuple(ctx, sessionID)
	if err != nil {
		t.Fatalf("ReadLifecycleTuple second: %v", err)
	}
	if tuple1 != tuple2 {
		t.Fatalf("expected tuple1 == tuple2")
	}
}

func TestLifecycle_ReadLifecycleTuple_Errors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_errors.sqlite"))
	defer s.Close()

	now := time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC)
	formattedNow := formatSessionTime(now)

	// Missing session -> ErrSessionNotFound
	_, err := s.ReadLifecycleTuple(ctx, "nonexistent-session")
	if !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("expected ErrSessionNotFound, got %v", err)
	}

	// Session with no epochs -> ErrLifecycleNoEpoch
	sessionID := "s-noepochs"
	_, err = s.db.ExecContext(ctx, `INSERT INTO sessions (
		id, title, state, preferred_backend, created_at, updated_at, revision, foreign_write, workspace_volume_id
	) VALUES (?, 'No Epochs', 'PROVISIONING', 'codex-a', ?, ?, 1, 0, NULL)`,
		sessionID, formattedNow, formattedNow,
	)
	if err != nil {
		t.Fatalf("insert session: %v", err)
	}

	_, err = s.ReadLifecycleTuple(ctx, sessionID)
	if !errors.Is(err, ErrLifecycleNoEpoch) {
		t.Fatalf("expected ErrLifecycleNoEpoch, got %v", err)
	}
}

func TestReview5_TupleRejectsBindingOwnedByAnotherEpoch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "wrong-epoch.sqlite"))
	defer s.Close()
	createFixture(t, s, "s-association", "READY", "e-old", "FAILED", "b-old", "READY")
	// The same-session foreign key accepts this reference. It does not verify
	// that the binding belongs to the new epoch, so the reader must fail closed.
	if err := s.CreateSessionEpoch(ctx, SessionEpoch{
		ID: "e-new", SessionID: "s-association", Sequence: 2,
		Backend: "codex-a", IdentityID: "id-a", State: "STARTING", RuntimeBindingID: "b-old",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadLifecycleTuple(ctx, "s-association"); !errors.Is(err, ErrSessionRuntimeBindingInvalid) {
		t.Fatalf("wrong-epoch binding must fail closed, got %v", err)
	}
}
