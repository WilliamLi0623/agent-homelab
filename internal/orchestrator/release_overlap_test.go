package orchestrator

import (
	"context"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/capacity"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// overlapOps counts every submitted step and can hold one step in flight.
type overlapOps struct {
	mu      sync.Mutex
	calls   map[string]int
	holdOn  string
	entered chan struct{}
	release chan struct{}
}

func (o *overlapOps) count(step string) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.calls[step]
}

func (o *overlapOps) submit(step string) error {
	o.mu.Lock()
	if o.calls == nil {
		o.calls = map[string]int{}
	}
	o.calls[step]++
	hold := o.holdOn == step
	o.mu.Unlock()
	if hold {
		o.entered <- struct{}{}
		<-o.release
	}
	return nil
}

func (o *overlapOps) Cordon(context.Context, capacity.Node) error     { return o.submit("cordon") }
func (o *overlapOps) Drain(context.Context, capacity.Node) error      { return o.submit("drain") }
func (o *overlapOps) RemoveNode(context.Context, capacity.Node) error { return o.submit("remove-node") }
func (o *overlapOps) VerifyNodeRemoved(context.Context, capacity.Node) error {
	return o.submit("verify-node-removed")
}
func (o *overlapOps) VerifyIdentity(context.Context, capacity.Node) error {
	return o.submit("verify-identity")
}
func (o *overlapOps) Stop(context.Context, capacity.Node) error { return o.submit("stop") }
func (o *overlapOps) VerifyStopped(context.Context, capacity.Node) error {
	return o.submit("verify-stopped")
}
func (o *overlapOps) Destroy(context.Context, capacity.Node) error { return o.submit("destroy") }

// overlapFixture claims a worker and parks its release progress at the
// COMPLETED checkpoint of the step before the one under test.
func overlapFixture(t *testing.T, completed string, ops *overlapOps) (*store.Store, *capacity.Manager, CapacityAdapterConfig, Claim) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "overlap.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	manager := capacity.NewManager(&adapterRuntime{}, capacity.VMIDRange{Min: 3000, Max: 3899})
	config := CapacityAdapterConfig{TemplateVMID: 3900, Priority: 1, ReleaseOperations: ops}
	claim, err := NewCapacityAdapterWithConfig(db, manager, config).Create(context.Background(), ClaimRequest{TaskID: "task", AttemptID: "attempt"})
	if err != nil {
		t.Fatal(err)
	}
	if completed == "" {
		return db, manager, config, claim
	}
	if _, _, err := db.EnsureReleaseProgress(context.Background(), store.ReleaseProgressRequest{TaskID: "task", AttemptID: "attempt", VMID: claim.VMID, Generation: claim.Generation, KubeNode: claim.KubeNode}); err != nil {
		t.Fatal(err)
	}
	if err := db.UpdateReleaseProgress(context.Background(), "task", "attempt", completed, store.ReleaseStateCompleted, ""); err != nil {
		t.Fatal(err)
	}
	return db, manager, config, claim
}

// TestOverlappingReleaseSubmitsEachMutatingStepOnce makes two Release calls
// decide from the same durable occurrence before either records an intent,
// then lets the second one record its intent only while the first is inside
// the external operation. The second caller must not be admitted to the same
// step.
func TestOverlappingReleaseSubmitsEachMutatingStepOnce(t *testing.T) {
	t.Parallel()
	cases := []struct {
		step      string
		completed string
	}{
		{"cordon", ""},
		{"drain", store.ReleaseStepCordon},
		{"remove-node", store.ReleaseStepDrain},
		{"stop", store.ReleaseStepVerifyIdentity},
		{"destroy", store.ReleaseStepVerifyStopped},
	}
	for _, tc := range cases {
		t.Run(tc.step, func(t *testing.T) {
			ops := &overlapOps{holdOn: tc.step, entered: make(chan struct{}, 2), release: make(chan struct{})}
			db, manager, config, claim := overlapFixture(t, tc.completed, ops)
			// Both callers decide from the same occurrence; one then proceeds
			// into its intent and submission while the other waits, and is
			// released only once the owner is inside the external operation.
			var arrived sync.WaitGroup
			arrived.Add(2)
			var passed atomic.Int32
			proceed := make(chan struct{})
			barrier := func() {
				arrived.Done()
				arrived.Wait()
				if passed.Add(1) > 1 {
					<-proceed
				}
			}
			errs := make(chan error, 2)
			for i := 0; i < 2; i++ {
				adapter := NewCapacityAdapterWithConfig(db, manager, config)
				adapter.beforeReleaseIntent = barrier
				go func() { errs <- adapter.Release(context.Background(), claim) }()
			}
			wait := func(what string) {
				t.Helper()
				select {
				case <-ops.entered:
				case <-time.After(10 * time.Second):
					t.Fatalf("%s never reached %s", what, tc.step)
				}
			}
			wait("the owner")
			close(proceed)
			var results []error
			// The second caller either fails on its intent, or is admitted to
			// the same step and submits it as well.
			select {
			case err := <-errs:
				results = append(results, err)
			case <-ops.entered:
			case <-time.After(5 * time.Second):
				t.Fatal("the second caller neither failed nor submitted")
			}
			close(ops.release)
			for len(results) < 2 {
				select {
				case err := <-errs:
					results = append(results, err)
				case <-time.After(10 * time.Second):
					t.Fatal("overlapping Release calls did not finish")
				}
			}
			if got := ops.count(tc.step); got != 1 {
				t.Fatalf("%s submissions = %d from two overlapping Release calls, want exactly one owner", tc.step, got)
			}
			successes := 0
			for _, err := range results {
				if err == nil {
					successes++
				}
			}
			if successes != 1 {
				t.Fatalf("successful Release calls = %d, want exactly the owner (%v)", successes, results)
			}
		})
	}
}

// TestReleaseDoesNotMarkALiveInFlightStepUnknown starts a second Release
// while the first is still inside its STOP. The second caller must not turn
// the owner's healthy in-flight step into UNKNOWN.
func TestReleaseDoesNotMarkALiveInFlightStepUnknown(t *testing.T) {
	t.Parallel()
	ops := &overlapOps{holdOn: "stop", entered: make(chan struct{}, 1), release: make(chan struct{})}
	db, manager, config, claim := overlapFixture(t, store.ReleaseStepVerifyIdentity, ops)
	owner := NewCapacityAdapterWithConfig(db, manager, config)
	var ownerErr atomic.Value
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := owner.Release(context.Background(), claim); err != nil {
			ownerErr.Store(err)
		}
	}()
	select {
	case <-ops.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("owner never reached STOP")
	}
	// Same adapter, as in the Controller: the HTTP completion path and the
	// observation loop share one adapter instance.
	if err := owner.Release(context.Background(), claim); err == nil {
		t.Fatal("a second Release() during the in-flight STOP succeeded")
	}
	progress, err := db.GetReleaseProgress(context.Background(), "task", "attempt")
	if err != nil {
		t.Fatal(err)
	}
	if progress.Step != store.ReleaseStepStop || progress.State != store.ReleaseStateRunning {
		t.Fatalf("progress after the second caller = %s/%s, want the owner's STOP/RUNNING untouched", progress.Step, progress.State)
	}
	close(ops.release)
	<-done
	if err, _ := ownerErr.Load().(error); err != nil {
		t.Fatalf("owner Release() = %v, want success", err)
	}
	if got := ops.count("stop"); got != 1 {
		t.Fatalf("STOP submissions = %d, want 1", got)
	}
}
