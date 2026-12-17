package orchestrator

import (
	"context"
	"github.com/WilliamLi0623/agent-homelab/internal/capacity"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
	"strings"
	"testing"
)

// Simulate cancellation committing immediately after a MayRelease read returned
// an allowed snapshot, before the adapter records its shared execution acquire.
type reviewerCancelAfterGateRead struct{ db *store.Store }

func (g reviewerCancelAfterGateRead) MayRelease(ctx context.Context, task, attempt string) error {
	_, err := g.db.RequestTaskCancellation(ctx, task, store.CancellationRequest{ExpectedAttemptID: attempt, IdempotencyKey: "reviewer-gate-race"})
	return err
}
func TestReviewerReleaseMustRecheckCancellationAtAcquire(t *testing.T) {
	t.Parallel()
	f := newMaintenanceFixture(t)
	ctx := context.Background()
	zero := 0
	r := wp.TurnReceipt{Version: wp.Version, Binding: f.turn.Request.Binding, OperationID: f.turn.Request.OperationID, Revision: f.turn.Request.Revision, State: wp.Succeeded, ThreadID: "thread", CommitSHA: strings.Repeat("a", 40), ValidationExitCode: &zero}
	if err := f.db.SettleExecutionTurn(ctx, r); err != nil {
		t.Fatal(err)
	}
	adapter, err := NewControlledCapacityAdapter(f.db, capacity.NewManager(&adapterRuntime{}, capacity.VMIDRange{Min: 3000, Max: 3899}), CapacityAdapterConfig{TemplateVMID: 3900, Priority: 1, ReleaseOperations: f.ops}, reviewerCancelAfterGateRead{f.db})
	if err != nil {
		t.Fatal(err)
	}
	claim, err := f.db.GetCapacityClaim(ctx, f.task, f.attempt)
	if err != nil {
		t.Fatal(err)
	}
	node, err := capacity.DynamicHostname(claim.VMID, claim.Generation)
	if err != nil {
		t.Fatal(err)
	}
	releaseErr := adapter.Release(ctx, Claim{ID: claim.ID, TaskID: f.task, AttemptID: f.attempt, VMID: claim.VMID, Generation: claim.Generation, KubeNode: node})
	m, err := f.db.GetExecutionMaintenance(ctx, f.task, f.attempt)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.ops.order) > 0 {
		t.Fatalf("release effects=%v releaseErr=%v while cancellation state=%s terminal=%v has no quiescence proof", f.ops.order, releaseErr, m.State, m.TerminalRecorded)
	}
}
