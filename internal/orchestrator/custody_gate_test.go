package orchestrator

import (
	"context"
	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
	"testing"
)

func TestR4CompletionRefusesSHAWithoutCustody(t *testing.T) {
	t.Parallel()
	database, task, attempt := resultConsumerFixture(t)
	releaser := &releaseCapacity{}
	consumer := NewResultConsumer(database, &resultCollector{result: k3s.Result{CommitSHA: resultTestCommitSHA}}, releaser)
	_, err := consumer.Complete(context.Background(), CompletionInput{TaskID: task.ID, AttemptID: attempt.ID, Branch: "refs/heads/task-1", ValidationCommand: []string{"go", "test"}})
	if err == nil || releaser.calls != 0 {
		t.Fatalf("SHA-only result authorized cleanup: err=%v releases=%d", err, releaser.calls)
	}
}
