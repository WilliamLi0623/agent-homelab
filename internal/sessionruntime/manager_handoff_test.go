package sessionruntime

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/WilliamLi0623/codex-homelab/internal/store"
)

// A successor-preparation failure must not discard the definite synchronous
// predecessor receipt: config S0 (respectively attach S0) stays durably
// settled, the successor stays provably unsent, and explicit continuation
// finishes the replacement without resending anything.
func TestHandoffConfigSuccessSurvivesMovePrepareFailure(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "sessions.sqlite")
	runtime := &fakeRuntime{available: true}
	db, manager := setupManagerAt(t, path, runtime)
	createReadyRuntime(t, manager)
	failMove := true
	runtime.onPrepare = func(_ context.Context, request MutationRequest) (PreparedMutation, error) {
		if failMove && request.Kind == "move" {
			return PreparedMutation{}, errors.New("transient move preflight read failure")
		}
		return runtime.prepareDefault(request)
	}
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); err == nil {
		t.Fatal("Replace succeeded despite move preparation failure")
	}
	tuple, err := db.ReadReplacementTuple(ctx, "binding-a", "gen-2")
	if err != nil {
		t.Fatal(err)
	}
	if tuple.Phase != store.ReplacementMoveRequested || tuple.OpID != "" {
		t.Fatalf("replacement = %+v; want settled move_requested with no open issuance", tuple)
	}
	if ok, err := db.ReplacementKindSucceeded(ctx, tuple, "config"); err != nil || !ok {
		t.Fatalf("config S0 receipt lost: ok=%t err=%v", ok, err)
	}
	if ok, err := db.ReplacementKindSucceeded(ctx, tuple, "move"); err != nil || ok {
		t.Fatalf("move recorded without ever being sent: ok=%t err=%v", ok, err)
	}
	if runtime.moveCalls != 0 {
		t.Fatalf("move submitted %d times; successor must stay unsent", runtime.moveCalls)
	}
	// Explicit continuation after the dependency recovers finishes the
	// replacement without resending the settled config.
	failMove = false
	replaced, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2")
	if err != nil || replaced.State != "READY" || replaced.Generation != "gen-2" || replaced.VMID != 4001 {
		t.Fatalf("continuation = %+v, %v; want READY gen-2 on 4001", replaced, err)
	}
	if runtime.moveCalls != 1 {
		t.Fatalf("move calls = %d, want exactly one send after recovery", runtime.moveCalls)
	}
}

// Cancellation during successor preparation still persists the predecessor
// receipt, and a restarted manager continues explicitly.
func TestHandoffConfigSuccessSurvivesCancelledPrepare(t *testing.T) {
	bg := context.Background()
	path := filepath.Join(t.TempDir(), "sessions.sqlite")
	runtime := &fakeRuntime{available: true}
	db, manager := setupManagerAt(t, path, runtime)
	createReadyRuntime(t, manager)
	ctx, cancel := context.WithCancel(bg)
	runtime.onPrepare = func(_ context.Context, request MutationRequest) (PreparedMutation, error) {
		if request.Kind == "move" {
			cancel()
			return PreparedMutation{}, context.Canceled
		}
		return runtime.prepareDefault(request)
	}
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); err == nil {
		t.Fatal("Replace succeeded despite cancelled move preparation")
	}
	tuple, err := db.ReadReplacementTuple(bg, "binding-a", "gen-2")
	if err != nil {
		t.Fatal(err)
	}
	if tuple.Phase != store.ReplacementMoveRequested || tuple.OpID != "" {
		t.Fatalf("replacement = %+v; want settled move_requested with no open issuance", tuple)
	}
	if ok, err := db.ReplacementKindSucceeded(bg, tuple, "config"); err != nil || !ok {
		t.Fatalf("config S0 receipt lost across cancellation: ok=%t err=%v", ok, err)
	}
	// Restart: a fresh manager over the same database continues explicitly.
	runtime.onPrepare = nil
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	restarted, err := NewManager(reopened, runtime, Config{TemplateVMID: 3900, SystemStorage: "local", WorkspaceStorage: "pool", WorkspaceSizeGiB: 32})
	if err != nil {
		t.Fatal(err)
	}
	replaced, err := restarted.Replace(bg, "session-a", "epoch-a", "gen-2")
	if err != nil || replaced.State != "READY" || replaced.Generation != "gen-2" {
		t.Fatalf("restarted continuation = %+v, %v; want READY gen-2", replaced, err)
	}
}

func TestHandoffAttachSuccessSurvivesDestroyPrepareFailure(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "sessions.sqlite")
	runtime := &fakeRuntime{available: true}
	db, manager := setupManagerAt(t, path, runtime)
	createReadyRuntime(t, manager)
	runtime.workspaceKey = "unused0"
	failDestroy := true
	runtime.onPrepare = func(_ context.Context, request MutationRequest) (PreparedMutation, error) {
		if failDestroy && request.Kind == "destroy" {
			return PreparedMutation{}, errors.New("transient destroy preflight read failure")
		}
		return runtime.prepareDefault(request)
	}
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); err == nil {
		t.Fatal("Replace succeeded despite destroy preparation failure")
	}
	tuple, err := db.ReadReplacementTuple(ctx, "binding-a", "gen-2")
	if err != nil {
		t.Fatal(err)
	}
	if tuple.Phase != store.ReplacementDestroyRequested || tuple.OpID != "" {
		t.Fatalf("replacement = %+v; want settled destroy_requested with no open issuance", tuple)
	}
	if ok, err := db.ReplacementKindSucceeded(ctx, tuple, "attach"); err != nil || !ok {
		t.Fatalf("attach S0 receipt lost: ok=%t err=%v", ok, err)
	}
	if runtime.deleteCalls != 0 {
		t.Fatalf("destroy submitted %d times; successor must stay unsent", runtime.deleteCalls)
	}
	failDestroy = false
	replaced, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2")
	if err != nil || replaced.State != "READY" || replaced.Generation != "gen-2" || replaced.VMID != 4001 {
		t.Fatalf("continuation = %+v, %v; want READY gen-2 on 4001", replaced, err)
	}
	if runtime.deleteCalls != 1 {
		t.Fatalf("destroy calls = %d, want exactly one send after recovery", runtime.deleteCalls)
	}
}
