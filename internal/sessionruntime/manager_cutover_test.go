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
// (e.g. clone, start, stop, delete, move), an open issuance record is durably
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

	seenIssuances := make(map[string]string)
	runtime := &fakeRuntime{
		available: true,
		onCall: func(method string) {
			tuple, err := db.ReadBindingTuple(context.Background(), "bind-1")
			if err == nil && tuple.OpID != "" {
				seenIssuances[method] = tuple.OpKind
			}
			repTuple, err := db.ReadReplacementTuple(context.Background(), "bind-1", "gen-2")
			if err == nil && repTuple.OpID != "" {
				seenIssuances["replace-"+method] = repTuple.OpKind
			}
		},
		onStartCall: func() {
			tuple, err := db.ReadBindingTuple(context.Background(), "bind-1")
			if err == nil && tuple.OpID != "" {
				seenIssuances["start"] = tuple.OpKind
			}
		},
		onStopCall: func() {
			tuple, err := db.ReadBindingTuple(context.Background(), "bind-1")
			if err == nil && tuple.OpID != "" {
				seenIssuances["stop"] = tuple.OpKind
			}
		},
	}

	manager, err := NewManager(db, runtime, Config{
		TemplateVMID: 3900, SystemStorage: "local", WorkspaceStorage: "pool", WorkspaceSizeGiB: 32,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Create: exercises clone, config, start
	_, err = manager.Create(context.Background(), CreateRequest{
		ID: "bind-1", SessionID: "sess-1", EpochID: "ep-1", Generation: "gen-1",
	})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	if seenIssuances["clone"] != "clone" {
		t.Errorf("expected open clone issuance before clone call, got %q", seenIssuances["clone"])
	}
	if seenIssuances["start"] != "start" {
		t.Errorf("expected open start issuance before start call, got %q", seenIssuances["start"])
	}

	// 2. Stop: exercises stop
	if err := manager.Stop(context.Background(), "sess-1", "ep-1"); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	if seenIssuances["stop"] != "stop" {
		t.Errorf("expected open stop issuance before stop call, got %q", seenIssuances["stop"])
	}

	// 3. Resume: exercises start
	seenIssuances["start"] = ""
	if err := manager.Resume(context.Background(), "sess-1", "ep-1"); err != nil {
		t.Fatalf("Resume failed: %v", err)
	}
	if seenIssuances["start"] != "start" {
		t.Errorf("expected open start issuance before resume start call, got %q", seenIssuances["start"])
	}

	// Stop again before replace
	if err := manager.Stop(context.Background(), "sess-1", "ep-1"); err != nil {
		t.Fatalf("Stop before Replace failed: %v", err)
	}

	// 4. Replace: exercises clone, move, destroy on replacement
	replaced, err := manager.Replace(context.Background(), "sess-1", "ep-1", "gen-2")
	if err != nil {
		t.Fatalf("Replace failed: %v", err)
	}
	if seenIssuances["replace-clone"] != "clone" {
		t.Errorf("expected open clone replacement issuance, got %q", seenIssuances["replace-clone"])
	}
	if seenIssuances["replace-move"] != "move" {
		t.Errorf("expected open move replacement issuance, got %q", seenIssuances["replace-move"])
	}
	if seenIssuances["replace-delete"] != "destroy" {
		t.Errorf("expected open destroy replacement issuance, got %q", seenIssuances["replace-delete"])
	}

	// Stop replaced before Delete
	if err := manager.Stop(context.Background(), "sess-1", "ep-1"); err != nil {
		t.Fatalf("Stop replaced failed: %v", err)
	}

	// 5. Delete: exercises destroy
	seenIssuances["delete"] = ""
	runtime.onCall = func(method string) {
		tuple, err := db.ReadBindingTuple(context.Background(), replaced.ID)
		if err == nil && tuple.OpID != "" {
			seenIssuances[method] = tuple.OpKind
		}
	}
	if err := manager.Delete(context.Background(), "sess-1", "ep-1", true); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	if seenIssuances["delete"] != "destroy" {
		t.Errorf("expected open destroy issuance before delete call, got %q", seenIssuances["delete"])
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

// TestManager_LateDelivery_RefusesStopWithoutSettlement verifies that
// Stop-of-stuck-start refuses to record STOPPED without evidence S in
// session_op_settlements, even when Proxmox observes stopped and ActiveTasks is false.
func TestManager_LateDelivery_RefusesStopWithoutSettlement(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "late_delivery_stop.sqlite")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	now := time.Now().UTC()
	if err := db.CreateSession(context.Background(), store.Session{
		ID: "sess-late", Title: "Test", State: "READY", PreferredBackend: "codex-a", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateSessionEpoch(context.Background(), store.SessionEpoch{
		ID: "ep-late", SessionID: "sess-late", Sequence: 1, Backend: "codex-a", IdentityID: "ident-1", State: "ACTIVE", StartedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	// Create and start a runtime normally so chain admission has clone + config
	runtime := &fakeRuntime{
		available: true,
	}
	manager, err := NewManager(db, runtime, Config{
		TemplateVMID: 3900, SystemStorage: "local", WorkspaceStorage: "pool", WorkspaceSizeGiB: 32,
	})
	if err != nil {
		t.Fatal(err)
	}

	created, err := manager.Create(context.Background(), CreateRequest{
		ID: "bind-late", SessionID: "sess-late", EpochID: "ep-late", Generation: "gen-1",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Stop it normally
	if err := manager.Stop(context.Background(), "sess-late", "ep-late"); err != nil {
		t.Fatal(err)
	}

	// Now simulate a stuck start: open a start issuance, transition to STARTING without settling
	tuple, err := db.ReadBindingTuple(context.Background(), created.ID)
	if err != nil {
		t.Fatal(err)
	}
	startTuple, err := db.OpenBindingIssuance(context.Background(), store.OpenIssuanceInput{
		BindingID:           created.ID,
		Expect:              tuple,
		NewState:            "STARTING",
		NewPendingOperation: "start",
		Kind:                "start",
		Now:                 now,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Guest is observed as stopped in Proxmox, and no active tasks
	runtime.guests[created.VMID] = &fakeGuest{state: RuntimeStopped}

	// Stop MUST refuse because no settlement evidence S exists yet for this start
	err = manager.Stop(context.Background(), "sess-late", "ep-late")
	if !errors.Is(err, ErrReconciliationNeeded) {
		t.Fatalf("expected ErrReconciliationNeeded without start settlement S, got: %v", err)
	}

	// Now settle the start issuance with evidence S0
	_, err = db.SettleBindingIssuance(context.Background(), store.SettleInput{
		BindingID:           created.ID,
		OpID:                startTuple.OpID,
		Expect:              startTuple,
		Evidence:            store.Evidence{Kind: "S0", Outcome: "succeeded"},
		NewState:            "STARTING",
		NewPendingOperation: "start",
		KeepTail:            true,
		Now:                 now,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Now Stop-of-stuck-start succeeds because evidence S exists and ActiveTasks is false
	if err := manager.Stop(context.Background(), "sess-late", "ep-late"); err != nil {
		t.Fatalf("expected stop to succeed once evidence S is recorded, got: %v", err)
	}
	stopped, err := db.GetSessionRuntimeBinding(context.Background(), "sess-late", "ep-late")
	if err != nil || stopped.State != "STOPPED" {
		t.Fatalf("binding = %+v, %v; want STOPPED", stopped, err)
	}
}

// TestManager_LateDelivery_ReconcileRefusesWithoutIssuance verifies that
// Reconcile on UNKNOWN refuses status-only completion when no open issuance exists.
func TestManager_LateDelivery_ReconcileRefusesWithoutIssuance(t *testing.T) {
	for _, op := range []string{"start", "stop", "delete"} {
		t.Run("pending_"+op, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "reconcile_no_issuance_"+op+".sqlite")
			db, err := store.Open(dbPath)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()

			now := time.Now().UTC()
			if err := db.CreateSession(context.Background(), store.Session{
				ID: "sess-r", Title: "Test", State: "READY", PreferredBackend: "codex-a", CreatedAt: now, UpdatedAt: now,
			}); err != nil {
				t.Fatal(err)
			}
			if err := db.CreateSessionEpoch(context.Background(), store.SessionEpoch{
				ID: "ep-r", SessionID: "sess-r", Sequence: 1, Backend: "codex-a", IdentityID: "ident-1", State: "ACTIVE", StartedAt: now,
			}); err != nil {
				t.Fatal(err)
			}

			// Insert UNKNOWN binding with pending_op but empty pending_op_id
			binding, err := db.ReserveSessionRuntimeBinding(context.Background(), store.SessionRuntimeBinding{
				ID: "bind-r", SessionID: "sess-r", EpochID: "ep-r", VMID: 4011, Generation: "gen-1",
				State: "ALLOCATING", CreatedAt: now, UpdatedAt: now,
			})
			if err != nil {
				t.Fatal(err)
			}
			switch op {
			case "start":
				_ = db.UpdateSessionRuntimeBindingState(context.Background(), binding.ID, "ALLOCATING", "CREATING", "", now)
				_ = db.UpdateSessionRuntimeBindingState(context.Background(), binding.ID, "CREATING", "STARTING", "", now)
				_ = db.UpdateSessionRuntimeBindingState(context.Background(), binding.ID, "STARTING", "UNKNOWN", "", now)
			case "stop":
				_ = db.UpdateSessionRuntimeBindingState(context.Background(), binding.ID, "ALLOCATING", "CREATING", "", now)
				_ = db.UpdateSessionRuntimeBindingState(context.Background(), binding.ID, "CREATING", "STARTING", "", now)
				_ = db.UpdateSessionRuntimeBindingState(context.Background(), binding.ID, "STARTING", "READY", "", now)
				_ = db.UpdateSessionRuntimeBindingState(context.Background(), binding.ID, "READY", "STOPPING", "", now)
				_ = db.UpdateSessionRuntimeBindingState(context.Background(), binding.ID, "STOPPING", "UNKNOWN", "", now)
			case "delete":
				_ = db.UpdateSessionRuntimeBindingState(context.Background(), binding.ID, "ALLOCATING", "CREATING", "", now)
				_ = db.UpdateSessionRuntimeBindingState(context.Background(), binding.ID, "CREATING", "STARTING", "", now)
				_ = db.UpdateSessionRuntimeBindingState(context.Background(), binding.ID, "STARTING", "READY", "", now)
				_ = db.UpdateSessionRuntimeBindingState(context.Background(), binding.ID, "READY", "STOPPING", "", now)
				_ = db.UpdateSessionRuntimeBindingState(context.Background(), binding.ID, "STOPPING", "STOPPED", "", now)
				_ = db.UpdateSessionRuntimeBindingState(context.Background(), binding.ID, "STOPPED", "DELETING", "", now)
				_ = db.UpdateSessionRuntimeBindingState(context.Background(), binding.ID, "DELETING", "UNKNOWN", "", now)
			}

			runtime := &fakeRuntime{
				available: true,
				guests: map[int]*fakeGuest{
					4011: {state: RuntimeRunning},
				},
			}
			if op == "delete" {
				delete(runtime.guests, 4011) // missing
			}
			manager, err := NewManager(db, runtime, Config{
				TemplateVMID: 3900, SystemStorage: "local", WorkspaceStorage: "pool", WorkspaceSizeGiB: 32,
			})
			if err != nil {
				t.Fatal(err)
			}

			_, err = manager.Reconcile(context.Background(), "sess-r", "ep-r")
			if !errors.Is(err, ErrReconciliationNeeded) {
				t.Fatalf("pending %s: Reconcile error = %v; want ErrReconciliationNeeded", op, err)
			}
		})
	}
}
