package orchestrator

import (
	"context"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
)

// P18 cell (b) cancel racing complete: the task is cancelled while the worker
// is running; the worker then finishes. A cancelled task must never be
// promoted to SUCCEEDED, and the capacity claim must not be left claimed.
//
// KNOWN DEFECT P18-D1: ResultConsumer.Complete records the completion, then
// FinalizeAttemptSuccess is rejected for the CANCELLED task, which returns
// before capacity.Release. The attempt then drops out of
// ListPendingAttemptExecutionSpecs (durable completion, no release_progress
// row), so no later pass releases the claim.
func TestP18CancelDuringExecutionThenWorkerFinishesReleasesCapacity(t *testing.T) {
	p18KnownDefect(t, "P18-D1")
	database, task, attempt := resultConsumerFixture(t)
	ctx := context.Background()
	p18Spec(t, database, task, attempt)
	if _, err := database.CancelTask(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	releaser := &releaseCapacity{}
	results := observingResults{result: k3s.Result{CommitSHA: resultTestCommitSHA}, job: k3s.Job{AttemptID: attempt.ID, State: k3s.JobRunning}}
	loop := NewObservationLoop(database, NewLegacyResultConsumer(database, results, releaser))
	for pass := 0; pass < 3; pass++ {
		if _, err := loop.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	got, err := database.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != domain.TaskCancelled {
		t.Fatalf("task state = %s, want CANCELLED (never promoted by a late completion)", got.State)
	}
	if releaser.calls == 0 {
		t.Fatal("capacity never released after the cancelled task's worker finished")
	}
}

// P18 cell (b) cancel racing complete, safety half: whatever happens to
// capacity, a late completion must not move a cancelled task or its attempt
// into success. This half passes today and pins the guard.
func TestP18LateCompletionNeverPromotesCancelledTask(t *testing.T) {
	database, task, attempt := resultConsumerFixture(t)
	ctx := context.Background()
	p18Spec(t, database, task, attempt)
	if _, err := database.CancelTask(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	results := observingResults{result: k3s.Result{CommitSHA: resultTestCommitSHA}, job: k3s.Job{AttemptID: attempt.ID, State: k3s.JobSucceeded}}
	loop := NewObservationLoop(database, NewLegacyResultConsumer(database, results, &releaseCapacity{}))
	if _, err := loop.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	gotTask, err := database.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	gotAttempt, err := database.GetAttempt(ctx, task.ID, attempt.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotTask.State != domain.TaskCancelled || gotAttempt.State == domain.AttemptCompleted {
		t.Fatalf("task=%s attempt=%s; a cancelled task must not be promoted by a late completion", gotTask.State, gotAttempt.State)
	}
}
