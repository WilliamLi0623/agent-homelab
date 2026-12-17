package store

import (
	"context"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
)

const completionTestCommitSHA = "0123456789abcdef0123456789abcdef01234567"

func completionRecoveryFixture(t *testing.T) (*Store, domain.Task, domain.Attempt) {
	t.Helper()
	s := openCapacityTestStore(t)
	ctx := context.Background()
	task, _, err := s.CreateTask(ctx, domain.NewTask("completion-task", "owner/repo", "main", "objective", "completion-recovery-request"))
	if err != nil {
		t.Fatal(err)
	}
	_, attempt, err := s.StartAttempt(ctx, task.ID, "openai-primary")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.EnsureAttemptExecutionSpec(ctx, AttemptExecutionSpec{TaskID: task.ID, AttemptID: attempt.ID, Branch: "refs/heads/codex/task/completion", ValidationCommand: []string{"true"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordAttemptCompletion(ctx, CompletionRecord{ID: "completion-" + attempt.ID, TaskID: task.ID, AttemptID: attempt.ID, Branch: "refs/heads/codex/task/completion", Command: "true", ValidationState: "PASSED", CommitSHA: completionTestCommitSHA}); err != nil {
		t.Fatal(err)
	}
	return s, task, attempt
}

func pendingAttemptIDs(t *testing.T, s *Store) []string {
	t.Helper()
	specs, err := s.ListPendingAttemptExecutionSpecs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(specs))
	for _, spec := range specs {
		ids = append(ids, spec.AttemptID)
	}
	return ids
}

// S02-04: a durable completion stays selectable for automatic recovery until
// both finalization and capacity release are demonstrably finished. A crash
// before the first release-progress row, or before finalization, must not drop
// the attempt from the observation queue.
func TestDurableCompletionStaysPendingUntilFinalizationAndReleaseFinish(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, task, attempt := completionRecoveryFixture(t)

	// Crash window 1: completion recorded; task/attempt unfinished; no release row.
	if got := pendingAttemptIDs(t, s); len(got) != 1 || got[0] != attempt.ID {
		t.Fatalf("pending after completion before finalization = %v, want [%s]", got, attempt.ID)
	}

	// Crash window 2: finalization committed, release-progress row not yet created.
	if err := s.FinalizeAttemptSuccess(ctx, task.ID, attempt.ID); err != nil {
		t.Fatal(err)
	}
	if got := pendingAttemptIDs(t, s); len(got) != 1 || got[0] != attempt.ID {
		t.Fatalf("pending after finalization before release progress = %v, want [%s]", got, attempt.ID)
	}

	// Release started but unfinished.
	if _, _, err := s.EnsureReleaseProgress(ctx, ReleaseProgressRequest{TaskID: task.ID, AttemptID: attempt.ID, VMID: 3010, Generation: "gen", KubeNode: "node"}); err != nil {
		t.Fatal(err)
	}
	if got := pendingAttemptIDs(t, s); len(got) != 1 {
		t.Fatalf("pending with unfinished release = %v, want 1", got)
	}

	// Release finished.
	if err := s.UpdateReleaseProgress(ctx, task.ID, attempt.ID, ReleaseStepDone, ReleaseStateCompleted, ""); err != nil {
		t.Fatal(err)
	}
	if got := pendingAttemptIDs(t, s); len(got) != 0 {
		t.Fatalf("pending after finalization and release = %v, want none", got)
	}
}

// A release that finished while finalization did not (state written by an
// earlier recovery that skipped finalization) must still be selectable.
func TestDurableCompletionWithFinishedReleaseButUnfinalizedStaysPending(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, task, attempt := completionRecoveryFixture(t)
	if _, _, err := s.EnsureReleaseProgress(ctx, ReleaseProgressRequest{TaskID: task.ID, AttemptID: attempt.ID, VMID: 3010, Generation: "gen", KubeNode: "node"}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateReleaseProgress(ctx, task.ID, attempt.ID, ReleaseStepDone, ReleaseStateCompleted, ""); err != nil {
		t.Fatal(err)
	}
	if got := pendingAttemptIDs(t, s); len(got) != 1 || got[0] != attempt.ID {
		t.Fatalf("pending with finished release but unfinalized states = %v, want [%s]", got, attempt.ID)
	}
}

// A failed or cancelled attempt is never selected on account of a completion row.
func TestDurableCompletionOfFailedAttemptIsNotPending(t *testing.T) {
	t.Parallel()
	s, _, attempt := completionRecoveryFixture(t)
	if _, err := s.db.Exec("UPDATE task_attempts SET state = ? WHERE id = ?", domain.AttemptCancelled, attempt.ID); err != nil {
		t.Fatal(err)
	}
	if got := pendingAttemptIDs(t, s); len(got) != 0 {
		t.Fatalf("pending for cancelled attempt = %v, want none", got)
	}
}

func TestReviewCompletedReleaseWithRemainingClaimStaysPending(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, task, attempt := completionRecoveryFixture(t)
	if _, _, err := s.ClaimCapacity(ctx, CapacityClaimRequest{TaskID: task.ID, AttemptID: attempt.ID, Generation: "gen", Priority: 1}); err != nil {
		t.Fatal(err)
	}
	claim, err := s.GetCapacityClaim(ctx, task.ID, attempt.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.FinalizeAttemptSuccess(ctx, task.ID, attempt.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.EnsureReleaseProgress(ctx, ReleaseProgressRequest{TaskID: task.ID, AttemptID: attempt.ID, VMID: claim.VMID, Generation: claim.Generation, KubeNode: "node"}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateReleaseProgress(ctx, task.ID, attempt.ID, ReleaseStepDone, ReleaseStateCompleted, ""); err != nil {
		t.Fatal(err)
	}
	if got := pendingAttemptIDs(t, s); len(got) != 1 || got[0] != attempt.ID {
		t.Fatalf("pending with DONE release but remaining claim = %v, want [%s]", got, attempt.ID)
	}
	if err := s.DeleteCapacityClaimIfState(ctx, task.ID, attempt.ID, claim.VMID, CapacityClaimed); err != nil {
		t.Fatal(err)
	}
	if got := pendingAttemptIDs(t, s); len(got) != 0 {
		t.Fatalf("pending after claim cleanup = %v, want none", got)
	}
}
