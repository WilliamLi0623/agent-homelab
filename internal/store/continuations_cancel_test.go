package store

import (
	"context"
	"errors"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
)

func TestDeliverContinuationPersistsOutcomeAfterCallerCancel(t *testing.T) {
	for _, tc := range []struct {
		name      string
		senderErr error
		wantErr   error
		wantState string
	}{
		{name: "delivered", wantState: ContinuationDelivered},
		{name: "unknown", senderErr: context.Canceled, wantErr: ErrContinuationDeliveryUnknown, wantState: ContinuationUnknown},
		{name: "rejected", senderErr: ErrExecutionHandleNotFound, wantErr: ErrExecutionHandleNotFound, wantState: ContinuationRejected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database := newTestStore(t)
			task := domain.NewTask("task-continuation-cancel", "owner/repository", "main", "objective", "request-continuation-cancel")
			if _, _, err := database.CreateTask(context.Background(), task); err != nil {
				t.Fatalf("CreateTask() error = %v", err)
			}
			_, attempt, err := database.StartAttempt(context.Background(), task.ID, "openai-primary")
			if err != nil {
				t.Fatalf("StartAttempt() error = %v", err)
			}

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			sends := 0
			sender := func(context.Context, string, string) error {
				sends++
				cancel()
				return tc.senderErr
			}
			got, created, err := database.DeliverContinuation(ctx, task.ID, attempt.ID, "turn-1", "body", sender)
			if !created || !errors.Is(err, tc.wantErr) || got.State != tc.wantState {
				t.Fatalf("DeliverContinuation() = (%+v, %t, %v), want state %s and error %v", got, created, err, tc.wantState, tc.wantErr)
			}
			stored, err := database.GetContinuation(context.Background(), got.ID)
			if err != nil {
				t.Fatalf("GetContinuation() error = %v", err)
			}
			if stored.State != tc.wantState || stored.ErrorSummary != got.ErrorSummary {
				t.Fatalf("stored continuation = %+v, want state %s", stored, tc.wantState)
			}

			// A repeated request reads the settled record and never re-sends.
			repeat, created, err := database.DeliverContinuation(context.Background(), task.ID, attempt.ID, "turn-1", "body", sender)
			if err != nil || created || repeat.ID != got.ID || repeat.State != tc.wantState {
				t.Fatalf("repeated DeliverContinuation() = (%+v, %t, %v), want the settled record", repeat, created, err)
			}
			if sends != 1 {
				t.Fatalf("sender calls = %d, want 1", sends)
			}
		})
	}
}
