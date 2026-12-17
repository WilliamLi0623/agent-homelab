package k3s

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func proxyCalls(calls []string, suffix string) int {
	n := 0
	for _, call := range calls {
		if strings.Contains(call, "/proxy/") && strings.HasSuffix(call, suffix) {
			n++
		}
	}
	return n
}

func TestOpenCoordinatorSendsInitialTurn(t *testing.T) {
	t.Parallel()
	f := newReviewControl(t)
	if _, err := f.executor.Observe(context.Background(), f.attempt); err != nil {
		t.Fatal(err)
	}
	in, err := f.db.GetExecutionInput(context.Background(), f.task, f.attempt)
	if err != nil || in.Revision != 1 || proxyCalls(f.calls, "/start") != 1 {
		t.Fatalf("open observation: revision=%d starts=%d err=%v", in.Revision, proxyCalls(f.calls, "/start"), err)
	}
}

func TestPausedCoordinatorWithholdsInitialTurnWithoutState(t *testing.T) {
	t.Parallel()
	f := newReviewControl(t)
	f.control.PauseIntake()
	if !f.control.IntakePaused() {
		t.Fatal("pause not reported")
	}
	for range 2 {
		if _, err := f.executor.Observe(context.Background(), f.attempt); !errors.Is(err, ErrIntakePaused) {
			t.Fatalf("paused observation error = %v, want ErrIntakePaused", err)
		}
	}
	for _, call := range f.calls {
		if strings.Contains(call, "/proxy/") {
			t.Fatalf("paused coordinator contacted the worker: %v", f.calls)
		}
	}
	in, err := f.db.GetExecutionInput(context.Background(), f.task, f.attempt)
	if err != nil || in.Revision != 0 || in.PodName != "" || in.Binding.PodUID != "" {
		t.Fatalf("paused observation recorded state: %+v %v", in, err)
	}
	if _, err := f.db.GetExecutionTurn(context.Background(), f.task, f.attempt, 1); err == nil {
		t.Fatal("paused observation recorded an initial turn intent")
	}
}

func TestPausedCoordinatorKeepsObservingStartedAttempt(t *testing.T) {
	t.Parallel()
	f := newReviewControl(t)
	ctx := context.Background()
	if _, err := f.executor.Observe(ctx, f.attempt); err != nil {
		t.Fatal(err)
	}
	f.control.PauseIntake()
	f.calls = nil
	job, err := f.executor.Observe(ctx, f.attempt)
	if err != nil || job.State == "" {
		t.Fatalf("started attempt observation while paused = %+v %v", job, err)
	}
	if proxyCalls(f.calls, "/start") != 0 || proxyCalls(f.calls, "/messages") != 0 {
		t.Fatalf("paused observation started a turn: %v", f.calls)
	}
	in, _ := f.db.GetExecutionInput(ctx, f.task, f.attempt)
	if in.Revision != 1 {
		t.Fatalf("revision changed while paused: %d", in.Revision)
	}
}

func TestPausedCoordinatorStillCancels(t *testing.T) {
	t.Parallel()
	c, db, m, platform := stopFixture(t)
	c.PauseIntake()
	ctx := context.Background()
	if err := c.ReconcileMaintenance(ctx, m); !errors.Is(err, ErrUnknownUnresolved) || platform.posts != 1 {
		t.Fatalf("paused stop submission: err=%v posts=%d", err, platform.posts)
	}
	if err := c.ReconcileMaintenance(ctx, m); err != nil || platform.reads != 1 || platform.posts != 1 {
		t.Fatalf("paused stop read-back: err=%v reads=%d posts=%d", err, platform.reads, platform.posts)
	}
	after, err := db.GetCancellation(ctx, m.ID)
	if err != nil || after.State == "REQUESTED" || after.State == "SUBMITTING" {
		t.Fatalf("cancellation did not advance while paused: %+v %v", after, err)
	}
}
