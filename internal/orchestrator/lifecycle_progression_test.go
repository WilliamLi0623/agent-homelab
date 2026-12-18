package orchestrator

import (
	"context"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
)

type hookCollector struct {
	result   k3s.Result
	onCollect func()
}

func (h *hookCollector) CollectResult(context.Context, string) (k3s.Result, error) {
	if h.onCollect != nil {
		h.onCollect()
	}
	return h.result, nil
}

func TestResultConsumerRecordsValidatingAndPublishingBeforeSuccess(t *testing.T) {
	t.Parallel()
	database, task, attempt := resultConsumerFixture(t)
	ctx := context.Background()
	if err := database.AdvanceAttemptLifecycle(ctx, task.ID, attempt.ID, domain.TaskRunning, domain.AttemptRunning); err != nil {
		t.Fatal(err)
	}
	collector := &hookCollector{result: k3s.Result{CommitSHA: resultTestCommitSHA}}
	consumer := NewLegacyResultConsumer(database, collector, &releaseCapacity{})
	if _, err := consumer.Complete(ctx, CompletionInput{TaskID: task.ID, AttemptID: attempt.ID, Branch: "refs/heads/codex/task/attempt", ValidationCommand: []string{"go", "test"}}); err != nil {
		t.Fatalf("Complete() error = %v", err)
	}
	events, err := database.ListTaskEvents(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, ev := range events {
		seen[ev.Type] = true
	}
	for _, want := range []string{"task.VALIDATING", "task.PUBLISHING", "task.SUCCEEDED", "attempt.COMPLETED"} {
		if !seen[want] {
			t.Fatalf("missing expected lifecycle event %q in %+v", want, events)
		}
	}
}
