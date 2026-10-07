package sessionruntime

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/WilliamLi0623/codex-homelab/internal/store"
)

// TestManager_IssuanceBeforeMutatingCall tests that before each mutating call
// (e.g. clone, start, stop, delete), an open issuance record is durably
// written to the database with non-empty pending_op_id and matching kind.
func TestManager_IssuanceBeforeMutatingCall(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "issuance_before_call.sqlite")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	now := time.Now().UTC()
	if err := db.CreateSession(context.Background(), store.Session{
		ID: "sess-1", Title: "Test", State: "READY", PreferredBackend: "codex-a", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateSessionEpoch(context.Background(), store.SessionEpoch{
		ID: "ep-1", SessionID: "sess-1", Sequence: 1, Backend: "codex-a", IdentityID: "ident-1", State: "ACTIVE", StartedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	var sawOpenIssuance bool
	runtime := &fakeRuntime{
		available: true,
		onCall: func(method string) {
			tuple, err := db.ReadBindingTuple(context.Background(), "bind-1")
			if err == nil && tuple.OpID != "" && tuple.OpKind != "" {
				sawOpenIssuance = true
			}
		},
	}

	manager, err := NewManager(db, runtime, Config{
		TemplateVMID: 3900, SystemStorage: "local", WorkspaceStorage: "pool", WorkspaceSizeGiB: 32,
	})
	if err != nil {
		t.Fatal(err)
	}

	_, err = manager.Create(context.Background(), CreateRequest{
		ID: "bind-1", SessionID: "sess-1", EpochID: "ep-1", Generation: "gen-1",
	})
	if err != nil {
		t.Logf("Create returned %v", err)
	}

	if !sawOpenIssuance {
		t.Fatalf("expected durable open issuance before mutating call was made to Proxmox")
	}
}

// TestManager_PersistedUPIDBeforeWait tests that when Proxmox returns a UPID,
// it is durably recorded in the database BEFORE task polling begins.
func TestManager_PersistedUPIDBeforeWait(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "upid_before_wait.sqlite")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	now := time.Now().UTC()
	if err := db.CreateSession(context.Background(), store.Session{
		ID: "sess-2", Title: "Test", State: "READY", PreferredBackend: "codex-a", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateSessionEpoch(context.Background(), store.SessionEpoch{
		ID: "ep-2", SessionID: "sess-2", Sequence: 1, Backend: "codex-a", IdentityID: "ident-1", State: "ACTIVE", StartedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	var sawPersistedUPID bool
	runtime := &fakeRuntime{
		available: true,
		onCall: func(method string) {
			tuple, err := db.ReadBindingTuple(context.Background(), "bind-2")
			if err == nil && tuple.TaskUPID != "" {
				sawPersistedUPID = true
			}
		},
	}

	manager, err := NewManager(db, runtime, Config{
		TemplateVMID: 3900, SystemStorage: "local", WorkspaceStorage: "pool", WorkspaceSizeGiB: 32,
	})
	if err != nil {
		t.Fatal(err)
	}

	_, err = manager.Create(context.Background(), CreateRequest{
		ID: "bind-2", SessionID: "sess-2", EpochID: "ep-2", Generation: "gen-1",
	})
	if err != nil {
		t.Logf("Create returned %v", err)
	}

	if !sawPersistedUPID {
		t.Fatalf("expected UPID to be persisted in database before waitTask polling")
	}
}

// TestManager_ReconcileNeverSendsMutations tests that Manager.Reconcile
// on an ambiguous binding never sends mutating requests (clone, start, stop, delete, etc.).
func TestManager_ReconcileNeverSendsMutations(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "reconcile_no_mutations.sqlite")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	now := time.Now().UTC()
	if err := db.CreateSession(context.Background(), store.Session{
		ID: "sess-3", Title: "Test", State: "READY", PreferredBackend: "codex-a", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateSessionEpoch(context.Background(), store.SessionEpoch{
		ID: "ep-3", SessionID: "sess-3", Sequence: 1, Backend: "codex-a", IdentityID: "ident-1", State: "ACTIVE", StartedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	var mutatingCalls int32
	runtime := &fakeRuntime{
		available: true,
		onCall: func(method string) {
			if method == "clone" || method == "start" || method == "stop" || method == "delete" || method == "move" {
				atomic.AddInt32(&mutatingCalls, 1)
			}
		},
	}

	manager, err := NewManager(db, runtime, Config{
		TemplateVMID: 3900, SystemStorage: "local", WorkspaceStorage: "pool", WorkspaceSizeGiB: 32,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Insert an ambiguous binding in UNKNOWN with create pending
	_, err = db.ReserveSessionRuntimeBinding(context.Background(), store.SessionRuntimeBinding{
		ID: "bind-3", SessionID: "sess-3", EpochID: "ep-3", VMID: 4003, Generation: "gen-1",
		State: "ALLOCATING", CreatedAt: now, UpdatedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}

	_ = manager.markUnknown(context.Background(), store.SessionRuntimeBinding{
		ID: "bind-3", SessionID: "sess-3", EpochID: "ep-3", VMID: 4003, Generation: "gen-1", State: "ALLOCATING",
	}, "ALLOCATING", errors.New("simulated crash"))

	// Reconcile must only observe, never send mutations
	_, _ = manager.Reconcile(context.Background(), "sess-3", "ep-3")

	if got := atomic.LoadInt32(&mutatingCalls); got != 0 {
		t.Fatalf("expected 0 mutating calls during Reconcile, got %d", got)
	}
}
