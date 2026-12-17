package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

type holdConflictError struct {
	code    int
	message string
}

func TestExactReservationsSkipHistoricalHoldBeforeWrite(t *testing.T) {
	t.Parallel()
	for _, replacement := range []bool{false, true} {
		t.Run(fmt.Sprintf("replacement=%t", replacement), func(t *testing.T) {
			ctx := context.Background()
			s := newStoppedReplacementStore(t, filepath.Join(t.TempDir(), "preflight.sqlite"))
			t.Cleanup(func() { _ = s.Close() })
			now := time.Now().UTC()
			if _, err := s.db.Exec(`INSERT INTO session_runtime_binding_history(runtime_binding_id,session_id,epoch_id,vmid,generation,final_state,created_at,deleted_at) VALUES('binding-1','session-1','epoch-1',4004,'historical-gen','DELETED',?,?)`, formatSessionTime(now), formatSessionTime(now)); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(`INSERT INTO session_net_holds(runtime_binding_id,generation,seq,vmid) VALUES('binding-1','historical-gen',1,4004)`); err != nil {
				t.Fatal(err)
			}
			// A held candidate must be excluded before any reservation write,
			// rather than depending on the literal hold trigger's error text.
			if replacement {
				if err := s.BeginSessionRuntimeReplacement(ctx, replacementIntent("gen-1", "gen-2")); err != nil {
					t.Fatal(err)
				}
				if _, err := s.db.Exec(`CREATE TRIGGER test_reservation_write BEFORE UPDATE OF target_vmid ON session_runtime_replacements WHEN NEW.target_vmid=4004 BEGIN SELECT RAISE(ABORT,'held candidate reached reservation write'); END`); err != nil {
					t.Fatal(err)
				}
				if err := s.ReserveSessionRuntimeReplacementTarget(ctx, "binding-1", "gen-2", 4004, now); !errors.Is(err, ErrSessionRuntimeVMIDReserved) {
					t.Fatalf("held replacement candidate reached write: %v", err)
				}
				pending, err := s.GetPendingSessionRuntimeReplacement(ctx, "binding-1")
				if err != nil || pending.TargetVMID != 0 || pending.Phase != ReplacementReserved {
					t.Fatalf("reservation changed on refusal: %+v %v", pending, err)
				}
			} else {
				if err := s.CreateSession(ctx, Session{ID: "session-2", Title: "reservation", State: "READY", PreferredBackend: "codex-a", CreatedAt: now, UpdatedAt: now}); err != nil {
					t.Fatal(err)
				}
				if err := s.CreateSessionEpoch(ctx, SessionEpoch{ID: "epoch-2", SessionID: "session-2", Sequence: 1, Backend: "codex-a", IdentityID: "identity-a", State: "STARTING", StartedAt: now}); err != nil {
					t.Fatal(err)
				}
				if _, err := s.db.Exec(`CREATE TRIGGER test_reservation_write BEFORE INSERT ON session_runtime_bindings WHEN NEW.id='binding-2' BEGIN SELECT RAISE(ABORT,'held candidate reached reservation write'); END`); err != nil {
					t.Fatal(err)
				}
				if _, err := s.ReserveSessionRuntimeBinding(ctx, SessionRuntimeBinding{ID: "binding-2", SessionID: "session-2", EpochID: "epoch-2", VMID: 4004, Generation: "gen-new", State: "ALLOCATING", CreatedAt: now, UpdatedAt: now}); !errors.Is(err, ErrSessionRuntimeVMIDReserved) {
					t.Fatalf("held binding candidate reached write: %v", err)
				}
			}
		})
	}
}

func TestLegacyAllocatorSkipsHistoricalNetworkHold(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newNetHoldTestStore(t, filepath.Join(t.TempDir(), "allocator.sqlite"), "historical-gen", SessionVMIDMin)
	// Historical mapping remains after its binding was deleted; the subsequent
	// append-only hold must reserve the VMID even though no live binding does.
	if _, err := s.db.Exec(`UPDATE session_runtime_bindings SET state='DELETED',pending_operation='',revision=revision+1 WHERE id='binding-1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO session_net_holds(runtime_binding_id,generation,seq,vmid) VALUES('binding-1','historical-gen',1,?)`, SessionVMIDMin); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := s.CreateSession(ctx, Session{ID: "allocated-session", Title: "allocation", State: "READY", PreferredBackend: "codex-a", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateSessionEpoch(ctx, SessionEpoch{ID: "allocated-epoch", SessionID: "allocated-session", Sequence: 1, Backend: "codex-a", IdentityID: "identity-a", State: "STARTING", StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	got, err := s.AllocateSessionRuntimeBinding(ctx, SessionRuntimeBinding{ID: "allocated-binding", SessionID: "allocated-session", EpochID: "allocated-epoch", Generation: "new-gen", State: "ALLOCATING", CreatedAt: now, UpdatedAt: now})
	if err != nil || got.VMID != SessionVMIDMin+1 {
		t.Fatalf("allocation=%+v %v", got, err)
	}
}

func (e holdConflictError) Error() string { return e.message }
func (e holdConflictError) Code() int     { return e.code }

func TestHeldVMIDConflictClassificationIsNarrow(t *testing.T) {
	t.Parallel()
	const message = "schema17: a held VMID cannot be reserved"
	for _, err := range []error{nil, context.Canceled, errors.New(message), holdConflictError{19, message}, holdConflictError{1811, "another trigger refused"}} {
		if isHeldSessionVMIDConflict(err) {
			t.Fatalf("unrelated error classified as allocator collision: %v", err)
		}
	}
	if !isHeldSessionVMIDConflict(fmt.Errorf("reserve: %w", holdConflictError{1811, message})) {
		t.Fatal("wrapped exact hold trigger lost")
	}
}

func TestListSessionVMIDNetHoldsReturnsUnreleasedRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newNetHoldTestStore(t, filepath.Join(t.TempDir(), "net-holds.sqlite"), "gen-hold-1", 4011)
	beginNetHoldCheckpoint(t, s, "gen-hold-1")

	holds, err := s.ListSessionVMIDNetHolds(ctx)
	if err != nil {
		t.Fatalf("ListSessionVMIDNetHolds(): %v", err)
	}
	if len(holds) != 1 {
		t.Fatalf("holds = %+v, want one unresolved hold", holds)
	}
	got := holds[0]
	if got.BindingID != "binding-1" || got.Generation != "gen-hold-1" || got.Seq != 1 || got.VMID != 4011 {
		t.Fatalf("hold = %+v, want binding/generation/seq/VMID facts", got)
	}
	var createdAt string
	if err := s.db.QueryRowContext(ctx, `SELECT created_at FROM session_net_holds WHERE runtime_binding_id = ? AND generation = ? AND seq = 1`, got.BindingID, got.Generation).Scan(&createdAt); err != nil {
		t.Fatal(err)
	}
	if got.CreatedAt != createdAt {
		t.Fatalf("createdAt = %q, want stored value %q", got.CreatedAt, createdAt)
	}
}

func TestHeldSessionVMIDsReturnsSortedUniqueValues(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newNetHoldTestStore(t, filepath.Join(t.TempDir(), "net-holds.sqlite"), "gen-hold-1", 4013)
	beginNetHoldCheckpoint(t, s, "gen-hold-1")
	now := time.Now().UTC()
	if err := s.CreateSession(ctx, Session{ID: "session-2", Title: "holds", State: "READY", PreferredBackend: "codex-a", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateSessionEpoch(ctx, SessionEpoch{ID: "epoch-2", SessionID: "session-2", Sequence: 1, Backend: "codex-a", IdentityID: "identity-a", State: "ACTIVE", StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReserveSessionRuntimeBinding(ctx, SessionRuntimeBinding{ID: "binding-2", SessionID: "session-2", EpochID: "epoch-2", VMID: 4012, Generation: "gen-hold-2", State: "ALLOCATING", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	beginNetHoldCheckpoint(t, s, "gen-hold-2", "binding-2")

	vmids, err := s.HeldSessionVMIDs(ctx)
	if err != nil {
		t.Fatalf("HeldSessionVMIDs(): %v", err)
	}
	if !reflect.DeepEqual(vmids, []int{4012, 4013}) {
		t.Fatalf("HeldSessionVMIDs() = %v, want sorted unique [4012 4013]", vmids)
	}
}

func TestListSessionVMIDNetHoldsUsesExactReleaseSequence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newNetHoldTestStore(t, filepath.Join(t.TempDir(), "net-holds.sqlite"), "gen-hold-1", 4014)
	beginNetHoldCheckpoint(t, s, "gen-hold-1")
	if err := s.CompleteSessionBootstrapStage(ctx, "binding-1", "gen-hold-1", SessionBootstrapNetworkEnabled, SessionBootstrapIntent, SessionBootstrapEvidence{SHA256: bootstrapTestDigest}); err != nil {
		t.Fatalf("complete first network checkpoint: %v", err)
	}
	// Append a later historical hold without changing immutable COMPLETE
	// evidence. A release for sequence 1 must never hide sequence 2.
	if _, err := s.db.ExecContext(ctx, `INSERT INTO session_net_holds(runtime_binding_id,generation,seq,vmid) VALUES('binding-1','gen-hold-1',2,4014)`); err != nil {
		t.Fatalf("append later hold fixture: %v", err)
	}

	holds, err := s.ListSessionVMIDNetHolds(ctx)
	if err != nil {
		t.Fatalf("ListSessionVMIDNetHolds(): %v", err)
	}
	if len(holds) != 1 || holds[0].BindingID != "binding-1" || holds[0].Generation != "gen-hold-1" || holds[0].Seq != 2 || holds[0].VMID != 4014 {
		t.Fatalf("active holds = %+v, want only unreleased seq 2", holds)
	}
}

func TestListSessionVMIDNetHoldsSurvivesSourceCheckpointDeletion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newNetHoldTestStore(t, filepath.Join(t.TempDir(), "net-holds.sqlite"), "gen-hold-1", 4015)
	beginNetHoldCheckpoint(t, s, "gen-hold-1")
	if _, err := s.db.ExecContext(ctx, `DELETE FROM session_bootstrap_checkpoints WHERE runtime_binding_id = 'binding-1' AND generation = 'gen-hold-1' AND stage = 'network_enabled'`); err != nil {
		t.Fatalf("delete source checkpoint fixture: %v", err)
	}
	var sourceRows int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM session_bootstrap_checkpoints WHERE runtime_binding_id = 'binding-1' AND generation = 'gen-hold-1' AND stage = 'network_enabled'`).Scan(&sourceRows); err != nil || sourceRows != 0 {
		t.Fatalf("source checkpoint count = %d, %v; want 0", sourceRows, err)
	}

	holds, err := s.ListSessionVMIDNetHolds(ctx)
	if err != nil || len(holds) != 1 || holds[0].VMID != 4015 {
		t.Fatalf("holds after source deletion = %+v, %v; want retained VMID 4015", holds, err)
	}
}

func TestCompleteNetworkCheckpointReleasesHoldAndEmptySet(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newNetHoldTestStore(t, filepath.Join(t.TempDir(), "net-holds.sqlite"), "gen-hold-1", 4016)
	vmids, err := s.HeldSessionVMIDs(ctx)
	if err != nil || len(vmids) != 0 {
		t.Fatalf("empty HeldSessionVMIDs() = %v, %v; want empty", vmids, err)
	}
	beginNetHoldCheckpoint(t, s, "gen-hold-1")
	if err := s.CompleteSessionBootstrapStage(ctx, "binding-1", "gen-hold-1", SessionBootstrapNetworkEnabled, SessionBootstrapIntent, SessionBootstrapEvidence{SHA256: bootstrapTestDigest}); err != nil {
		t.Fatalf("complete network checkpoint: %v", err)
	}
	holds, err := s.ListSessionVMIDNetHolds(ctx)
	if err != nil || len(holds) != 0 {
		t.Fatalf("holds after COMPLETE checkpoint = %+v, %v; want empty", holds, err)
	}
	vmids, err = s.HeldSessionVMIDs(ctx)
	if err != nil || len(vmids) != 0 {
		t.Fatalf("HeldSessionVMIDs() after release = %v, %v; want empty", vmids, err)
	}
}

func newNetHoldTestStore(t *testing.T, path, generation string, vmid int) *Store {
	t.Helper()
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	now := time.Now().UTC()
	ctx := context.Background()
	if err := s.CreateSession(ctx, Session{ID: "session-1", Title: "network holds", State: "READY", PreferredBackend: "codex-a", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatalf("CreateSession(): %v", err)
	}
	if err := s.CreateSessionEpoch(ctx, SessionEpoch{ID: "epoch-1", SessionID: "session-1", Sequence: 1, Backend: "codex-a", IdentityID: "identity-a", State: "ACTIVE", StartedAt: now}); err != nil {
		t.Fatalf("CreateSessionEpoch(): %v", err)
	}
	if _, err := s.ReserveSessionRuntimeBinding(ctx, SessionRuntimeBinding{ID: "binding-1", SessionID: "session-1", EpochID: "epoch-1", VMID: vmid, Generation: generation, State: "ALLOCATING", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatalf("ReserveSessionRuntimeBinding(): %v", err)
	}
	return s
}

func beginNetHoldCheckpoint(t *testing.T, s *Store, generation string, bindingIDs ...string) {
	t.Helper()
	bindingID := "binding-1"
	if len(bindingIDs) != 0 {
		bindingID = bindingIDs[0]
	}
	ctx := context.Background()
	for _, stage := range sessionBootstrapStages[:len(sessionBootstrapStages)-4] {
		if _, _, err := s.BeginSessionBootstrapStage(ctx, bindingID, generation, stage); err != nil {
			t.Fatalf("begin prerequisite bootstrap stage %q: %v", stage, err)
		}
		if err := s.CompleteSessionBootstrapStage(ctx, bindingID, generation, stage, SessionBootstrapIntent, SessionBootstrapEvidence{SHA256: bootstrapTestDigest}); err != nil {
			t.Fatalf("complete prerequisite bootstrap stage %q: %v", stage, err)
		}
	}
	if _, _, err := s.BeginSessionBootstrapStage(ctx, bindingID, generation, SessionBootstrapNetworkEnabled); err != nil {
		t.Fatalf("begin network checkpoint: %v", err)
	}
}
