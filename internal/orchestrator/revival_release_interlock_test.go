package orchestrator

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/capacity"
	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
)

type revivalHoldingRelease struct {
	adapterReleaseOps
	entered, proceed chan struct{}
}

func (o *revivalHoldingRelease) Cordon(context.Context, capacity.Node) error {
	close(o.entered)
	<-o.proceed
	return nil
}

type revivalCancelRuntime struct{ calls atomic.Int32 }

func (r *revivalCancelRuntime) CreateJob(context.Context, k3s.JobRequest) (k3s.Job, error) {
	return k3s.Job{}, errors.New("unexpected creation")
}
func (r *revivalCancelRuntime) Observe(context.Context, string, string, string) (k3s.Job, error) {
	return k3s.Job{}, errors.New("unexpected observation")
}
func (r *revivalCancelRuntime) SendMessage(context.Context, string, string, string, string) error {
	return errors.New("unexpected message")
}
func (r *revivalCancelRuntime) CollectResult(context.Context, string, string, string) (k3s.Result, error) {
	return k3s.Result{}, errors.New("unexpected collection")
}
func (r *revivalCancelRuntime) Cancel(context.Context, string, string, string) error {
	r.calls.Add(1)
	return k3s.ErrUnknown
}
func TestRevivalReleaseAndCancelShareDurableAdmission(t *testing.T) {
	t.Parallel()
	db, task, attempt := resultConsumerFixture(t)
	ctx := context.Background()
	stored, err := db.GetCapacityClaim(ctx, task.ID, attempt.ID)
	if err != nil {
		t.Fatal(err)
	}
	node, err := capacity.DynamicHostname(stored.VMID, stored.Generation)
	if err != nil {
		t.Fatal(err)
	}
	claim := Claim{ID: stored.ID, TaskID: task.ID, AttemptID: attempt.ID, VMID: stored.VMID, Generation: stored.Generation, KubeNode: node}
	ops := &revivalHoldingRelease{entered: make(chan struct{}), proceed: make(chan struct{})}
	adapter := NewCapacityAdapterWithConfig(db, capacity.NewManager(&adapterRuntime{}, capacity.VMIDRange{Min: 3000, Max: 3899}), CapacityAdapterConfig{TemplateVMID: 3900, Priority: 1, ReleaseOperations: ops})
	done := make(chan error, 1)
	go func() { done <- adapter.Release(ctx, claim) }()
	select {
	case <-ops.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("release did not reach external effect")
	}
	runtime := &revivalCancelRuntime{}
	cancelErr := k3s.New(runtime, db).Cancel(ctx, "job-1")
	close(ops.proceed)
	releaseErr := <-done
	if !errors.Is(cancelErr, k3s.ErrUnknownUnresolved) || runtime.calls.Load() != 0 {
		t.Fatalf("release=%v cancel=%v cancel effects=%d; want admission refusal before effect", releaseErr, cancelErr, runtime.calls.Load())
	}
}
