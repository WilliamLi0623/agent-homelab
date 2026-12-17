package orchestrator

import (
	"context"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

type pausedObserver struct{ observes int }

func (*pausedObserver) CollectResult(context.Context, string) (k3s.Result, error) {
	return k3s.Result{}, nil
}
func (o *pausedObserver) Observe(context.Context, string) (k3s.Job, error) {
	o.observes++
	return k3s.Job{}, k3s.ErrIntakePaused
}

// A paused coordinator withholds an attempt's initial turn. The loop counts
// that as paused, not as an error or a failure, and settles nothing.
func TestObservationLoopCountsWithheldInitialTurnAsPaused(t *testing.T) {
	t.Parallel()
	database, task, attempt := resultConsumerFixture(t)
	if _, _, err := database.EnsureAttemptExecutionSpec(context.Background(), store.AttemptExecutionSpec{TaskID: task.ID, AttemptID: attempt.ID, Branch: "refs/heads/codex/task/attempt", ValidationCommand: []string{"go", "test"}}); err != nil {
		t.Fatal(err)
	}
	observer := &pausedObserver{}
	loop := NewObservationLoop(database, NewLegacyResultConsumer(database, observer, &releaseCapacity{}))
	for range 2 {
		report, err := loop.RunOnce(context.Background())
		if err != nil || report.Inspected != 1 || report.Paused != 1 || report.Failed != 0 || report.Unknown != 0 || len(report.Errors) != 0 {
			t.Fatalf("paused report = (%+v, %v)", report, err)
		}
	}
	got, err := database.GetAttempt(context.Background(), task.ID, attempt.ID)
	if err != nil || got.State != attempt.State || observer.observes != 2 {
		t.Fatalf("paused loop changed attempt: %+v (was %s) observes=%d %v", got, attempt.State, observer.observes, err)
	}
}
