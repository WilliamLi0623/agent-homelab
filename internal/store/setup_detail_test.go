package store

import (
	"context"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

// The detail is stored inside the canonical, trigger-immutable receipt_json
// of the failed turn: no schema change, and it survives store reopen.
func TestSetupFailureDetailIsDurableAndReadOnly(t *testing.T) {
	t.Parallel()
	db, s := protocolFixture(t)
	ctx := context.Background()
	turn := startProtocol(t, db, s)
	failed := workerprotocol.TurnReceipt{Version: 1, Binding: turn.Request.Binding, OperationID: turn.Request.OperationID, Revision: 1, State: workerprotocol.Failed, ErrorCode: "setup_failed", ErrorDetail: "source.budget/tool_unsupported:git"}
	if err := db.SettleExecutionTurn(ctx, failed); err != nil {
		t.Fatal(err)
	}
	if err := db.SettleExecutionTurn(ctx, failed); err != nil {
		t.Fatal("identical replay refused", err)
	}
	changed := failed
	changed.ErrorDetail = "source.fetch/git_exit:128"
	if err := db.SettleExecutionTurn(ctx, changed); err == nil {
		t.Fatal("terminal detail rewritten")
	}
	if _, err := db.db.ExecContext(ctx, `UPDATE execution_turns SET receipt_json=replace(receipt_json,'tool_unsupported:git','internal') WHERE attempt_id=?`, s.AttemptID); err == nil {
		t.Fatal("trigger allowed a terminal receipt rewrite")
	}
	failures, err := db.ListAttemptTurnFailures(ctx, s.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if got := failures[s.AttemptID]; got != (AttemptTurnFailure{Revision: 1, Code: "setup_failed", Detail: "source.budget/tool_unsupported:git"}) {
		t.Fatalf("failure = %+v", got)
	}
	var path string
	if err := db.db.QueryRowContext(ctx, `SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&path); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	again, err := reopened.ListAttemptTurnFailures(ctx, s.TaskID)
	if err != nil || again[s.AttemptID] != failures[s.AttemptID] {
		t.Fatal("detail not durable across reopen", err)
	}
	if _, err := db.ListAttemptTurnFailures(ctx, "no-such-task"); err != ErrTaskNotFound {
		t.Fatal("unknown task not reported", err)
	}
}

// A receipt written by an older worker (no detail) is listed with its code only.
func TestOldWorkerFailureListsWithoutDetail(t *testing.T) {
	t.Parallel()
	db, s := protocolFixture(t)
	ctx := context.Background()
	turn := startProtocol(t, db, s)
	if err := db.SettleExecutionTurn(ctx, workerprotocol.TurnReceipt{Version: 1, Binding: turn.Request.Binding, OperationID: turn.Request.OperationID, Revision: 1, State: workerprotocol.Failed, ErrorCode: "setup_failed"}); err != nil {
		t.Fatal(err)
	}
	failures, err := db.ListAttemptTurnFailures(ctx, s.TaskID)
	if err != nil || failures[s.AttemptID] != (AttemptTurnFailure{Revision: 1, Code: "setup_failed"}) {
		t.Fatalf("failures = %+v %v", failures, err)
	}
}

func TestSuccessfulTurnListsNoFailure(t *testing.T) {
	t.Parallel()
	db, s := protocolFixture(t)
	ctx := context.Background()
	if err := db.SettleExecutionTurn(ctx, successReceipt(startProtocol(t, db, s))); err != nil {
		t.Fatal(err)
	}
	failures, err := db.ListAttemptTurnFailures(ctx, s.TaskID)
	if err != nil || len(failures) != 0 {
		t.Fatalf("failures = %+v %v", failures, err)
	}
}
