package store

import (
	"context"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
)

func finalizePhaseFixture(t *testing.T, s *Store) (domain.Task, domain.Attempt) {
	t.Helper()
	task, _, err := s.CreateTask(context.Background(), domain.NewTask("phase-task", "example.invalid/repo", "main", "phases", "phase-key"))
	if err != nil {
		t.Fatal(err)
	}
	task, attempt, err := s.StartAttempt(context.Background(), task.ID, "worker")
	if err != nil {
		t.Fatal(err)
	}
	return task, attempt
}

// S02-10: finalization must advance only through the phases that follow the
// persisted state. Catch-up that restarts from the first phase asks the state
// machine for a backward transition (RUNNING -> STARTING) and fails closed on
// a legitimately progressed row.
func TestFinalizeAttemptSuccessAdvancesFromEveryIntermediateState(t *testing.T) {
	t.Parallel()
	attemptStates := []domain.AttemptState{domain.AttemptCreated, domain.AttemptStarting, domain.AttemptRunning}
	taskStates := []domain.TaskState{
		domain.TaskPlanned, domain.TaskWaitingForCapacity, domain.TaskQueued, domain.TaskDispatched,
		domain.TaskRunning, domain.TaskValidating, domain.TaskPublishing,
	}
	for _, attemptState := range attemptStates {
		for _, taskState := range taskStates {
			t.Run(string(attemptState)+"/"+string(taskState), func(t *testing.T) {
				ctx := context.Background()
				s := newTestStore(t)
				task, attempt := finalizePhaseFixture(t, s)
				if _, err := s.db.ExecContext(ctx, "UPDATE task_attempts SET state = ? WHERE id = ?", attemptState, attempt.ID); err != nil {
					t.Fatal(err)
				}
				if _, err := s.db.ExecContext(ctx, "UPDATE tasks SET state = ? WHERE id = ?", taskState, task.ID); err != nil {
					t.Fatal(err)
				}
				if err := s.FinalizeAttemptSuccess(ctx, task.ID, attempt.ID); err != nil {
					t.Fatalf("FinalizeAttemptSuccess() from attempt=%s task=%s: %v", attemptState, taskState, err)
				}
				gotTask, err := s.GetTask(ctx, task.ID)
				if err != nil {
					t.Fatal(err)
				}
				gotAttempt, err := s.GetAttempt(ctx, task.ID, attempt.ID)
				if err != nil {
					t.Fatal(err)
				}
				if gotTask.State != domain.TaskSucceeded || gotAttempt.State != domain.AttemptCompleted {
					t.Fatalf("states = task %s attempt %s", gotTask.State, gotAttempt.State)
				}
			})
		}
	}
}

// Phases already passed are not recorded again; only the remaining ones are.
func TestFinalizeAttemptSuccessRecordsOnlyRemainingPhases(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newTestStore(t)
	task, attempt := finalizePhaseFixture(t, s)
	if _, err := s.db.ExecContext(ctx, "UPDATE task_attempts SET state = 'RUNNING' WHERE id = ?", attempt.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE tasks SET state = 'VALIDATING' WHERE id = ?", task.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.FinalizeAttemptSuccess(ctx, task.ID, attempt.ID); err != nil {
		t.Fatal(err)
	}
	events, err := s.ListTaskEvents(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, event := range events {
		switch event.Type {
		case "attempt.STARTING", "attempt.RUNNING", "attempt.COMPLETED", "task.PLANNED", "task.RUNNING", "task.VALIDATING", "task.PUBLISHING", "task.SUCCEEDED":
			got = append(got, event.Type)
		}
	}
	want := []string{"attempt.COMPLETED", "task.PUBLISHING", "task.SUCCEEDED"}
	if len(got) != len(want) {
		t.Fatalf("lifecycle events = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("lifecycle events = %v, want %v", got, want)
		}
	}
}
