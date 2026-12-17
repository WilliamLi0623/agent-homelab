package store

import (
	"context"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

// An attempt whose sealed result custody reported invalid gets a durable
// terminal failure with the fixed reason result_invalid, through the same
// maintenance (stop, then capacity release) as a failed turn. It is
// idempotent, requires a settled seal without recorded custody, and leaves the
// task FAILED so that an explicit retry creates a new attempt.
func TestQueueInvalidResultRecordsTerminalFailure(t *testing.T) {
	t.Parallel()
	db, s := protocolFixture(t)
	ctx := context.Background()
	if _, err := db.QueueInvalidResult(ctx, s.TaskID, s.AttemptID); err == nil {
		t.Fatal("unpinned attempt failed as result_invalid")
	}
	turn := startProtocol(t, db, s)
	if err := db.SettleExecutionTurn(ctx, successReceipt(turn)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.QueueInvalidResult(ctx, s.TaskID, s.AttemptID); err == nil {
		t.Fatal("unsealed attempt failed as result_invalid")
	}
	seal, _, err := db.BeginExecutionSeal(ctx, s.TaskID, s.AttemptID, 1)
	if err != nil {
		t.Fatal(err)
	}
	r := workerprotocol.SealedResult{Version: 1, Binding: seal.Binding, Revision: 1, TurnID: seal.TurnID, SealID: seal.OperationID, State: workerprotocol.Succeeded, ValidationExitCode: 0, ValidationSHA256: s.ValidationDigest(), Artifact: workerprotocol.Artifact{Base: s.BaseCommit, Result: strings.Repeat("d", 40), ObjectFormat: "sha1", Ref: s.Branch, SHA256: strings.Repeat("f", 64), Size: 100}}
	if err = db.SettleExecutionSeal(ctx, r); err != nil {
		t.Fatal(err)
	}
	m, err := db.QueueInvalidResult(ctx, s.TaskID, s.AttemptID)
	if err != nil || m.Outcome != "EXECUTION_FAILED" || m.RequestKey != "result_invalid-"+r.SealID || m.State != "REQUESTED" || !m.TerminalRecorded {
		t.Fatal(m, err)
	}
	again, err := db.QueueInvalidResult(ctx, s.TaskID, s.AttemptID)
	if err != nil || again.ID != m.ID {
		t.Fatal("not idempotent", err)
	}
	var reasons int
	if err := db.db.QueryRow(`SELECT count(*) FROM task_events WHERE attempt_id=? AND event_type='attempt.result_invalid' AND payload_json LIKE '%"reason":"result_invalid"%'`, s.AttemptID).Scan(&reasons); err != nil || reasons != 1 {
		t.Fatal("fixed reason not recorded once", reasons, err)
	}
	task, err := db.GetTask(ctx, s.TaskID)
	if err != nil || string(task.State) != "FAILED" {
		t.Fatal(task, err)
	}
	attempt, err := db.GetAttempt(ctx, s.TaskID, s.AttemptID)
	if err != nil || string(attempt.State) != "EXECUTION_FAILED" {
		t.Fatal(attempt, err)
	}
	pending, err := db.ListPendingExecutionMaintenance(ctx)
	if err != nil || len(pending) != 1 || pending[0].ID != m.ID {
		t.Fatal("cleanup not queued", err)
	}
	if specs, err := db.ListPendingAttemptExecutionSpecs(ctx); err != nil || len(specs) != 0 {
		t.Fatal("failed attempt still observed", specs, err)
	}
	if _, err := db.QueueFailedTurn(ctx, s.TaskID, s.AttemptID); err != nil {
		t.Fatal("existing terminal maintenance not reused", err)
	}
	_, next, err := db.RetryTask(ctx, s.TaskID)
	if err != nil || next.ID == s.AttemptID {
		t.Fatal("retry did not create a fresh attempt", err)
	}
}
