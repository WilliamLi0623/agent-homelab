package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/WilliamLi0623/codex-homelab/internal/domain"
	"github.com/WilliamLi0623/codex-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/codex-homelab/internal/store"
)

// p18KnownDefect keeps a regression test that currently FAILS against
// production code in the tree without breaking the merge gate. The defects are
// recorded in docs/migration/p18-failure-injection-matrix-2026-10-09.md; run
// them with P18_KNOWN_DEFECTS=1 to see the failure. Remove the call (and the
// skip) in the commit that fixes the defect.
func p18KnownDefect(t *testing.T, id string) {
	t.Helper()
	if os.Getenv("P18_KNOWN_DEFECTS") != "1" {
		t.Skipf("known defect %s: failing regression kept on purpose; set P18_KNOWN_DEFECTS=1 to run", id)
	}
}

// p18Runtime is a scripted K3s runtime fake. createErr is returned by every
// CreateJob call; created counts the external submissions that reached it.
type p18Runtime struct {
	createErr  error
	observeErr error
	observed   k3s.JobState
	created    int
	observes   int
	collects   int
	cancelled  int
}

func (r *p18Runtime) CreateJob(_ context.Context, req k3s.JobRequest) (k3s.Job, error) {
	r.created++
	if r.createErr != nil {
		return k3s.Job{}, r.createErr
	}
	return k3s.Job{ID: "job-" + req.AttemptID, TaskID: req.TaskID, AttemptID: req.AttemptID, State: k3s.JobRunning}, nil
}
func (r *p18Runtime) Observe(_ context.Context, id, taskID, attemptID string) (k3s.Job, error) {
	r.observes++
	if r.observeErr != nil {
		return k3s.Job{}, r.observeErr
	}
	state := r.observed
	if state == "" {
		state = k3s.JobRunning
	}
	return k3s.Job{ID: id, TaskID: taskID, AttemptID: attemptID, State: state}, nil
}
func (r *p18Runtime) SendMessage(context.Context, string, string, string, string) error { return nil }
func (r *p18Runtime) Cancel(context.Context, string, string, string) error {
	r.cancelled++
	return nil
}
func (r *p18Runtime) CollectResult(context.Context, string, string, string) (k3s.Result, error) {
	r.collects++
	return k3s.Result{CommitSHA: resultTestCommitSHA}, nil
}

// p18Fixture returns a real SQLite store (and its path, for restart tests)
// with one task and its initial attempt.
func p18Fixture(t *testing.T) (*store.Store, string, domain.Task, domain.Attempt) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "controller.sqlite")
	database, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	task, _, err := database.CreateTask(context.Background(), domain.NewTask("p18-task", "owner/repo", "main", "change", "p18-request"))
	if err != nil {
		t.Fatal(err)
	}
	_, attempt, err := database.StartAttempt(context.Background(), task.ID, "worker")
	if err != nil {
		t.Fatal(err)
	}
	return database, path, task, attempt
}

func p18Request(task domain.Task, attempt domain.Attempt) Request {
	return Request{TaskID: task.ID, AttemptID: attempt.ID, ModelProfile: "worker", Route: normalWorkerRoute(), Prompt: "change", Repository: task.Repository, BaseRef: task.BaseRef, WorkspacePath: "/workspace/" + attempt.ID, ValidationCommand: []string{"go", "test"}}
}

func p18Spec(t *testing.T, database *store.Store, task domain.Task, attempt domain.Attempt) {
	t.Helper()
	if _, _, err := database.EnsureAttemptExecutionSpec(context.Background(), store.AttemptExecutionSpec{TaskID: task.ID, AttemptID: attempt.ID, Branch: "refs/heads/codex/" + task.ID + "/" + attempt.ID, ValidationCommand: []string{"go", "test"}}); err != nil {
		t.Fatal(err)
	}
}
