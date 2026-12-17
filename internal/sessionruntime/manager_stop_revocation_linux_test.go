//go:build linux

package sessionruntime

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/sessionadmission"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

func TestManagerGenuineInstanceAdmissionStopResumeAuthorizesE5(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "manager-stop-proof.sqlite")
	lock, err := sessionadmission.AcquireInstanceLock(path)
	if err != nil {
		t.Fatal(err)
	}
	runtime := &fakeRuntime{available: true}
	db, _ := setupManagerAtWithEpochState(t, path, runtime, "STARTING")
	config := Config{Admission: lock.AdmissionRegistry(), InstanceLock: lock, TemplateVMID: 3900, SystemStorage: "local", WorkspaceStorage: "pool", WorkspaceSizeGiB: 32}
	wrong := config
	wrong.Admission = sessionadmission.NewRegistry()
	if _, err := NewManager(db, runtime, wrong); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("foreign registry accepted: %v", err)
	}
	manager, err := NewManager(db, runtime, config)
	if err != nil {
		t.Fatal(err)
	}
	_ = createReadyRuntime(t, manager)
	tuple, err := db.ReadLifecycleTuple(ctx, "session-a")
	if err != nil {
		t.Fatal(err)
	}
	intent, err := db.RecordLifecycleEpochThreadIntent(ctx, store.SessionEpochThreadIntentInput{Expect: tuple, Pin: store.SessionThreadPin{ModelProvider: "openai", Model: "gpt-test", Effort: "high"}, At: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ResolveSessionEpochThreadStart(ctx, store.SessionEpochThreadStartInput{Expect: intent.Tuple, Outcome: store.SessionEpochThreadStartAmbiguous, Now: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if err := manager.Stop(ctx, "session-a", "epoch-a"); err != nil {
		t.Fatal(err)
	}
	if err := manager.Resume(ctx, "session-a", "epoch-a"); err != nil {
		t.Fatal(err)
	}
	ready, err := db.ReadLifecycleTuple(ctx, "session-a")
	if err != nil {
		t.Fatal(err)
	}
	result, err := db.ReconcileSessionEpochThreadObservation(ctx, store.SessionEpochThreadObservationInput{Complete: true, Expect: ready, ExpectedCWD: "/workspace", Now: time.Now().UTC()})
	if err != nil || !result.Changed || result.Tuple.Epoch.State != "STARTING" {
		t.Fatalf("production Manager Stop lacked E5 authority: %+v %v", result, err)
	}
}
