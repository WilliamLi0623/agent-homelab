package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSessionRuntimeBindingReservesVMIDAndSurvivesRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "sessions.sqlite")
	store, err := Open(path)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	now := time.Now().UTC()
	if err := store.CreateSession(ctx, Session{ID: "session-1", Title: "one", State: "READY", PreferredBackend: "codex-a", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}
	if err := store.CreateSessionEpoch(ctx, SessionEpoch{ID: "epoch-1", SessionID: "session-1", Sequence: 1, Backend: "codex-a", IdentityID: "identity-a", State: "STARTING", StartedAt: now}); err != nil {
		t.Fatalf("CreateSessionEpoch() error = %v", err)
	}
	binding := SessionRuntimeBinding{ID: "binding-1", SessionID: "session-1", EpochID: "epoch-1", VMID: 4000, Generation: "gen-1", State: "ALLOCATING", CreatedAt: now, UpdatedAt: now}
	if err := store.CreateSessionRuntimeBinding(ctx, binding); err != nil {
		t.Fatalf("CreateSessionRuntimeBinding() error = %v", err)
	}
	if err := store.UpdateSessionRuntimeBindingState(ctx, binding.ID, "ALLOCATING", "CREATING", "lxc-4000", now.Add(time.Second)); err != nil {
		t.Fatalf("UpdateSessionRuntimeBindingState() error = %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	store, err = Open(path)
	if err != nil {
		t.Fatalf("reopen Store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	got, err := store.GetSessionRuntimeBinding(ctx, binding.SessionID, binding.EpochID)
	if err != nil {
		t.Fatalf("GetSessionRuntimeBinding() error = %v", err)
	}
	if got.VMID != binding.VMID || got.Generation != binding.Generation || got.State != "CREATING" || got.RuntimeID != "lxc-4000" || got.PendingOperation != "create" {
		t.Fatalf("persisted binding = %+v, want VMID/generation/state/runtime preserved", got)
	}
	if err := store.UpdateSessionRuntimeBindingState(ctx, binding.ID, "CREATING", "UNKNOWN", "", now.Add(2*time.Second)); err != nil {
		t.Fatalf("mark create outcome unknown: %v", err)
	}
	got, err = store.GetSessionRuntimeBinding(ctx, binding.SessionID, binding.EpochID)
	if err != nil || got.State != "UNKNOWN" || got.PendingOperation != "create" {
		t.Fatalf("unknown binding intent = %+v, error = %v; want create intent preserved", got, err)
	}
	if err := store.UpdateSessionRuntimeBindingState(ctx, binding.ID, "STARTING", "READY", "lxc-4000", now.Add(2*time.Second)); !errors.Is(err, ErrSessionRuntimeBindingConflict) {
		t.Fatalf("stale expected state update error = %v, want state conflict", err)
	}
}

func TestAllocateSessionRuntimeBindingAtomicallyReservesFirstFreeVMID(t *testing.T) {
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "sessions.sqlite"))
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	now := time.Now().UTC()
	for index, id := range []string{"session-1", "session-2"} {
		if err := store.CreateSession(ctx, Session{ID: id, Title: id, State: "READY", PreferredBackend: "codex-a", CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatalf("CreateSession(%s) error = %v", id, err)
		}
		epochID := "epoch-" + id
		if err := store.CreateSessionEpoch(ctx, SessionEpoch{ID: epochID, SessionID: id, Sequence: 1, Backend: "codex-a", IdentityID: "identity-a", State: "STARTING", StartedAt: now}); err != nil {
			t.Fatalf("CreateSessionEpoch(%s) error = %v", epochID, err)
		}
		binding, err := store.AllocateSessionRuntimeBinding(ctx, SessionRuntimeBinding{ID: "binding-" + id, SessionID: id, EpochID: epochID, Generation: "gen-" + id, State: "ALLOCATING", CreatedAt: now, UpdatedAt: now})
		if err != nil {
			t.Fatalf("AllocateSessionRuntimeBinding(%s) error = %v", id, err)
		}
		wantVMID := SessionVMIDMin + index
		if binding.VMID != wantVMID {
			t.Fatalf("allocated VMID = %d, want %d", binding.VMID, wantVMID)
		}
		persisted, err := store.GetSessionRuntimeBinding(ctx, id, epochID)
		if err != nil || persisted.ID != binding.ID || persisted.VMID != wantVMID {
			t.Fatalf("persisted allocation = %+v, error = %v", persisted, err)
		}
	}
}

func TestReserveSessionRuntimeBindingAtExactVMIDAndReportReservationConflict(t *testing.T) {
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "sessions.sqlite"))
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	now := time.Now().UTC()
	for _, id := range []string{"session-1", "session-2"} {
		if err := store.CreateSession(ctx, Session{ID: id, Title: id, State: "READY", PreferredBackend: "codex-a", CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatalf("CreateSession(%s): %v", id, err)
		}
		epochID := "epoch-" + id
		if err := store.CreateSessionEpoch(ctx, SessionEpoch{ID: epochID, SessionID: id, Sequence: 1, Backend: "codex-a", IdentityID: "identity-a", State: "STARTING", StartedAt: now}); err != nil {
			t.Fatalf("CreateSessionEpoch(%s): %v", epochID, err)
		}
	}
	first, err := store.ReserveSessionRuntimeBinding(ctx, SessionRuntimeBinding{ID: "binding-1", SessionID: "session-1", EpochID: "epoch-session-1", VMID: 4010, Generation: "gen-1", State: "ALLOCATING", CreatedAt: now, UpdatedAt: now})
	if err != nil || first.VMID != 4010 {
		t.Fatalf("ReserveSessionRuntimeBinding(first) = %+v, %v; want exact VMID 4010", first, err)
	}
	_, err = store.ReserveSessionRuntimeBinding(ctx, SessionRuntimeBinding{ID: "binding-2", SessionID: "session-2", EpochID: "epoch-session-2", VMID: 4010, Generation: "gen-1", State: "ALLOCATING", CreatedAt: now, UpdatedAt: now})
	if !errors.Is(err, ErrSessionRuntimeVMIDReserved) {
		t.Fatalf("ReserveSessionRuntimeBinding(duplicate VMID) error = %v, want ErrSessionRuntimeVMIDReserved", err)
	}
	if _, err := store.GetSessionRuntimeBinding(ctx, "session-2", "epoch-session-2"); !errors.Is(err, ErrSessionRuntimeBindingNotFound) {
		t.Fatalf("losing reservation left a binding: error = %v", err)
	}
}

func TestConcurrentExactSessionRuntimeReservationsNeverShareVMID(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "sessions.sqlite")
	storeA, err := Open(path)
	if err != nil {
		t.Fatalf("Open(store A) error = %v", err)
	}
	t.Cleanup(func() { _ = storeA.Close() })
	storeB, err := Open(path)
	if err != nil {
		t.Fatalf("Open(store B on same database) error = %v", err)
	}
	t.Cleanup(func() { _ = storeB.Close() })
	now := time.Now().UTC()
	for _, id := range []string{"session-1", "session-2"} {
		if err := storeA.CreateSession(ctx, Session{ID: id, Title: id, State: "READY", PreferredBackend: "codex-a", CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatalf("CreateSession(%s): %v", id, err)
		}
		epochID := "epoch-" + id
		if err := storeA.CreateSessionEpoch(ctx, SessionEpoch{ID: epochID, SessionID: id, Sequence: 1, Backend: "codex-a", IdentityID: "identity-a", State: "STARTING", StartedAt: now}); err != nil {
			t.Fatalf("CreateSessionEpoch(%s): %v", epochID, err)
		}
	}
	start := make(chan struct{})
	type result struct {
		binding SessionRuntimeBinding
		err     error
	}
	results := make(chan result, 2)
	stores := []*Store{storeA, storeB}
	for index, id := range []string{"session-1", "session-2"} {
		go func(index int, id string) {
			<-start
			binding, err := stores[index].ReserveSessionRuntimeBinding(ctx, SessionRuntimeBinding{ID: fmt.Sprintf("binding-%d", index), SessionID: id, EpochID: "epoch-" + id, VMID: 4011, Generation: "gen-1", State: "ALLOCATING", CreatedAt: now, UpdatedAt: now})
			results <- result{binding: binding, err: err}
		}(index, id)
	}
	close(start)
	reserved, conflicts := 0, 0
	for range 2 {
		got := <-results
		switch {
		case got.err == nil && got.binding.VMID == 4011:
			reserved++
		case errors.Is(got.err, ErrSessionRuntimeVMIDReserved):
			conflicts++
		default:
			t.Errorf("ReserveSessionRuntimeBinding() = %+v, %v; want one success and one known VMID conflict", got.binding, got.err)
		}
	}
	if reserved != 1 || conflicts != 1 {
		t.Fatalf("successful reservations=%d known conflicts=%d, want 1 each", reserved, conflicts)
	}
}

func TestConcurrentSessionRuntimeAllocationsNeverShareVMID(t *testing.T) {
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "sessions.sqlite"))
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	now := time.Now().UTC()
	const count = 16
	for index := 0; index < count; index++ {
		sessionID := fmt.Sprintf("session-%02d", index)
		epochID := fmt.Sprintf("epoch-%02d", index)
		if err := store.CreateSession(ctx, Session{ID: sessionID, Title: sessionID, State: "READY", PreferredBackend: "codex-a", CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatalf("CreateSession(%s) error = %v", sessionID, err)
		}
		if err := store.CreateSessionEpoch(ctx, SessionEpoch{ID: epochID, SessionID: sessionID, Sequence: 1, Backend: "codex-a", IdentityID: "identity-a", State: "STARTING", StartedAt: now}); err != nil {
			t.Fatalf("CreateSessionEpoch(%s) error = %v", epochID, err)
		}
	}
	vmids := make(chan int, count)
	errorsFound := make(chan error, count)
	var workers sync.WaitGroup
	for index := 0; index < count; index++ {
		workers.Add(1)
		go func(index int) {
			defer workers.Done()
			sessionID := fmt.Sprintf("session-%02d", index)
			epochID := fmt.Sprintf("epoch-%02d", index)
			binding, err := store.AllocateSessionRuntimeBinding(ctx, SessionRuntimeBinding{ID: "binding-" + sessionID, SessionID: sessionID, EpochID: epochID, Generation: "gen-1", State: "ALLOCATING", CreatedAt: now, UpdatedAt: now})
			if err != nil {
				errorsFound <- err
				return
			}
			vmids <- binding.VMID
		}(index)
	}
	workers.Wait()
	close(vmids)
	close(errorsFound)
	for err := range errorsFound {
		t.Errorf("AllocateSessionRuntimeBinding() error = %v", err)
	}
	seen := make(map[int]bool)
	for vmid := range vmids {
		if seen[vmid] {
			t.Errorf("duplicate allocated VMID %d", vmid)
		}
		seen[vmid] = true
	}
	if len(seen) != count {
		t.Fatalf("allocated %d unique VMIDs, want %d", len(seen), count)
	}
}

func TestSessionRuntimeBindingCannotReuseVMIDOrCrossLinkSessionEpoch(t *testing.T) {
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "sessions.sqlite"))
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	now := time.Now().UTC()
	for _, id := range []string{"session-1", "session-2"} {
		if err := store.CreateSession(ctx, Session{ID: id, Title: id, State: "READY", PreferredBackend: "codex-a", CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatalf("CreateSession(%s) error = %v", id, err)
		}
	}
	for _, epoch := range []SessionEpoch{
		{ID: "epoch-1", SessionID: "session-1", Sequence: 1, Backend: "codex-a", IdentityID: "identity-a", State: "STARTING", StartedAt: now},
		{ID: "epoch-2", SessionID: "session-2", Sequence: 1, Backend: "codex-a", IdentityID: "identity-a", State: "STARTING", StartedAt: now},
	} {
		if err := store.CreateSessionEpoch(ctx, epoch); err != nil {
			t.Fatalf("CreateSessionEpoch(%s) error = %v", epoch.ID, err)
		}
	}
	first := SessionRuntimeBinding{ID: "binding-1", SessionID: "session-1", EpochID: "epoch-1", VMID: 4000, Generation: "gen-1", State: "ALLOCATING", CreatedAt: now, UpdatedAt: now}
	if err := store.CreateSessionRuntimeBinding(ctx, first); err != nil {
		t.Fatalf("CreateSessionRuntimeBinding(first) error = %v", err)
	}
	if _, err := store.db.Exec("UPDATE session_runtime_bindings SET vmid = 3990 WHERE id = 'binding-1'"); err == nil {
		t.Fatal("direct SQL accepted a VMID outside the dedicated Session range")
	}
	if err := store.CreateSessionRuntimeBinding(ctx, SessionRuntimeBinding{ID: "binding-2", SessionID: "session-2", EpochID: "epoch-2", VMID: 4000, Generation: "gen-2", State: "ALLOCATING", CreatedAt: now, UpdatedAt: now}); err == nil {
		t.Fatal("CreateSessionRuntimeBinding() reused an already reserved VMID")
	}
	if err := store.CreateSessionRuntimeBinding(ctx, SessionRuntimeBinding{ID: "binding-cross", SessionID: "session-1", EpochID: "epoch-2", VMID: 4001, Generation: "gen-3", State: "ALLOCATING", CreatedAt: now, UpdatedAt: now}); err == nil {
		t.Fatal("CreateSessionRuntimeBinding() cross-linked a different session's epoch")
	}
	if err := store.CreateSessionRuntimeBinding(ctx, SessionRuntimeBinding{ID: "binding-outside", SessionID: "session-1", EpochID: "epoch-1", VMID: 3900, Generation: "gen-4", State: "ALLOCATING", CreatedAt: now, UpdatedAt: now}); err == nil {
		t.Fatal("CreateSessionRuntimeBinding() accepted a VMID outside the dedicated Session range")
	}
	driveSessionRuntimeToDeleted(t, store, first.ID)
	if err := store.CreateSessionRuntimeBinding(ctx, SessionRuntimeBinding{ID: "binding-reused", SessionID: "session-2", EpochID: "epoch-2", VMID: 4000, Generation: "gen-5", State: "ALLOCATING", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatalf("CreateSessionRuntimeBinding() could not reuse confirmed-deleted VMID: %v", err)
	}
	current, err := store.GetSessionRuntimeBindingByVMID(ctx, 4000)
	if err != nil {
		t.Fatalf("GetSessionRuntimeBindingByVMID() error = %v", err)
	}
	if current.ID != "binding-reused" {
		t.Fatalf("GetSessionRuntimeBindingByVMID() = %q, want current binding", current.ID)
	}
	var historyVMID int
	if err := store.db.QueryRow("SELECT vmid FROM session_runtime_binding_history WHERE runtime_binding_id = ? ORDER BY id DESC LIMIT 1", first.ID).Scan(&historyVMID); err != nil {
		t.Fatalf("read deleted runtime history: %v", err)
	}
	if historyVMID != first.VMID {
		t.Fatalf("archived VMID = %d, want %d", historyVMID, first.VMID)
	}
	if _, err := store.db.Exec("UPDATE session_runtime_binding_history SET final_state = 'STOPPED' WHERE runtime_binding_id = ?", first.ID); err == nil {
		t.Fatal("runtime binding history update succeeded, want immutable audit row")
	}
	if _, err := store.db.Exec("DELETE FROM session_runtime_binding_history WHERE runtime_binding_id = ?", first.ID); err == nil {
		t.Fatal("runtime binding history delete succeeded, want immutable audit row")
	}
}

func TestCompleteSessionRuntimeReplacementMovesToReservedTargetVMID(t *testing.T) {
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "sessions.sqlite"))
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	now := time.Now().UTC()
	for _, sessionID := range []string{"session-1", "session-2"} {
		if err := store.CreateSession(ctx, Session{ID: sessionID, Title: sessionID, State: "READY", PreferredBackend: "codex-a", CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatalf("CreateSession(%s) error = %v", sessionID, err)
		}
	}
	for _, epoch := range []SessionEpoch{
		{ID: "epoch-1", SessionID: "session-1", Sequence: 1, Backend: "codex-a", IdentityID: "identity-a", State: "STARTING", StartedAt: now},
		{ID: "epoch-2", SessionID: "session-2", Sequence: 1, Backend: "codex-a", IdentityID: "identity-a", State: "STARTING", StartedAt: now},
	} {
		if err := store.CreateSessionEpoch(ctx, epoch); err != nil {
			t.Fatalf("CreateSessionEpoch(%s) error = %v", epoch.ID, err)
		}
	}
	binding, err := store.AllocateSessionRuntimeBinding(ctx, SessionRuntimeBinding{ID: "binding-1", SessionID: "session-1", EpochID: "epoch-1", Generation: "gen-1", State: "ALLOCATING", CreatedAt: now, UpdatedAt: now})
	if err != nil {
		t.Fatalf("AllocateSessionRuntimeBinding() error = %v", err)
	}
	driveSessionRuntimeToStopped(t, store, binding.ID)
	if err := store.SetSessionWorkspaceVolume(ctx, "session-1", "pool:subvol-4000-disk-1"); err != nil {
		t.Fatalf("SetSessionWorkspaceVolume() error = %v", err)
	}
	if err := store.BeginSessionRuntimeReplacement(ctx, SessionRuntimeReplacement{RuntimeBindingID: binding.ID, SessionID: "session-1", EpochID: "epoch-1", VMID: binding.VMID, SourceGeneration: "gen-1", TargetGeneration: "gen-2", WorkspaceVolumeID: "pool:subvol-4000-disk-1", CreatedAt: now.Add(2 * time.Second)}); err != nil {
		t.Fatalf("BeginSessionRuntimeReplacement() error = %v", err)
	}
	walkReplacementToDestroy(t, store, binding.ID, "gen-2", 4005, "pool:subvol-4005-disk-0")
	if err := store.CompleteSessionRuntimeReplacement(ctx, binding.ID, "gen-1", "gen-2", now.Add(time.Minute)); err != nil {
		t.Fatalf("CompleteSessionRuntimeReplacement() error = %v", err)
	}
	replacement, err := store.GetSessionRuntimeBinding(ctx, "session-1", "epoch-1")
	if err != nil {
		t.Fatalf("GetSessionRuntimeBinding() error = %v", err)
	}
	if replacement.VMID != 4005 || replacement.Generation != "gen-2" || replacement.State != "CREATING" || replacement.PendingOperation != "create" {
		t.Fatalf("replacement = %+v, want CREATING gen-2 on reserved target 4005", replacement)
	}
	other, err := store.AllocateSessionRuntimeBinding(ctx, SessionRuntimeBinding{ID: "binding-2", SessionID: "session-2", EpochID: "epoch-2", Generation: "gen-1", State: "ALLOCATING", CreatedAt: now, UpdatedAt: now})
	if err != nil {
		t.Fatalf("allocate concurrent Session runtime: %v", err)
	}
	if other.VMID == 4005 {
		t.Fatalf("concurrent allocation reused replacement VMID %d", other.VMID)
	}
	history, err := store.ListSessionRuntimeBindingHistory(ctx, "session-1", "epoch-1")
	if err != nil || len(history) != 1 || history[0].Generation != "gen-1" || history[0].VMID != binding.VMID {
		t.Fatalf("replacement history = %+v, %v; want archived old generation on same VMID", history, err)
	}
}

func TestMigrationV8PreservesExistingSessionRuntimeBinding(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "sessions-v7.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("sql.Open() error = %v", err)
	}
	db.SetMaxOpenConns(1)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTx() error = %v", err)
	}
	if _, err := tx.ExecContext(ctx, "CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY)"); err != nil {
		t.Fatalf("create migration ledger: %v", err)
	}
	for _, migration := range schemaMigrations[:len(schemaMigrations)-1] {
		for _, statement := range migration.Statements {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				t.Fatalf("apply migration %d: %v", migration.Version, err)
			}
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO schema_migrations(version) VALUES (?)", migration.Version); err != nil {
			t.Fatalf("record migration %d: %v", migration.Version, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit v7 schema: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO sessions (id, title, state, preferred_backend, created_at, updated_at)
		VALUES ('session-v7', 'preserve', 'READY', 'codex-a', 'now', 'now')`); err != nil {
		t.Fatalf("insert v7 session: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO session_epochs (id, session_id, sequence, backend, identity_id, state)
		VALUES ('epoch-v7', 'session-v7', 1, 'codex-a', 'identity-a', 'ACTIVE')`); err != nil {
		t.Fatalf("insert v7 epoch: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO session_runtime_bindings (id, session_id, epoch_id, runtime_id, vmid, generation, state, created_at, updated_at)
		VALUES ('binding-v7', 'session-v7', 'epoch-v7', 'lxc-4007', 4007, 'generation-v7', 'READY', '2026-09-30T10:00:00Z', '2026-09-30T10:00:00Z')`); err != nil {
		t.Fatalf("insert v7 runtime binding: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close v7 database: %v", err)
	}

	store, err := Open(path)
	if err != nil {
		t.Fatalf("Open() migrates v7 database: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	got, err := store.GetSessionRuntimeBinding(ctx, "session-v7", "epoch-v7")
	if err != nil {
		t.Fatalf("GetSessionRuntimeBinding() error = %v", err)
	}
	if got.ID != "binding-v7" || got.VMID != 4007 || got.RuntimeID != "lxc-4007" || got.Generation != "generation-v7" || got.State != "READY" || got.PendingOperation != "" {
		t.Fatalf("migrated binding = %+v, want original v7 state preserved", got)
	}
	if err := store.RequireTable(ctx, "session_runtime_binding_history"); err != nil {
		t.Fatalf("v8 history table missing: %v", err)
	}
}

func newStoppedReplacementStore(t *testing.T, path string) *Store {
	t.Helper()
	ctx := context.Background()
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	now := time.Now().UTC()
	if err := s.CreateSession(ctx, Session{ID: "session-1", Title: "replace", State: "READY", PreferredBackend: "codex-a", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}
	if err := s.CreateSessionEpoch(ctx, SessionEpoch{ID: "epoch-1", SessionID: "session-1", Sequence: 1, Backend: "codex-a", IdentityID: "identity-a", State: "ACTIVE", StartedAt: now}); err != nil {
		t.Fatalf("CreateSessionEpoch() error = %v", err)
	}
	if _, err := s.ReserveSessionRuntimeBinding(ctx, SessionRuntimeBinding{ID: "binding-1", SessionID: "session-1", EpochID: "epoch-1", VMID: 4002, Generation: "gen-1", State: "ALLOCATING", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatalf("ReserveSessionRuntimeBinding() error = %v", err)
	}
	driveSessionRuntimeToStopped(t, s, "binding-1")
	if err := s.SetSessionWorkspaceVolume(ctx, "session-1", "pool:subvol-4002-disk-1"); err != nil {
		t.Fatalf("SetSessionWorkspaceVolume() error = %v", err)
	}
	return s
}

func driveSessionRuntimeToStopped(t *testing.T, s *Store, bindingID string) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	cur, err := s.ReadBindingTuple(ctx, bindingID)
	if err != nil {
		t.Fatalf("ReadBindingTuple(%s): %v", bindingID, err)
	}
	if cur.State == "ALLOCATING" {
		opClone, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{
			BindingID: bindingID, Expect: cur, NewState: "CREATING", NewPendingOperation: "create", Kind: "clone", Now: now,
		})
		if err != nil {
			t.Fatalf("open clone: %v", err)
		}
		upidClone := fmt.Sprintf("UPID:node:1:1:1:clone:%d:root@pam:", cur.VMID)
		opClone, err = s.RecordBindingTaskUPID(ctx, bindingID, opClone.OpID, upidClone, now)
		if err != nil {
			t.Fatalf("record clone upid: %v", err)
		}
		cur, err = s.SettleBindingIssuance(ctx, SettleInput{
			BindingID: bindingID, OpID: opClone.OpID, Expect: opClone, Evidence: Evidence{Kind: "S1", UPID: upidClone, Outcome: "succeeded"}, NewState: "CREATING", NewPendingOperation: "create", KeepTail: false, Now: now,
		})
		if err != nil {
			t.Fatalf("settle clone: %v", err)
		}
	}
	if cur.State == "CREATING" {
		opCfg, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{
			BindingID: bindingID, Expect: cur, NewState: "CREATING", NewPendingOperation: "create", Kind: "config", Now: now,
		})
		if err != nil {
			t.Fatalf("open config: %v", err)
		}
		cur, err = s.SettleBindingIssuance(ctx, SettleInput{
			BindingID: bindingID, OpID: opCfg.OpID, Expect: opCfg, Evidence: Evidence{Kind: "S0", Outcome: "succeeded"}, NewState: "STARTING", NewPendingOperation: "start", KeepTail: false, Now: now,
		})
		if err != nil {
			t.Fatalf("settle config: %v", err)
		}
	}
	if cur.State == "STARTING" {
		opStart, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{
			BindingID: bindingID, Expect: cur, NewState: "STARTING", NewPendingOperation: "start", Kind: "start", Now: now,
		})
		if err != nil {
			t.Fatalf("open start: %v", err)
		}
		upidStart := fmt.Sprintf("UPID:node:1:1:1:start:%d:root@pam:", cur.VMID)
		opStart, err = s.RecordBindingTaskUPID(ctx, bindingID, opStart.OpID, upidStart, now)
		if err != nil {
			t.Fatalf("record start upid: %v", err)
		}
		cur, err = s.SettleBindingIssuance(ctx, SettleInput{
			BindingID: bindingID, OpID: opStart.OpID, Expect: opStart, Evidence: Evidence{Kind: "S1", UPID: upidStart, Outcome: "succeeded"}, NewState: "READY", NewPendingOperation: "", KeepTail: false, Now: now,
		})
		if err != nil {
			t.Fatalf("settle start: %v", err)
		}
	}
	if cur.State == "READY" {
		opStop, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{
			BindingID: bindingID, Expect: cur, NewState: "STOPPING", NewPendingOperation: "stop", Kind: "stop", Now: now,
		})
		if err != nil {
			t.Fatalf("open stop: %v", err)
		}
		upidStop := fmt.Sprintf("UPID:node:1:1:1:stop:%d:root@pam:", cur.VMID)
		opStop, err = s.RecordBindingTaskUPID(ctx, bindingID, opStop.OpID, upidStop, now)
		if err != nil {
			t.Fatalf("record stop upid: %v", err)
		}
		_, err = s.SettleBindingIssuance(ctx, SettleInput{
			BindingID: bindingID, OpID: opStop.OpID, Expect: opStop, Evidence: Evidence{Kind: "S1", UPID: upidStop, Outcome: "succeeded"}, NewState: "STOPPED", NewPendingOperation: "", KeepTail: false, Now: now,
		})
		if err != nil {
			t.Fatalf("settle stop: %v", err)
		}
	}
}

func driveSessionRuntimeToDeleted(t *testing.T, s *Store, bindingID string) {
	t.Helper()
	driveSessionRuntimeToStopped(t, s, bindingID)
	ctx := context.Background()
	now := time.Now().UTC()
	cur, err := s.ReadBindingTuple(ctx, bindingID)
	if err != nil {
		t.Fatalf("ReadBindingTuple: %v", err)
	}
	opDel, err := s.OpenBindingIssuance(ctx, OpenIssuanceInput{
		BindingID: bindingID, Expect: cur, NewState: "DELETING", NewPendingOperation: "delete", Kind: "destroy", Now: now,
	})
	if err != nil {
		t.Fatalf("open destroy: %v", err)
	}
	upidDel := fmt.Sprintf("UPID:node:1:1:1:destroy:%d:root@pam:", cur.VMID)
	opDel, err = s.RecordBindingTaskUPID(ctx, bindingID, opDel.OpID, upidDel, now)
	if err != nil {
		t.Fatalf("record destroy upid: %v", err)
	}
	_, err = s.SettleBindingIssuance(ctx, SettleInput{
		BindingID: bindingID, OpID: opDel.OpID, Expect: opDel, Evidence: Evidence{Kind: "S1", UPID: upidDel, Outcome: "succeeded"}, NewState: "DELETED", NewPendingOperation: "", KeepTail: false, Now: now,
	})
	if err != nil {
		t.Fatalf("settle destroy: %v", err)
	}
}

func replacementIntent(source, target string) SessionRuntimeReplacement {
	return SessionRuntimeReplacement{RuntimeBindingID: "binding-1", SessionID: "session-1", EpochID: "epoch-1", VMID: 4002, SourceGeneration: source, TargetGeneration: target, WorkspaceVolumeID: "pool:subvol-4002-disk-1", CreatedAt: time.Now().UTC()}
}

func TestBeginSessionRuntimeReplacementRejectsMismatchedSourceBeforeAnyStateChange(t *testing.T) {
	ctx := context.Background()
	s := newStoppedReplacementStore(t, filepath.Join(t.TempDir(), "sessions.sqlite"))
	t.Cleanup(func() { _ = s.Close() })
	for name, mutate := range map[string]func(*SessionRuntimeReplacement){
		"source generation": func(r *SessionRuntimeReplacement) { r.SourceGeneration = "gen-0" },
		"VMID":              func(r *SessionRuntimeReplacement) { r.VMID = 4003 },
		"workspace volume":  func(r *SessionRuntimeReplacement) { r.WorkspaceVolumeID = "pool:subvol-9999-disk-1" },
		"epoch":             func(r *SessionRuntimeReplacement) { r.EpochID = "epoch-2" },
	} {
		intent := replacementIntent("gen-1", "gen-2")
		mutate(&intent)
		if err := s.BeginSessionRuntimeReplacement(ctx, intent); !errors.Is(err, ErrSessionRuntimeBindingConflict) {
			t.Errorf("Begin with mismatched %s error = %v, want conflict", name, err)
		}
	}
	if err := s.BeginSessionRuntimeReplacement(ctx, replacementIntent("gen-1", "gen-1")); !errors.Is(err, ErrSessionRuntimeBindingInvalid) {
		t.Errorf("Begin with target == source error = %v, want invalid", err)
	}
	binding, err := s.GetSessionRuntimeBinding(ctx, "session-1", "epoch-1")
	if err != nil || binding.State != "STOPPED" || binding.PendingOperation != "" || binding.Generation != "gen-1" {
		t.Fatalf("binding after rejected intents = %+v, %v; want untouched STOPPED gen-1", binding, err)
	}
	if _, err := s.GetPendingSessionRuntimeReplacement(ctx, "binding-1"); !errors.Is(err, ErrSessionRuntimeReplacementNotFound) {
		t.Fatalf("rejected intents left a pending replacement: %v", err)
	}
}

func TestSessionRuntimeReplacementIntentSurvivesRestartAndCannotBeDropped(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "sessions.sqlite")
	s := newStoppedReplacementStore(t, path)
	if err := s.BeginSessionRuntimeReplacement(ctx, replacementIntent("gen-1", "gen-2")); err != nil {
		t.Fatalf("BeginSessionRuntimeReplacement() error = %v", err)
	}
	if err := s.BeginSessionRuntimeReplacement(ctx, replacementIntent("gen-1", "gen-3")); !errors.Is(err, ErrSessionRuntimeBindingConflict) {
		t.Fatalf("second intent error = %v, want conflict", err)
	}
	if err := s.UpdateSessionRuntimeBindingState(ctx, "binding-1", "REPLACING", "UNKNOWN", "", time.Now().UTC()); err != nil {
		t.Fatalf("REPLACING -> UNKNOWN error = %v", err)
	}
	// Generic transitions must never resolve a replacement and lose its target.
	for _, next := range []string{"DELETED", "DELETING", "STOPPED", "READY", "CREATING"} {
		if err := s.UpdateSessionRuntimeBindingState(ctx, "binding-1", "UNKNOWN", next, "", time.Now().UTC()); !errors.Is(err, ErrSessionRuntimeBindingConflict) {
			t.Errorf("UNKNOWN replace -> %s error = %v, want conflict", next, err)
		}
	}
	if err := s.UpdateSessionRuntimeBindingState(ctx, "binding-1", "UNKNOWN", "REPLACING", "", time.Now().UTC()); !errors.Is(err, ErrSessionRuntimeBindingInvalid) {
		t.Errorf("generic UNKNOWN -> REPLACING error = %v, want invalid", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	s, err := Open(path)
	if err != nil {
		t.Fatalf("reopen Store: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	binding, err := s.GetSessionRuntimeBinding(ctx, "session-1", "epoch-1")
	if err != nil || binding.State != "UNKNOWN" || binding.PendingOperation != "replace" || binding.Generation != "gen-1" || binding.VMID != 4002 {
		t.Fatalf("binding after restart = %+v, %v; want UNKNOWN replace of gen-1 on 4002", binding, err)
	}
	pending, err := s.GetPendingSessionRuntimeReplacement(ctx, "binding-1")
	if err != nil || pending.SourceGeneration != "gen-1" || pending.TargetGeneration != "gen-2" || pending.VMID != 4002 || pending.WorkspaceVolumeID != "pool:subvol-4002-disk-1" || pending.State != "INTENT" || !pending.CompletedAt.IsZero() {
		t.Fatalf("pending intent after restart = %+v, %v", pending, err)
	}
	history, err := s.ListSessionRuntimeBindingHistory(ctx, "session-1", "epoch-1")
	if err != nil || len(history) != 0 {
		t.Fatalf("history before completion = %+v, %v; want none", history, err)
	}
	walkReplacementToDestroy(t, s, "binding-1", "gen-2", 4003, "pool:subvol-4003-disk-0")
	for name, args := range map[string][2]string{"target": {"gen-1", "gen-3"}, "source": {"gen-0", "gen-2"}} {
		if err := s.CompleteSessionRuntimeReplacement(ctx, "binding-1", args[0], args[1], time.Now().UTC()); !errors.Is(err, ErrSessionRuntimeBindingConflict) {
			t.Errorf("Complete with mismatched %s error = %v, want conflict", name, err)
		}
	}
	if err := s.CompleteSessionRuntimeReplacement(ctx, "binding-1", "gen-1", "gen-2", time.Now().UTC()); err != nil {
		t.Fatalf("CompleteSessionRuntimeReplacement() error = %v", err)
	}
	if err := s.CompleteSessionRuntimeReplacement(ctx, "binding-1", "gen-1", "gen-2", time.Now().UTC()); !errors.Is(err, ErrSessionRuntimeBindingConflict) {
		t.Fatalf("repeat completion error = %v, want conflict", err)
	}
	binding, err = s.GetSessionRuntimeBinding(ctx, "session-1", "epoch-1")
	if err != nil || binding.State != "CREATING" || binding.PendingOperation != "create" || binding.Generation != "gen-2" || binding.VMID != 4003 {
		t.Fatalf("completed binding = %+v, %v; want CREATING gen-2 on target VMID", binding, err)
	}
	completed, err := s.GetSessionRuntimeReplacement(ctx, "binding-1", "gen-2")
	if err != nil || completed.State != "COMPLETE" || completed.CompletedAt.IsZero() || completed.SourceGeneration != "gen-1" {
		t.Fatalf("completed intent = %+v, %v", completed, err)
	}
	if _, err := s.GetPendingSessionRuntimeReplacement(ctx, "binding-1"); !errors.Is(err, ErrSessionRuntimeReplacementNotFound) {
		t.Fatalf("pending intent after completion error = %v, want not found", err)
	}
	history, err = s.ListSessionRuntimeBindingHistory(ctx, "session-1", "epoch-1")
	if err != nil || len(history) != 1 || history[0].Generation != "gen-1" || history[0].VMID != 4002 {
		t.Fatalf("history = %+v, %v; want one archived gen-1", history, err)
	}
	if _, err := s.db.Exec(`UPDATE session_runtime_replacements SET target_generation = 'gen-9'`); err == nil {
		t.Fatal("completed replacement evidence was rewritten, want immutable row")
	}
	if _, err := s.db.Exec(`DELETE FROM session_runtime_replacements`); err == nil {
		t.Fatal("replacement evidence was deleted, want immutable row")
	}
}

func TestSessionRuntimeReplacementNeverReusesArchivedGeneration(t *testing.T) {
	ctx := context.Background()
	s := newStoppedReplacementStore(t, filepath.Join(t.TempDir(), "sessions.sqlite"))
	t.Cleanup(func() { _ = s.Close() })
	if err := s.BeginSessionRuntimeReplacement(ctx, replacementIntent("gen-1", "gen-2")); err != nil {
		t.Fatalf("Begin(gen-2) error = %v", err)
	}
	walkReplacementToDestroy(t, s, "binding-1", "gen-2", 4003, "pool:subvol-4003-disk-0")
	if err := s.CompleteSessionRuntimeReplacement(ctx, "binding-1", "gen-1", "gen-2", time.Now().UTC()); err != nil {
		t.Fatalf("Complete(gen-2) error = %v", err)
	}
	for _, step := range [][2]string{{"CREATING", "STARTING"}, {"STARTING", "READY"}, {"READY", "STOPPING"}, {"STOPPING", "STOPPED"}} {
		if err := s.UpdateSessionRuntimeBindingState(ctx, "binding-1", step[0], step[1], "", time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
	}
	next := replacementIntent("gen-2", "gen-1")
	next.VMID, next.WorkspaceVolumeID = 4003, "pool:subvol-4003-disk-0"
	if err := s.BeginSessionRuntimeReplacement(ctx, next); !errors.Is(err, ErrSessionRuntimeBindingConflict) {
		t.Fatalf("reuse archived generation error = %v, want conflict", err)
	}
	next.TargetGeneration = "gen-3"
	if err := s.BeginSessionRuntimeReplacement(ctx, next); err != nil {
		t.Fatalf("Begin(gen-3) error = %v", err)
	}
}

func dumpTable(t *testing.T, db *sql.DB, table string, selectColumns ...string) string {
	t.Helper()
	query := "SELECT * FROM " + table + " ORDER BY rowid"
	if len(selectColumns) > 0 {
		query = "SELECT " + strings.Join(selectColumns, ", ") + " FROM " + table + " ORDER BY rowid"
	}
	rows, err := db.Query(query)
	if err != nil {
		t.Fatalf("dump %s: %v", table, err)
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		t.Fatalf("columns %s: %v", table, err)
	}
	var out string
	for rows.Next() {
		values := make([]any, len(columns))
		pointers := make([]any, len(columns))
		for i := range values {
			pointers[i] = &values[i]
		}
		if err := rows.Scan(pointers...); err != nil {
			t.Fatalf("scan %s: %v", table, err)
		}
		for i, column := range columns {
			out += fmt.Sprintf("%s=%v;", column, values[i])
		}
		out += "\n"
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate %s: %v", table, err)
	}
	return out
}

func TestMigrationV14PreservesPriorSessionRuntimeRowsExactly(t *testing.T) {
	for _, head := range []int{8, 9, 10, 11, 12, 13} {
		t.Run(fmt.Sprintf("from-v%d", head), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "prior.sqlite")
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatalf("sql.Open() error = %v", err)
			}
			db.SetMaxOpenConns(1)
			statements := []string{"CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY)"}
			for _, migration := range schemaMigrations {
				if migration.Version > head {
					break
				}
				statements = append(statements, migration.Statements...)
				statements = append(statements, fmt.Sprintf("INSERT INTO schema_migrations(version) VALUES (%d)", migration.Version))
			}
			statements = append(statements,
				`INSERT INTO sessions (id, title, state, preferred_backend, created_at, updated_at, workspace_volume_id) VALUES ('session-old', 'old', 'READY', 'codex-a', '2026-10-01T00:00:00Z', '2026-10-01T00:00:00Z', 'pool:subvol-4005-disk-1')`,
				`INSERT INTO session_epochs (id, session_id, sequence, backend, identity_id, state) VALUES ('epoch-old', 'session-old', 1, 'codex-a', 'identity-a', 'ACTIVE')`,
				`INSERT INTO session_runtime_bindings (id, session_id, epoch_id, runtime_id, vmid, generation, state, created_at, updated_at, pending_operation) VALUES ('binding-old', 'session-old', 'epoch-old', 'lxc-4005', 4005, 'gen-2', 'UNKNOWN', '2026-10-01T00:00:00Z', '2026-10-02T00:00:00Z', 'delete')`,
				`INSERT INTO session_runtime_binding_history (runtime_binding_id, session_id, epoch_id, runtime_id, vmid, generation, final_state, created_at, deleted_at) VALUES ('binding-old', 'session-old', 'epoch-old', NULL, 4005, 'gen-1', 'DELETED', '2026-09-30T00:00:00Z', '2026-10-01T00:00:00Z')`,
			)
			if head >= 9 {
				statements = append(statements, `INSERT INTO session_bootstrap_checkpoints (runtime_binding_id, generation, stage, status, evidence_sha256) VALUES ('binding-old', 'gen-1', 'isolation', 'COMPLETE', '`+strings.Repeat("ab", 32)+`'), ('binding-old', 'gen-2', 'guest_identity', 'UNKNOWN', '')`)
			}
			for _, statement := range statements {
				if _, err := db.Exec(statement); err != nil {
					t.Fatalf("build v%d fixture: %v\n%s", head, err, statement)
				}
			}
			tables := []string{"sessions", "session_epochs", "session_runtime_bindings", "session_runtime_binding_history"}
			if head >= 9 {
				tables = append(tables, "session_bootstrap_checkpoints")
			}
			tableCols := map[string][]string{}
			before := map[string]string{}
			for _, table := range tables {
				rows, err := db.Query("SELECT * FROM " + table + " LIMIT 0")
				if err != nil {
					t.Fatalf("query columns %s: %v", table, err)
				}
				cols, err := rows.Columns()
				_ = rows.Close()
				if err != nil {
					t.Fatalf("read columns %s: %v", table, err)
				}
				tableCols[table] = cols
				before[table] = dumpTable(t, db, table, cols...)
			}
			if err := db.Close(); err != nil {
				t.Fatalf("close fixture: %v", err)
			}

			s, err := Open(path)
			if err != nil {
				t.Fatalf("Open() migrates v%d: %v", head, err)
			}
			t.Cleanup(func() { _ = s.Close() })
			for _, table := range tables {
				after := dumpTable(t, s.db, table, tableCols[table]...)
				if after != before[table] {
					t.Errorf("%s changed by migration:\nbefore %s\nafter  %s", table, before[table], after)
				}
			}
			var version, intents int
			if want := schemaMigrations[len(schemaMigrations)-1].Version; s.db.QueryRow("SELECT MAX(version) FROM schema_migrations").Scan(&version) != nil || version != want {
				t.Fatalf("schema head = %d; want %d", version, want)
			}
			if err := s.db.QueryRow("SELECT COUNT(*) FROM session_runtime_replacements").Scan(&intents); err != nil || intents != 0 {
				t.Fatalf("replacement intents after migration = %d, %v; want none synthesized", intents, err)
			}
			if _, err := s.GetPendingSessionRuntimeReplacement(context.Background(), "binding-old"); !errors.Is(err, ErrSessionRuntimeReplacementNotFound) {
				t.Fatalf("migration synthesized a replacement intent: %v", err)
			}
		})
	}
}

func TestOnlyUnknownAllocationWithoutCloneCanReturnToAllocating(t *testing.T) {
	ctx := context.Background()
	s := newStoppedReplacementStore(t, filepath.Join(t.TempDir(), "sessions.sqlite"))
	t.Cleanup(func() { _ = s.Close() })
	now := time.Now().UTC()
	if err := s.CreateSession(ctx, Session{ID: "session-2", Title: "alloc", State: "READY", PreferredBackend: "codex-a", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}
	if err := s.CreateSessionEpoch(ctx, SessionEpoch{ID: "epoch-2", SessionID: "session-2", Sequence: 1, Backend: "codex-a", IdentityID: "identity-a", State: "ACTIVE", StartedAt: now}); err != nil {
		t.Fatalf("CreateSessionEpoch() error = %v", err)
	}
	allocated, err := s.ReserveSessionRuntimeBinding(ctx, SessionRuntimeBinding{ID: "binding-2", SessionID: "session-2", EpochID: "epoch-2", VMID: 4003, Generation: "gen-1", State: "ALLOCATING", CreatedAt: now, UpdatedAt: now})
	if err != nil {
		t.Fatalf("ReserveSessionRuntimeBinding() error = %v", err)
	}
	if got, err := s.GetSessionRuntimeBinding(ctx, "session-2", "epoch-2"); err != nil || got.PendingOperation != "allocate" {
		t.Fatalf("reserved binding = %+v, %v; want pending allocate", got, err)
	}
	for _, step := range [][2]string{{"ALLOCATING", "UNKNOWN"}, {"UNKNOWN", "ALLOCATING"}} {
		if err := s.UpdateSessionRuntimeBindingState(ctx, allocated.ID, step[0], step[1], "", now); err != nil {
			t.Fatalf("%s -> %s for unissued allocation error = %v", step[0], step[1], err)
		}
	}
	// Once CREATING is persisted a clone may have been requested.
	for _, step := range [][2]string{{"ALLOCATING", "CREATING"}, {"CREATING", "UNKNOWN"}} {
		if err := s.UpdateSessionRuntimeBindingState(ctx, allocated.ID, step[0], step[1], "", now); err != nil {
			t.Fatalf("%s -> %s error = %v", step[0], step[1], err)
		}
	}
	if err := s.UpdateSessionRuntimeBindingState(ctx, allocated.ID, "UNKNOWN", "ALLOCATING", "", now); !errors.Is(err, ErrSessionRuntimeBindingConflict) {
		t.Fatalf("UNKNOWN create -> ALLOCATING error = %v, want conflict", err)
	}
	if got, err := s.GetSessionRuntimeBinding(ctx, "session-2", "epoch-2"); err != nil || got.State != "UNKNOWN" || got.PendingOperation != "create" {
		t.Fatalf("binding = %+v, %v; want retained UNKNOWN create", got, err)
	}
}

// walkReplacementToDestroy drives a pending intent through the recorded
// phases as the Manager would after each observed external step.
func walkReplacementToDestroy(t *testing.T, s *Store, bindingID, target string, targetVMID int, targetWorkspace string) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	if err := s.ReserveSessionRuntimeReplacementTarget(ctx, bindingID, target, targetVMID, now); err != nil {
		t.Fatalf("ReserveSessionRuntimeReplacementTarget(%d) error = %v", targetVMID, err)
	}
	tuple, err := s.ReadReplacementTuple(ctx, bindingID, target)
	if err != nil {
		t.Fatalf("ReadReplacementTuple error = %v", err)
	}
	// clone
	openClone, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
		Expect: tuple, NewPhase: ReplacementCloneRequested, Kind: "clone", TargetVMID: targetVMID, Now: now,
	})
	if err != nil {
		t.Fatalf("open clone: %v", err)
	}
	tuple, err = s.SettleReplacementIssuance(ctx, SettleReplacementInput{
		Expect: openClone, OpID: openClone.OpID, Evidence: Evidence{Kind: "S0", Outcome: "succeeded"}, NewPhase: ReplacementCloneRequested, Now: now,
	})
	if err != nil {
		t.Fatalf("settle clone: %v", err)
	}
	// config
	openConfig, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
		Expect: tuple, NewPhase: ReplacementCloneRequested, Kind: "config", TargetVMID: targetVMID, Now: now,
	})
	if err != nil {
		t.Fatalf("open config: %v", err)
	}
	tuple, err = s.SettleReplacementIssuance(ctx, SettleReplacementInput{
		Expect: openConfig, OpID: openConfig.OpID, Evidence: Evidence{Kind: "S0", Outcome: "succeeded"}, NewPhase: ReplacementMoveRequested, Now: now,
	})
	if err != nil {
		t.Fatalf("settle config: %v", err)
	}
	// move
	openMove, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
		Expect: tuple, NewPhase: ReplacementMoveRequested, Kind: "move", TargetVMID: targetVMID, Now: now,
	})
	if err != nil {
		t.Fatalf("open move: %v", err)
	}
	tuple, err = s.SettleReplacementIssuance(ctx, SettleReplacementInput{
		Expect: openMove, OpID: openMove.OpID, Evidence: Evidence{Kind: "S0", Outcome: "succeeded"}, NewPhase: ReplacementDestroyRequested, Now: now,
	})
	if err != nil {
		t.Fatalf("settle move: %v", err)
	}
	// update target workspace volume
	res, err := s.db.ExecContext(ctx, `UPDATE session_runtime_replacements SET revision = revision + 1, target_workspace_volume_id = ?
		WHERE runtime_binding_id = ? AND target_generation = ? AND state = 'INTENT' AND phase = ?`,
		targetWorkspace, bindingID, target, ReplacementDestroyRequested)
	if err != nil {
		t.Fatalf("set target workspace: %v", err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		t.Fatalf("set target workspace rows affected = %d, err = %v", n, err)
	}
}

func TestReplacementTargetVMIDIsReservedAcrossBindingsAndIntents(t *testing.T) {
	ctx := context.Background()
	s := newStoppedReplacementStore(t, filepath.Join(t.TempDir(), "sessions.sqlite"))
	t.Cleanup(func() { _ = s.Close() })
	now := time.Now().UTC()
	if err := s.CreateSession(ctx, Session{ID: "session-2", Title: "other", State: "READY", PreferredBackend: "codex-a", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateSessionEpoch(ctx, SessionEpoch{ID: "epoch-2", SessionID: "session-2", Sequence: 1, Backend: "codex-a", IdentityID: "identity-a", State: "ACTIVE", StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.BeginSessionRuntimeReplacement(ctx, replacementIntent("gen-1", "gen-2")); err != nil {
		t.Fatalf("Begin() error = %v", err)
	}
	// The source binding VMID is still taken by the binding itself.
	if err := s.ReserveSessionRuntimeReplacementTarget(ctx, "binding-1", "gen-2", 4002, now); !errors.Is(err, ErrSessionRuntimeVMIDReserved) {
		t.Fatalf("reserve source VMID as target error = %v, want VMID reserved", err)
	}
	if err := s.ReserveSessionRuntimeReplacementTarget(ctx, "binding-1", "gen-3", 4004, now); !errors.Is(err, ErrSessionRuntimeBindingConflict) {
		t.Fatalf("reserve target for another generation error = %v, want conflict", err)
	}
	if err := s.ReserveSessionRuntimeReplacementTarget(ctx, "binding-1", "gen-2", 4004, now); err != nil {
		t.Fatalf("reserve 4004 error = %v", err)
	}
	if err := s.ReserveSessionRuntimeReplacementTarget(ctx, "binding-1", "gen-2", 4005, now); !errors.Is(err, ErrSessionRuntimeBindingConflict) {
		t.Fatalf("second target reservation error = %v, want conflict", err)
	}
	if _, err := s.ReserveSessionRuntimeBinding(ctx, SessionRuntimeBinding{ID: "binding-2", SessionID: "session-2", EpochID: "epoch-2", VMID: 4004, Generation: "gen-1", State: "ALLOCATING", CreatedAt: now, UpdatedAt: now}); !errors.Is(err, ErrSessionRuntimeVMIDReserved) {
		t.Fatalf("binding reservation of an intent target error = %v, want VMID reserved", err)
	}
	allocated, err := s.AllocateSessionRuntimeBinding(ctx, SessionRuntimeBinding{ID: "binding-2", SessionID: "session-2", EpochID: "epoch-2", Generation: "gen-1", State: "ALLOCATING", CreatedAt: now, UpdatedAt: now})
	if err != nil || allocated.VMID == 4002 || allocated.VMID == 4004 {
		t.Fatalf("AllocateSessionRuntimeBinding() = %+v, %v; want a VMID other than 4002/4004", allocated, err)
	}
	pending, err := s.GetPendingSessionRuntimeReplacement(ctx, "binding-1")
	if err != nil || pending.TargetVMID != 4004 || pending.Phase != ReplacementTargetReserved {
		t.Fatalf("pending = %+v, %v; want target 4004 reserved", pending, err)
	}
}

func TestReplacementPhasesOnlyAdvanceAndCompletionSwitchesVMIDAtomically(t *testing.T) {
	ctx := context.Background()
	s := newStoppedReplacementStore(t, filepath.Join(t.TempDir(), "sessions.sqlite"))
	t.Cleanup(func() { _ = s.Close() })
	if err := s.BeginSessionRuntimeReplacement(ctx, replacementIntent("gen-1", "gen-2")); err != nil {
		t.Fatalf("Begin() error = %v", err)
	}
	if err := s.AdvanceSessionRuntimeReplacement(ctx, "binding-1", "gen-2", ReplacementTargetReserved, ReplacementCloneRequested, ""); !errors.Is(err, ErrSessionRuntimeBindingConflict) {
		t.Fatalf("advance before target reservation error = %v, want conflict", err)
	}
	if err := s.ReserveSessionRuntimeReplacementTarget(ctx, "binding-1", "gen-2", 4007, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if err := s.AdvanceSessionRuntimeReplacement(ctx, "binding-1", "gen-2", ReplacementTargetReserved, ReplacementCloneRequested, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.CompleteSessionRuntimeReplacement(ctx, "binding-1", "gen-1", "gen-2", time.Now().UTC()); !errors.Is(err, ErrSessionRuntimeBindingConflict) {
		t.Fatalf("complete before destroy phase error = %v, want conflict", err)
	}
	if err := s.AdvanceSessionRuntimeReplacement(ctx, "binding-1", "gen-2", ReplacementCloneRequested, ReplacementTargetReserved, ""); err == nil {
		t.Fatal("phase moved backwards")
	}
	if _, err := s.db.Exec(`UPDATE session_runtime_replacements SET phase = 'reserved'`); err == nil {
		t.Fatal("trigger allowed a backwards phase update")
	}
	if _, err := s.db.Exec(`UPDATE session_runtime_replacements SET target_vmid = 4008`); err == nil {
		t.Fatal("trigger allowed changing a reserved target VMID")
	}
	// In schema 17, advancing a request phase directly without a settled request is rejected by trigger srr_phase_needs_settlement.
	if err := s.AdvanceSessionRuntimeReplacement(ctx, "binding-1", "gen-2", ReplacementCloneRequested, ReplacementMoveRequested, ""); err == nil {
		t.Fatal("direct phase advance without settled request succeeded, want schema17 trigger rejection")
	}
	stepNow := time.Now().UTC()
	repTuple, err := s.ReadReplacementTuple(ctx, "binding-1", "gen-2")
	if err != nil {
		t.Fatal(err)
	}
	// clone
	openClone, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
		Expect: repTuple, NewPhase: ReplacementCloneRequested, Kind: "clone", TargetVMID: 4007, Now: stepNow,
	})
	if err != nil {
		t.Fatalf("open clone: %v", err)
	}
	repTuple, err = s.SettleReplacementIssuance(ctx, SettleReplacementInput{
		Expect: openClone, OpID: openClone.OpID, Evidence: Evidence{Kind: "S0", Outcome: "succeeded"}, NewPhase: ReplacementCloneRequested, Now: stepNow,
	})
	if err != nil {
		t.Fatalf("settle clone: %v", err)
	}
	// config -> move_requested
	openConfig, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
		Expect: repTuple, NewPhase: ReplacementCloneRequested, Kind: "config", TargetVMID: 4007, Now: stepNow,
	})
	if err != nil {
		t.Fatalf("open config: %v", err)
	}
	repTuple, err = s.SettleReplacementIssuance(ctx, SettleReplacementInput{
		Expect: openConfig, OpID: openConfig.OpID, Evidence: Evidence{Kind: "S0", Outcome: "succeeded"}, NewPhase: ReplacementMoveRequested, Now: stepNow,
	})
	if err != nil {
		t.Fatalf("settle config: %v", err)
	}
	// move -> destroy_requested
	openMove, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{
		Expect: repTuple, NewPhase: ReplacementMoveRequested, Kind: "move", TargetVMID: 4007, Now: stepNow,
	})
	if err != nil {
		t.Fatalf("open move: %v", err)
	}
	repTuple, err = s.SettleReplacementIssuance(ctx, SettleReplacementInput{
		Expect: openMove, OpID: openMove.OpID, Evidence: Evidence{Kind: "S0", Outcome: "succeeded"}, NewPhase: ReplacementDestroyRequested, Now: stepNow,
	})
	if err != nil {
		t.Fatalf("settle move: %v", err)
	}
	// Non-pool workspace volume is rejected by CHECK constraint
	if _, err := s.db.Exec(`UPDATE session_runtime_replacements SET revision = revision + 1, target_workspace_volume_id = 'local:not-a-pool-volume' WHERE runtime_binding_id = 'binding-1'`); err == nil {
		t.Fatal("CHECK constraint allowed non-pool target workspace")
	}
	if _, err := s.db.Exec(`UPDATE session_runtime_replacements SET revision = revision + 1, target_workspace_volume_id = 'pool:subvol-4007-disk-0' WHERE runtime_binding_id = 'binding-1' AND target_generation = 'gen-2'`); err != nil {
		t.Fatalf("set pool target workspace: %v", err)
	}
	if err := s.CompleteSessionRuntimeReplacement(ctx, "binding-1", "gen-1", "gen-2", time.Now().UTC()); err != nil {
		t.Fatalf("Complete() error = %v", err)
	}
	binding, err := s.GetSessionRuntimeBinding(ctx, "session-1", "epoch-1")
	if err != nil || binding.VMID != 4007 || binding.Generation != "gen-2" || binding.State != "CREATING" || binding.PendingOperation != "create" {
		t.Fatalf("completed binding = %+v, %v; want CREATING gen-2 on 4007", binding, err)
	}
	session, err := s.GetSession(ctx, "session-1")
	if err != nil || session.WorkspaceVolumeID != "pool:subvol-4007-disk-0" {
		t.Fatalf("Session workspace = %q, %v; want moved volume", session.WorkspaceVolumeID, err)
	}
	history, err := s.ListSessionRuntimeBindingHistory(ctx, "session-1", "epoch-1")
	if err != nil || len(history) != 1 || history[0].VMID != 4002 || history[0].Generation != "gen-1" {
		t.Fatalf("history = %+v, %v; want gen-1 archived on 4002", history, err)
	}
	completed, err := s.GetSessionRuntimeReplacement(ctx, "binding-1", "gen-2")
	if err != nil || completed.State != "COMPLETE" || completed.TargetVMID != 4007 || completed.TargetWorkspaceVolumeID != "pool:subvol-4007-disk-0" {
		t.Fatalf("completed intent = %+v, %v", completed, err)
	}
}

func TestDiscardSessionWorkspaceVolumeRequiresExactRecordedVolume(t *testing.T) {
	ctx := context.Background()
	s := newStoppedReplacementStore(t, filepath.Join(t.TempDir(), "sessions.sqlite"))
	t.Cleanup(func() { _ = s.Close() })
	if err := s.DiscardSessionWorkspaceVolume(ctx, "session-1", "pool:subvol-9999-disk-0"); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("discard mismatched volume error = %v, want invalid", err)
	}
	if err := s.DiscardSessionWorkspaceVolume(ctx, "session-1", "pool:subvol-4002-disk-1"); err != nil {
		t.Fatalf("DiscardSessionWorkspaceVolume() error = %v", err)
	}
	if session, err := s.GetSession(ctx, "session-1"); err != nil || session.WorkspaceVolumeID != "" {
		t.Fatalf("workspace after discard = %q, %v; want cleared", session.WorkspaceVolumeID, err)
	}
	if err := s.DiscardSessionWorkspaceVolume(ctx, "session-1", "pool:subvol-4002-disk-1"); err != nil {
		t.Fatalf("idempotent discard error = %v", err)
	}
}

func TestMigrationV15KeepsLegacyReplacementIntentAsReserved(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v14.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	statements := []string{"CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY)"}
	for _, migration := range schemaMigrations {
		if migration.Version > 14 {
			break
		}
		statements = append(statements, migration.Statements...)
		statements = append(statements, fmt.Sprintf("INSERT INTO schema_migrations(version) VALUES (%d)", migration.Version))
	}
	statements = append(statements,
		`INSERT INTO sessions (id, title, state, preferred_backend, created_at, updated_at, workspace_volume_id) VALUES ('s', 't', 'READY', 'codex-a', '2026-10-03T00:00:00Z', '2026-10-03T00:00:00Z', 'pool:subvol-4002-disk-0')`,
		`INSERT INTO session_epochs (id, session_id, sequence, backend, identity_id, state) VALUES ('e', 's', 1, 'codex-a', 'codex-a', 'STARTING')`,
		`INSERT INTO session_runtime_bindings (id, session_id, epoch_id, vmid, generation, state, created_at, updated_at, pending_operation) VALUES ('b', 's', 'e', 4002, 'g1', 'UNKNOWN', '2026-10-03T00:00:00Z', '2026-10-03T00:00:00Z', 'replace')`,
		`INSERT INTO session_runtime_replacements (runtime_binding_id, session_id, epoch_id, vmid, source_generation, target_generation, workspace_volume_id, state, created_at) VALUES ('b', 's', 'e', 4002, 'g1', 'g2', 'pool:subvol-4002-disk-0', 'INTENT', '2026-10-03T00:00:00Z')`,
	)
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("build v14 fixture: %v\n%s", err, statement)
		}
	}
	_ = db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open() migrates v14: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	pending, err := s.GetPendingSessionRuntimeReplacement(ctx, "b")
	if err != nil || pending.Phase != ReplacementReserved || pending.TargetVMID != 0 || pending.TargetWorkspaceVolumeID != "" || pending.SourceGeneration != "g1" || pending.TargetGeneration != "g2" || pending.WorkspaceVolumeID != "pool:subvol-4002-disk-0" {
		t.Fatalf("legacy intent after v15 = %+v, %v; want reserved with no target", pending, err)
	}
}
