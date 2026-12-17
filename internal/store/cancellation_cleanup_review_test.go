package store

import (
	"context"
	"errors"
	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
	"testing"
)

func TestReviewerCancellationFenceMustBlockFreshCleanupAcquire(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{ExecutionOperationCancel, ExecutionOperationRelease} {
		t.Run(kind, func(t *testing.T) {
			db, s := protocolFixture(t)
			ctx := context.Background()
			turn := startProtocol(t, db, s)
			if err := db.SettleExecutionTurn(ctx, successReceipt(turn)); err != nil {
				t.Fatal(err)
			}
			m, err := db.RequestTaskCancellation(ctx, s.TaskID, CancellationRequest{ExpectedAttemptID: s.AttemptID, IdempotencyKey: "review-cancel"})
			if err != nil {
				t.Fatal(err)
			}
			if m.State != "REQUESTED" || m.TerminalRecorded {
				t.Fatal("fixture is not waiting for proof")
			}
			if kind == ExecutionOperationCancel {
				if op, err := db.BeginExecutionOperation(ctx, "job-name", kind, "RUNNING"); err == nil {
					t.Fatalf("pending cancellation admitted fresh CANCEL operation %s", op)
				}
			} else {
				if a, err := db.BeginExecutionRelease(ctx, s.TaskID, s.AttemptID); err == nil && a.Held {
					t.Fatal("pending cancellation admitted fresh RELEASE")
				}
			}
		})
	}
}

func TestCleanupAcquireWinsBeforeNewCancellationWithoutChangingItsOwner(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{ExecutionOperationCancel, ExecutionOperationRelease} {
		t.Run(kind, func(t *testing.T) {
			db, s := protocolFixture(t)
			ctx := context.Background()
			turn := startProtocol(t, db, s)
			if err := db.SettleExecutionTurn(ctx, successReceipt(turn)); err != nil {
				t.Fatal(err)
			}
			before, err := db.GetExecutionInput(ctx, s.TaskID, s.AttemptID)
			if err != nil {
				t.Fatal(err)
			}
			var operation string
			if kind == ExecutionOperationCancel {
				operation, err = db.BeginExecutionOperation(ctx, "job-name", kind, "RUNNING")
			} else {
				admission, e := db.BeginExecutionRelease(ctx, s.TaskID, s.AttemptID)
				operation, err = admission.OperationID, e
			}
			if err != nil || operation == "" {
				t.Fatal("cleanup not admitted", err)
			}
			if _, err := db.RequestTaskCancellation(ctx, s.TaskID, CancellationRequest{ExpectedAttemptID: s.AttemptID, IdempotencyKey: "late-cancel"}); !errors.Is(err, ErrCancellationConflict) {
				t.Fatal("late cancellation did not lose", err)
			}
			if _, err := db.RequestExecutionCancellation(ctx, s.TaskID, s.AttemptID, before.Revision, "late-direct-cancel"); !errors.Is(err, ErrCancellationConflict) {
				t.Fatal("direct cancellation replaced cleanup owner", err)
			}
			after, err := db.GetExecutionInput(ctx, s.TaskID, s.AttemptID)
			if err != nil || after.Revision != before.Revision || after.CancelRequested || after.CancellationID != "" {
				t.Fatal("late loser changed fence", after, err)
			}
			if _, err := db.GetExecutionMaintenance(ctx, s.TaskID, s.AttemptID); !errors.Is(err, ErrExecutionProtocolNotFound) {
				t.Fatal("late loser wrote maintenance", err)
			}
			// Reopen the actual SQLite database to model the original cleanup ACK
			// being lost. The losing cancellation cannot replace that pending owner.
			var seq int
			var name, path string
			if err := db.db.QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &path); err != nil {
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			h, err := reopened.GetExecutionHandle(ctx, s.AttemptID)
			if err != nil || h.OperationID != operation || h.OperationKind != kind || !h.Unresolved() {
				t.Fatal("original lost-ACK owner changed", h, err)
			}
			if _, err := reopened.RequestTaskCancellation(ctx, s.TaskID, CancellationRequest{ExpectedAttemptID: s.AttemptID, IdempotencyKey: "late-cancel"}); !errors.Is(err, ErrCancellationConflict) {
				t.Fatal("restart created a second stop intent", err)
			}
		})
	}
}
func TestCancellationAndCleanupRaceAcrossIndependentStoresHasOneWinner(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{ExecutionOperationCancel, ExecutionOperationRelease} {
		t.Run(kind, func(t *testing.T) {
			db, s := protocolFixture(t)
			ctx := context.Background()
			turn := startProtocol(t, db, s)
			if err := db.SettleExecutionTurn(ctx, successReceipt(turn)); err != nil {
				t.Fatal(err)
			}
			var seq int
			var name, path string
			if err := db.db.QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &path); err != nil {
				t.Fatal(err)
			}
			other, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			begin := make(chan struct{})
			cancelResult := make(chan error, 1)
			cleanupResult := make(chan error, 1)
			go func() {
				<-begin
				_, e := db.RequestTaskCancellation(ctx, s.TaskID, CancellationRequest{ExpectedAttemptID: s.AttemptID, IdempotencyKey: "racing-cancel"})
				cancelResult <- e
			}()
			go func() {
				<-begin
				var e error
				if kind == ExecutionOperationCancel {
					_, e = other.BeginExecutionOperation(ctx, "job-name", kind, "RUNNING")
				} else {
					_, e = other.BeginExecutionRelease(ctx, s.TaskID, s.AttemptID)
				}
				cleanupResult <- e
			}()
			close(begin)
			cancelErr, cleanupErr := <-cancelResult, <-cleanupResult
			if (cancelErr == nil) == (cleanupErr == nil) {
				t.Fatalf("want exactly one winner: cancel=%v cleanup=%v", cancelErr, cleanupErr)
			}
			in, err := db.GetExecutionInput(ctx, s.TaskID, s.AttemptID)
			if err != nil {
				t.Fatal(err)
			}
			if in.CancelRequested != (cancelErr == nil) {
				t.Fatal("winner/fence mismatch")
			}
		})
	}
}
func TestSettledCancellationProofStillAllowsCleanupAcquire(t *testing.T) {
	t.Parallel()
	db, s := protocolFixture(t)
	ctx := context.Background()
	startProtocol(t, db, s)
	m, err := db.RequestTaskCancellation(ctx, s.TaskID, CancellationRequest{IdempotencyKey: "settled-cancel"})
	if err != nil {
		t.Fatal(err)
	}
	req, _, err := db.BeginMaintenanceStop(ctx, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	receipt := wp.StopReceipt{Version: wp.Version, Binding: req.Binding, OperationID: req.OperationID, PreviousRevision: req.PreviousRevision, Revision: req.Revision, State: wp.StopQuiescent}
	if err := db.RecordMaintenanceQuiescence(ctx, m.ID, receipt); err != nil {
		t.Fatal(err)
	}
	admission, err := db.BeginExecutionRelease(ctx, s.TaskID, s.AttemptID)
	if err != nil || !admission.Held {
		t.Fatal("settled proof blocked cleanup", err)
	}
	replay, err := db.RequestTaskCancellation(ctx, s.TaskID, CancellationRequest{IdempotencyKey: "settled-cancel"})
	if err != nil || replay.ID != m.ID {
		t.Fatal("existing cancellation replay stopped being read-only", err)
	}
}
