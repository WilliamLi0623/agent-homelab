package orchestrator

import (
	"context"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
)

// P18-D1 is resolved through the durable cancellation/maintenance path. A lost
// stop reply remains pending; only a bound quiescent receipt allows terminal
// cancellation and release, and late success cannot overwrite it.
func TestP18CancelDuringExecutionThenWorkerFinishesReleasesCapacity(t *testing.T) {
	t.Parallel()
	runQuiescentCancellationRecovery(t)
}

// P18 cell (b) cancel racing complete, safety half: whatever happens to
// capacity, a late completion must not move a cancelled task or its attempt
// into success. This half passes today and pins the guard.
func TestP18LateCompletionNeverPromotesCancelledTask(t *testing.T) {
	t.Parallel()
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
