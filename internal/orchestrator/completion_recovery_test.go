package orchestrator

import (
	"context"
	"github.com/WilliamLi0623/agent-homelab/internal/capacity"
	"testing"
)

func TestFreshReviewStoredCompletionMustFinalizeBeforeRelease(t *testing.T) {
	t.Parallel()
	db, _, executor, task, attempt, _ := storedCompletionFixture(t, func(int) int { return 500 }, func(n int) bool { return n > 0 })
	a := NewCapacityAdapterWithConfig(db, capacity.NewManager(&adapterRuntime{}, capacity.VMIDRange{Min: 3000, Max: 3899}), CapacityAdapterConfig{Priority: 1, TemplateVMID: 3900, ReleaseOperations: &adapterReleaseOps{}})
	_, _, err := NewLegacyResultConsumer(db, executor, a).ObserveAndCompleteStored(context.Background(), task, attempt)
	ts, te := db.GetTask(context.Background(), task)
	as, ae := db.GetAttempt(context.Background(), task, attempt)
	_, ce := db.GetCapacityClaim(context.Background(), task, attempt)
	if err != nil {
		t.Fatal(err)
	}
	if te != nil || ae != nil {
		t.Fatalf("read state: %v %v", te, ae)
	}
	if string(ts.State) != "SUCCEEDED" || string(as.State) != "COMPLETED" {
		t.Fatalf("recovery reports success and releases unfinalized task: task=%s attempt=%s claim=%v", ts.State, as.State, ce)
	}
}
func TestFreshReviewCompletionBeforeFirstReleaseRemainsInObservationQueue(t *testing.T) {
	t.Parallel()
	db, _, executor, task, attempt, _ := storedCompletionFixture(t, func(int) int { return 500 }, func(n int) bool { return n > 0 })
	ctx := context.Background()
	pending, err := db.ListPendingAttemptExecutionSpecs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	a := NewCapacityAdapterWithConfig(db, capacity.NewManager(&adapterRuntime{}, capacity.VMIDRange{Min: 3000, Max: 3899}), CapacityAdapterConfig{Priority: 1, TemplateVMID: 3900, ReleaseOperations: &adapterReleaseOps{}})
	report, err := NewObservationLoop(db, NewLegacyResultConsumer(db, executor, a)).RunOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, pe := db.GetReleaseProgress(ctx, task, attempt)
	h, he := db.GetExecutionHandle(ctx, attempt)
	if he != nil {
		t.Fatal(he)
	}
	if len(pending) != 1 || report.Inspected != 1 {
		t.Fatalf("incomplete durable completion disappeared before release intent: pending=%d inspected=%d progress=%v handle=%s/%s", len(pending), report.Inspected, pe, h.State, h.OperationKind)
	}
}
