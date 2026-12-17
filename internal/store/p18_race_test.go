package store

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
)

func p18OpenIndependent(t *testing.T, path string, n int) []*Store {
	t.Helper()
	stores := make([]*Store, n)
	for i := range stores {
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		stores[i] = s
	}
	return stores
}

// P18 cell (c) concurrent duplicate create: concurrent clients retry the same
// idempotency key against the one Store handle the Controller owns (a single
// process holds the database instance lock, cmd/controller
// TestControllerInstanceLockRefusesBeforeDatabaseOpen). Exactly one task is
// created, every caller sees it, and no caller fails.
//
// Observation, not a cell: independent Store handles on one file can return
// SQLITE_BUSY from this read-then-write transaction; that topology is excluded
// by the instance lock and is not asserted here.
func TestP18ConcurrentDuplicateCreateTaskYieldsOneTask(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "p18.sqlite")
	shared := p18OpenIndependent(t, path, 1)[0]
	stores := make([]*Store, 8)
	for i := range stores {
		stores[i] = shared
	}
	type outcome struct {
		task    domain.Task
		created bool
		err     error
	}
	results := make([]outcome, len(stores))
	var wg sync.WaitGroup
	for i, s := range stores {
		wg.Add(1)
		go func() {
			defer wg.Done()
			task, created, err := s.CreateTask(context.Background(), domain.NewTask(fmt.Sprintf("task-%d", i), "owner/repo", "main", "change", "same-key"))
			results[i] = outcome{task, created, err}
		}()
	}
	wg.Wait()
	createdCount := 0
	var winner string
	for i, r := range results {
		if r.err != nil {
			t.Fatalf("caller %d: CreateTask() = %v", i, r.err)
		}
		if r.created {
			createdCount++
		}
		if winner == "" {
			winner = r.task.ID
		}
		if r.task.ID != winner {
			t.Fatalf("caller %d saw task %q, others saw %q", i, r.task.ID, winner)
		}
	}
	tasks, err := stores[0].ListTasks(context.Background())
	if err != nil || createdCount != 1 || len(tasks) != 1 {
		t.Fatalf("created=%d tasks=%d err=%v; want exactly one task", createdCount, len(tasks), err)
	}
}

// p18AssertNoMixedOutcome fails unless the durable result is exactly one of
// (SUCCEEDED, COMPLETED) or (CANCELLED, not COMPLETED), with an event log that
// agrees: never both task.cancelled and task.SUCCEEDED.
func p18AssertNoMixedOutcome(t *testing.T, s *Store, taskID, attemptID, label string) {
	t.Helper()
	ctx := context.Background()
	gotTask, err := s.GetTask(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	gotAttempt, err := s.GetAttempt(ctx, taskID, attemptID)
	if err != nil {
		t.Fatal(err)
	}
	events, err := s.ListTaskEvents(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	sawCancelled, sawSucceeded := false, false
	for _, e := range events {
		sawCancelled = sawCancelled || e.Type == "task.cancelled"
		sawSucceeded = sawSucceeded || e.Type == "task."+string(domain.TaskSucceeded)
	}
	switch {
	case gotTask.State == domain.TaskSucceeded && gotAttempt.State == domain.AttemptCompleted && !sawCancelled && sawSucceeded:
	case gotTask.State == domain.TaskCancelled && gotAttempt.State != domain.AttemptCompleted && sawCancelled && !sawSucceeded:
	default:
		t.Fatalf("%s: mixed outcome task=%s attempt=%s cancelled-event=%v succeeded-event=%v", label, gotTask.State, gotAttempt.State, sawCancelled, sawSucceeded)
	}
}

func p18RaceFixture(t *testing.T, stores int) ([]*Store, string, string) {
	t.Helper()
	all := p18OpenIndependent(t, filepath.Join(t.TempDir(), "p18.sqlite"), stores)
	ctx := context.Background()
	task, _, err := all[0].CreateTask(ctx, domain.NewTask("race-task", "owner/repo", "main", "change", "race-key"))
	if err != nil {
		t.Fatal(err)
	}
	_, attempt, err := all[0].StartAttempt(ctx, task.ID, "worker")
	if err != nil {
		t.Fatal(err)
	}
	return all, task.ID, attempt.ID
}

// P18 cell (b) cancel racing complete, both serial orders. The concurrent test
// below cannot be relied on to hit each order, so each is pinned explicitly.
func TestP18CancelAndFinalizeInEitherOrderNeverProduceMixedOutcome(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("finalize then cancel", func(t *testing.T) {
		stores, taskID, attemptID := p18RaceFixture(t, 1)
		if err := stores[0].FinalizeAttemptSuccess(ctx, taskID, attemptID); err != nil {
			t.Fatal(err)
		}
		if _, err := stores[0].CancelTask(ctx, taskID); err == nil {
			t.Fatal("CancelTask succeeded after the task SUCCEEDED")
		}
		p18AssertNoMixedOutcome(t, stores[0], taskID, attemptID, "finalize then cancel")
	})
	t.Run("cancel then finalize", func(t *testing.T) {
		stores, taskID, attemptID := p18RaceFixture(t, 1)
		if _, err := stores[0].CancelTask(ctx, taskID); err != nil {
			t.Fatal(err)
		}
		if err := stores[0].FinalizeAttemptSuccess(ctx, taskID, attemptID); err == nil {
			t.Fatal("FinalizeAttemptSuccess succeeded after the task was cancelled")
		}
		p18AssertNoMixedOutcome(t, stores[0], taskID, attemptID, "cancel then finalize")
	})
}

// P18 cell (b) cancel racing complete, concurrent: CancelTask and
// FinalizeAttemptSuccess race on independent Store handles. Whichever commits
// first wins and the durable result is never a mix.
func TestP18CancelRacingFinalizeNeverProducesMixedOutcome(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for round := 0; round < 8; round++ {
		stores, taskID, attemptID := p18RaceFixture(t, 2)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); _, _ = stores[0].CancelTask(ctx, taskID) }()
		go func() { defer wg.Done(); _ = stores[1].FinalizeAttemptSuccess(ctx, taskID, attemptID) }()
		wg.Wait()
		p18AssertNoMixedOutcome(t, stores[0], taskID, attemptID, fmt.Sprintf("round %d", round))
	}
}
