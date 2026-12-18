package store

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
)

func TestAdvanceAttemptLifecycleStepsForwardAndCompletesCleanly(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	ctx := context.Background()

	created := domain.NewTask("live-prog-task", "owner/repo", "main", "update", "live-prog-key")
	if _, _, err := s.CreateTask(ctx, created); err != nil {
		t.Fatal(err)
	}
	_, attempt, err := s.StartAttempt(ctx, created.ID, "worker")
	if err != nil {
		t.Fatal(err)
	}

	steps := []struct {
		task    domain.TaskState
		attempt domain.AttemptState
	}{
		{domain.TaskWaitingForCapacity, ""},
		{domain.TaskQueued, ""},
		{domain.TaskDispatched, domain.AttemptStarting},
		{domain.TaskRunning, domain.AttemptRunning},
		{domain.TaskValidating, ""},
		{domain.TaskPublishing, ""},
	}
	for _, step := range steps {
		if err := s.AdvanceAttemptLifecycle(ctx, created.ID, attempt.ID, step.task, step.attempt); err != nil {
			t.Fatalf("AdvanceAttemptLifecycle(%s, %s) error = %v", step.task, step.attempt, err)
		}
		gotTask, err := s.GetTask(ctx, created.ID)
		if err != nil {
			t.Fatal(err)
		}
		if gotTask.State != step.task {
			t.Fatalf("task state = %s, want %s", gotTask.State, step.task)
		}
		gotAttempt, err := s.GetAttempt(ctx, created.ID, attempt.ID)
		if err != nil {
			t.Fatal(err)
		}
		wantAttempt := step.attempt
		if wantAttempt == "" {
			if step.task == domain.TaskWaitingForCapacity || step.task == domain.TaskQueued {
				wantAttempt = domain.AttemptCreated
			} else {
				wantAttempt = domain.AttemptRunning
			}
		}
		if gotAttempt.State != wantAttempt {
			t.Fatalf("attempt state = %s, want %s", gotAttempt.State, wantAttempt)
		}
	}

	// Idempotent and non-regressive when called with an earlier phase.
	if err := s.AdvanceAttemptLifecycle(ctx, created.ID, attempt.ID, domain.TaskDispatched, domain.AttemptStarting); err != nil {
		t.Fatalf("idempotent regress check error = %v", err)
	}
	gotTask, _ := s.GetTask(ctx, created.ID)
	gotAttempt, _ := s.GetAttempt(ctx, created.ID, attempt.ID)
	if gotTask.State != domain.TaskPublishing || gotAttempt.State != domain.AttemptRunning {
		t.Fatalf("regressed states: task=%s attempt=%s", gotTask.State, gotAttempt.State)
	}

	if err := s.FinalizeAttemptSuccess(ctx, created.ID, attempt.ID); err != nil {
		t.Fatalf("FinalizeAttemptSuccess() error = %v", err)
	}
	events, err := s.ListTaskEvents(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	var gotTypes []string
	for _, ev := range events {
		gotTypes = append(gotTypes, ev.Type)
	}
	wantTypes := []string{
		"task.received",
		"attempt.created",
		"task.WAITING_FOR_CAPACITY",
		"task.QUEUED",
		"task.DISPATCHED",
		"attempt.STARTING",
		"task.RUNNING",
		"attempt.RUNNING",
		"task.VALIDATING",
		"task.PUBLISHING",
		"attempt.COMPLETED",
		"task.SUCCEEDED",
	}
	if !reflect.DeepEqual(gotTypes, wantTypes) {
		t.Fatalf("event types = %v, want %v", gotTypes, wantTypes)
	}
}

func TestAdvanceAttemptLifecyclePreservesTerminalAndUnknown(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	ctx := context.Background()

	task := failedTask(t, s, "term-pres")
	insertAttempt(t, s, "unknown-att", task.ID, 1, domain.AttemptUnknown)
	if err := s.AdvanceAttemptLifecycle(ctx, task.ID, "unknown-att", domain.TaskRunning, domain.AttemptRunning); err != nil {
		t.Fatalf("AdvanceAttemptLifecycle on terminal/UNKNOWN error = %v", err)
	}
	gotTask, _ := s.GetTask(ctx, task.ID)
	gotAttempt, _ := s.GetAttempt(ctx, task.ID, "unknown-att")
	if gotTask.State != domain.TaskFailed || gotAttempt.State != domain.AttemptUnknown {
		t.Fatalf("overwrote terminal/UNKNOWN: task=%s attempt=%s", gotTask.State, gotAttempt.State)
	}

	if err := s.AdvanceTaskState(ctx, task.ID, domain.TaskSucceeded); !errors.Is(err, ErrInvalidLifecycleTarget) {
		t.Fatalf("expected ErrInvalidLifecycleTarget for TaskSucceeded, got %v", err)
	}

	// Non-terminal task paired with an UNKNOWN or cancelled/released attempt must not advance task either.
	activeTask := domain.NewTask("nonterm-task-unknown-att", "owner/repo", "main", "update", "nonterm-unknown-key")
	if _, _, err := s.CreateTask(ctx, activeTask); err != nil {
		t.Fatal(err)
	}
	_, _, err := s.StartAttempt(ctx, activeTask.ID, "worker")
	if err != nil {
		t.Fatal(err)
	}
	insertAttempt(t, s, "unknown-att-2", activeTask.ID, 2, domain.AttemptUnknown)
	if err := s.AdvanceAttemptLifecycle(ctx, activeTask.ID, "unknown-att-2", domain.TaskRunning, domain.AttemptRunning); err != nil {
		t.Fatalf("AdvanceAttemptLifecycle with UNKNOWN attempt error = %v", err)
	}
	gotActive, _ := s.GetTask(ctx, activeTask.ID)
	if gotActive.State != domain.TaskPlanned {
		t.Fatalf("task state advanced despite UNKNOWN attempt: got %s, want PLANNED", gotActive.State)
	}
}
