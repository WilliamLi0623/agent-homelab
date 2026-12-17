package orchestrator

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/capacity"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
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
	t.Parallel()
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
	t.Parallel()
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

// boundaryReleaseOps cancels the release at a successful verification, so the
// durable checkpoint is that verification COMPLETED and the next process
// resumes directly at a destructive step.
type boundaryReleaseOps struct {
	crashingReleaseOps
	boundary       string
	cancel         context.CancelFunc
	identityChecks int
	identityErr    error
}

func (o *boundaryReleaseOps) VerifyIdentity(context.Context, capacity.Node) error {
	o.identityChecks++
	if o.replaced {
		return capacity.ErrIdentityInvalid
	}
	if o.identityErr != nil {
		return o.identityErr
	}
	if o.boundary == store.ReleaseStepVerifyIdentity && o.cancel != nil {
		o.cancel()
		o.cancel = nil
	}
	return nil
}

func (o *boundaryReleaseOps) VerifyStopped(context.Context, capacity.Node) error {
	if o.boundary == store.ReleaseStepVerifyStopped && o.cancel != nil {
		o.cancel()
		o.cancel = nil
	}
	return nil
}

func resumeAfterBoundary(t *testing.T, boundary string) (*boundaryReleaseOps, *store.Store, string, *capacity.Manager, CapacityAdapterConfig, Claim) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "release.sqlite")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ops := &boundaryReleaseOps{boundary: boundary, cancel: cancel}
	manager := capacity.NewManager(&adapterRuntime{}, capacity.VMIDRange{Min: 3000, Max: 3899})
	config := CapacityAdapterConfig{TemplateVMID: 3900, Priority: 1, ReleaseOperations: ops}
	claim, err := NewCapacityAdapterWithConfig(db, manager, config).Create(context.Background(), ClaimRequest{TaskID: "task", AttemptID: "attempt"})
	if err != nil {
		t.Fatal(err)
	}
	if err := NewCapacityAdapterWithConfig(db, manager, config).Release(ctx, claim); err == nil {
		t.Fatal("Release() was not interrupted at the verification boundary")
	}
	progress, err := db.GetReleaseProgress(context.Background(), "task", "attempt")
	if err != nil {
		t.Fatal(err)
	}
	if progress.Step != boundary || progress.State != store.ReleaseStateCompleted {
		t.Fatalf("durable boundary = %s/%s, want %s/COMPLETED", progress.Step, progress.State, boundary)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return ops, db, dbPath, manager, config, claim
}

func TestCapacityAdapterResumedDestructiveStepRechecksGuestIdentity(t *testing.T) {
	t.Parallel()
	cases := []struct {
		boundary string
		resumed  string
	}{
		{store.ReleaseStepVerifyIdentity, store.ReleaseStepStop},
		{store.ReleaseStepVerifyStopped, store.ReleaseStepDestroy},
	}
	for _, tc := range cases {
		for name, identityErr := range map[string]error{"replaced_guest": nil, "ambiguous_check": capacity.ErrUnknown} {
			t.Run(tc.boundary+"/"+name, func(t *testing.T) {
				ops, db, _, manager, config, claim := resumeAfterBoundary(t, tc.boundary)
				if identityErr == nil {
					ops.replaced = true
				} else {
					ops.identityErr = identityErr
				}
				before := map[string]int{}
				for name, count := range ops.calls {
					before[name] = count
				}
				err := NewCapacityAdapterWithConfig(db, manager, config).Release(context.Background(), claim)
				for name, count := range ops.calls {
					if count != before[name] {
						t.Fatalf("resumed Release() submitted %s without a fresh identity check: before=%v after=%v err=%v", name, before, ops.calls, err)
					}
				}
				if ops.replacementTouch != 0 {
					t.Fatalf("%d mutations reached the replacement guest", ops.replacementTouch)
				}
				if !errors.Is(err, ErrCapacityReleaseUnsafe) {
					t.Fatalf("Release() error = %v, want ErrCapacityReleaseUnsafe", err)
				}
				progress, err := db.GetReleaseProgress(context.Background(), "task", "attempt")
				if err != nil {
					t.Fatal(err)
				}
				// The identity check is a read: nothing of the resumed step
				// was submitted, so the completed checkpoint is kept and no
				// UNKNOWN mutation is invented (AUDIT-ORCH finding 4).
				if progress.Step != tc.boundary || progress.State != store.ReleaseStateCompleted || tc.resumed == "" {
					t.Fatalf("durable progress = %s/%s, want the completed %s kept before %s", progress.Step, progress.State, tc.boundary, tc.resumed)
				}
			})
		}
	}
}

func TestCapacityAdapterResumedDestructiveStepProceedsWhenIdentityIsStillOwned(t *testing.T) {
	t.Parallel()
	ops, db, _, manager, config, claim := resumeAfterBoundary(t, store.ReleaseStepVerifyIdentity)
	checksBefore := ops.identityChecks
	if err := NewCapacityAdapterWithConfig(db, manager, config).Release(context.Background(), claim); err != nil {
		t.Fatalf("Release() error = %v", err)
	}
	if ops.identityChecks != checksBefore+1 {
		t.Fatalf("identity checks on resume = %d, want exactly one fresh check", ops.identityChecks-checksBefore)
	}
	if ops.calls["stop"] != 1 || ops.calls["destroy"] != 1 {
		t.Fatalf("calls = %v, want one STOP and one DESTROY", ops.calls)
	}
}
