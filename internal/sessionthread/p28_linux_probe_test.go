package sessionthread

// P28-T2 residual Linux feasibility regressions: VerifyThread rejects a
// resumed thread whose model pin no longer matches, repeated observation
// of an UNKNOWN epoch binds exactly once without replaying thread/start,
// and Reconcile without a recorded intent is refused.

import (
	"context"
	"errors"
	"testing"
)

func TestP28VerifyThreadRejectsPinMismatch(t *testing.T) {
	service, database, guest := newTestService(t)
	ctx := context.Background()
	if _, err := service.StartThread(ctx, "session-a", "epoch-a"); err != nil {
		t.Fatal(err)
	}
	if len(guest.created) != 1 {
		t.Fatalf("created=%d; want the single bound thread", len(guest.created))
	}
	mismatched := guest.created[0]
	mismatched.Model = "model-b"
	guest.created[0] = mismatched
	if _, err := service.VerifyThread(ctx, "session-a", "epoch-a"); !errors.Is(err, ErrThreadUnknown) {
		t.Fatalf("VerifyThread() with mismatched pin = %v; want ErrThreadUnknown", err)
	}
	stored, err := database.GetSessionEpochThread(ctx, "session-a", "epoch-a")
	if err != nil || stored.State != "ACTIVE" || stored.ProviderThreadID != "thread-a" || stored.Pin != testPin {
		t.Fatalf("failed verify changed the binding: %+v %v", stored, err)
	}
}

func TestP28RepeatedReconcileBindsOnceWithoutReplay(t *testing.T) {
	service, _, guest := newTestService(t)
	ctx := context.Background()
	guest.startErr = errors.New("connection lost")
	first, err := service.StartThread(ctx, "session-a", "epoch-a")
	if err != nil || first.ThreadID != "thread-a" || first.State != "ACTIVE" {
		t.Fatalf("StartThread() after lost response = %+v, %v", first, err)
	}
	// The ambiguous start was resolved by observation; repeated
	// observation must return the bound thread without a second start.
	reconciled, err := service.Reconcile(ctx, "session-a", "epoch-a")
	if err != nil || reconciled.ThreadID != "thread-a" {
		t.Fatalf("Reconcile() = %+v, %v; want the bound thread", reconciled, err)
	}
	again, err := service.StartThread(ctx, "session-a", "epoch-a")
	if err != nil || again.ThreadID != "thread-a" {
		t.Fatalf("repeat StartThread() = %+v, %v; want the bound thread", again, err)
	}
	if guest.starts != 1 {
		t.Fatalf("thread/start sent %d times; observation must never replay the sender", guest.starts)
	}
}

func TestP28ReconcileWithoutIntentRefusesEpochState(t *testing.T) {
	service, database, _ := newTestService(t)
	ctx := context.Background()
	if _, err := service.Reconcile(ctx, "session-a", "epoch-a"); !errors.Is(err, ErrEpochState) {
		t.Fatalf("Reconcile() without intent = %v; want ErrEpochState", err)
	}
	stored, err := database.GetSessionEpochThread(ctx, "session-a", "epoch-a")
	if err != nil || !stored.IntentAt.IsZero() || stored.ProviderThreadID != "" {
		t.Fatalf("refused reconcile changed the epoch: %+v %v", stored, err)
	}
}
