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

// crashingReleaseOps simulates the Controller process dying after the named
// external mutation was submitted and before its outcome was checkpointed.
type crashingReleaseOps struct {
	adapterReleaseOps
	crashAfter string
	calls      map[string]int
	// replaced makes VERIFY_IDENTITY refuse and records any mutation, as if
	// the VMID now belongs to a different guest.
	replaced         bool
	replacementTouch int
}

func (o *crashingReleaseOps) submit(step string) error {
	if o.calls == nil {
		o.calls = map[string]int{}
	}
	o.calls[step]++
	if o.replaced {
		o.replacementTouch++
	}
	if o.crashAfter == step {
		o.crashAfter = ""
		panic("simulated process loss after external " + step)
	}
	return nil
}

func (o *crashingReleaseOps) Cordon(context.Context, capacity.Node) error {
	return o.submit("cordon")
}
func (o *crashingReleaseOps) Drain(context.Context, capacity.Node) error {
	return o.submit("drain")
}
func (o *crashingReleaseOps) RemoveNode(context.Context, capacity.Node) error {
	return o.submit("remove-node")
}
func (o *crashingReleaseOps) Stop(context.Context, capacity.Node) error {
	return o.submit("stop")
}
func (o *crashingReleaseOps) Destroy(context.Context, capacity.Node) error {
	return o.submit("destroy")
}
func (o *crashingReleaseOps) VerifyIdentity(context.Context, capacity.Node) error {
	if o.replaced {
		return capacity.ErrIdentityInvalid
	}
	return nil
}

func TestCapacityAdapterReleaseDoesNotReplayMutationAfterCrashBeforeCheckpoint(t *testing.T) {
	cases := []struct {
		crashAfter string
		step       string
	}{
		{"cordon", store.ReleaseStepCordon},
		{"drain", store.ReleaseStepDrain},
		{"remove-node", store.ReleaseStepRemoveNode},
		{"stop", store.ReleaseStepStop},
		{"destroy", store.ReleaseStepDestroy},
	}
	for _, tc := range cases {
		t.Run(tc.crashAfter, func(t *testing.T) {
			ctx := context.Background()
			dbPath := filepath.Join(t.TempDir(), "release.sqlite")
			db, err := store.Open(dbPath)
			if err != nil {
				t.Fatal(err)
			}
			ops := &crashingReleaseOps{crashAfter: tc.crashAfter}
			manager := capacity.NewManager(&adapterRuntime{}, capacity.VMIDRange{Min: 3000, Max: 3899})
			config := CapacityAdapterConfig{TemplateVMID: 3900, Priority: 1, ReleaseOperations: ops}
			claim, err := NewCapacityAdapterWithConfig(db, manager, config).Create(ctx, ClaimRequest{TaskID: "task", AttemptID: "attempt"})
			if err != nil {
				t.Fatal(err)
			}
			func() {
				defer func() {
					if recover() == nil {
						t.Error("expected the simulated crash")
					}
				}()
				_ = NewCapacityAdapterWithConfig(db, manager, config).Release(ctx, claim)
			}()
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			db, err = store.Open(dbPath)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			// The VMID is reused by another guest before the restart resumes.
			ops.replaced = true
			err = NewCapacityAdapterWithConfig(db, manager, config).Release(ctx, claim)
			if got := ops.calls[tc.crashAfter]; got != 1 {
				t.Fatalf("%s submissions = %d, want exactly the pre-crash one (Release() error = %v)", tc.crashAfter, got, err)
			}
			if ops.replacementTouch != 0 {
				t.Fatalf("%d mutations reached the replacement guest (Release() error = %v)", ops.replacementTouch, err)
			}
			if !errors.Is(err, ErrCapacityReleaseUnsafe) {
				t.Fatalf("Release() after restart error = %v, want ErrCapacityReleaseUnsafe", err)
			}
			progress, err := db.GetReleaseProgress(ctx, "task", "attempt")
			if err != nil {
				t.Fatal(err)
			}
			if progress.Step != tc.step || progress.State != store.ReleaseStateUnknown {
				t.Fatalf("durable progress after interrupted %s = %s/%s, want %s/UNKNOWN", tc.crashAfter, progress.Step, progress.State, tc.step)
			}
		})
	}
}
