package orchestrator

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/WilliamLi0623/codex-homelab/internal/capacity"
	"github.com/WilliamLi0623/codex-homelab/internal/store"
)

// cancellingStopOps cancels the caller's context while STOP reports an
// unknown outcome, so a checkpoint that reuses that context cannot persist it.
type cancellingStopOps struct {
	adapterReleaseOps
	cancel context.CancelFunc
	stops  int
}

func (o *cancellingStopOps) Stop(context.Context, capacity.Node) error {
	o.stops++
	if o.cancel != nil {
		o.cancel()
		o.cancel = nil
		return capacity.ErrUnknown
	}
	return nil
}

func TestCapacityAdapterReleaseKeepsUnknownWhenCallerContextIsCancelledDuringStop(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "release.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	stored, _, err := db.ClaimCapacity(context.Background(), store.CapacityClaimRequest{TaskID: "t", AttemptID: "a", Generation: "gen", Priority: 1})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ops := &cancellingStopOps{cancel: cancel}
	adapter := NewCapacityAdapterWithConfig(db, capacity.NewManager(&adapterRuntime{}, capacity.VMIDRange{Min: 3000, Max: 3899}), CapacityAdapterConfig{TemplateVMID: 3900, Priority: 1, ReleaseOperations: ops})
	claim := Claim{ID: stored.ID, VMID: stored.VMID, TaskID: "t", AttemptID: "a", Generation: "gen", KubeNode: "node"}
	if err := adapter.Release(ctx, claim); err == nil {
		t.Fatal("Release() with an unknown STOP succeeded")
	}
	progress, err := db.GetReleaseProgress(context.Background(), "t", "a")
	if err != nil {
		t.Fatal(err)
	}
	if progress.Step != store.ReleaseStepStop || progress.State != store.ReleaseStateUnknown {
		t.Fatalf("durable progress after unknown STOP = %s/%s, want STOP/UNKNOWN", progress.Step, progress.State)
	}
	if err := adapter.Release(context.Background(), claim); !errors.Is(err, ErrCapacityReleaseUnsafe) {
		t.Fatalf("second Release() error = %v, want ErrCapacityReleaseUnsafe", err)
	}
	if ops.stops != 1 {
		t.Fatalf("STOP submissions = %d, want 1 until reconciliation", ops.stops)
	}
}
