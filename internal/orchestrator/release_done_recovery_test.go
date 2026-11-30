package orchestrator

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/capacity"
	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// A completed attempt whose release committed DONE, but whose process stopped
// before the RELEASE admission was settled and the claim deleted, stays in the
// observation queue. Recovery settles both from the completed-release record
// alone: no release step and no platform call is repeated. Synthetic data only.
func TestObservationResumesReleaseAdmissionAfterDoneCommit(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "controller.sqlite")
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	task, _, err := db.CreateTask(ctx, domain.NewTask("done-task", "owner/repo", "main", "change", "done-request"))
	if err != nil {
		t.Fatal(err)
	}
	_, attempt, err := db.StartAttempt(ctx, task.ID, "openai-primary")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.RecordExecutionHandle(ctx, task.ID, attempt.ID, "k3s", "job-1", string(k3s.HandleRunning)); err != nil {
		t.Fatal(err)
	}
	branch := "refs/heads/task-1"
	if _, _, err := db.EnsureAttemptExecutionSpec(ctx, store.AttemptExecutionSpec{TaskID: task.ID, AttemptID: attempt.ID, Branch: branch, ValidationCommand: []string{"go", "test"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RecordAttemptCompletion(ctx, store.CompletionRecord{ID: "completion-" + attempt.ID, TaskID: task.ID, AttemptID: attempt.ID, Command: "go test", ValidationState: "PASSED", Branch: branch, CommitSHA: resultTestCommitSHA}); err != nil {
		t.Fatal(err)
	}
	claim, _, err := db.ClaimCapacity(ctx, store.CapacityClaimRequest{TaskID: task.ID, AttemptID: attempt.ID, Generation: "gen-1", Priority: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.FinalizeAttemptSuccess(ctx, task.ID, attempt.ID); err != nil {
		t.Fatal(err)
	}
	kubeNode, err := capacity.DynamicHostname(claim.VMID, claim.Generation)
	if err != nil {
		t.Fatal(err)
	}
	progress, _, err := db.EnsureReleaseProgress(ctx, store.ReleaseProgressRequest{TaskID: task.ID, AttemptID: attempt.ID, VMID: claim.VMID, Generation: claim.Generation, KubeNode: kubeNode})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.BeginExecutionRelease(ctx, task.ID, attempt.ID); err != nil {
		t.Fatal(err)
	}
	// The exact transaction boundary: DONE is durable, the admission and the
	// claim are not yet settled.
	if _, err := db.AdvanceReleaseProgress(ctx, task.ID, attempt.ID, progress.Occurrence(), store.ReleaseStepDone, store.ReleaseStateCompleted, ""); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	held, err := db.GetExecutionHandle(ctx, attempt.ID)
	if err != nil || !held.Unresolved() || held.OperationKind != store.ExecutionOperationRelease {
		t.Fatalf("fixture boundary: handle=%+v err=%v", held, err)
	}
	proxmox := &adapterRuntime{}
	ops := &adapterReleaseOps{}
	adapter := NewCapacityAdapterWithConfig(db, capacity.NewManager(proxmox, capacity.VMIDRange{Min: 3000, Max: 3899}), CapacityAdapterConfig{Priority: 1, TemplateVMID: 3900, ReleaseOperations: ops})
	kubernetes := &p18Runtime{}
	report, err := NewObservationLoop(db, NewResultConsumer(db, k3s.New(kubernetes, db), adapter)).RunOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	handle, handleErr := db.GetExecutionHandle(ctx, attempt.ID)
	_, claimErr := db.GetCapacityClaim(ctx, task.ID, attempt.ID)
	if report.Inspected != 1 || report.Completed != 1 || handleErr != nil || handle.State != store.ExecutionHandleReleased || claimErr != store.ErrCapacityClaimNotFound {
		t.Fatalf("DONE recovery stranded: inspected=%d completed=%d errors=%v handle=%s/%s claimErr=%v", report.Inspected, report.Completed, report.Errors, handle.State, handle.OperationKind, claimErr)
	}
	if len(ops.order) != 0 || proxmox.createCalls != 0 || proxmox.startCalls != 0 || proxmox.destroyCalls != 0 || kubernetes.created != 0 {
		t.Fatalf("recovery replayed a platform step: release=%v proxmox=%+v jobs=%d", ops.order, *proxmox, kubernetes.created)
	}
	// Once both are durable the attempt leaves the queue.
	if again, err := NewObservationLoop(db, NewResultConsumer(db, k3s.New(kubernetes, db), adapter)).RunOnce(ctx); err != nil || again.Inspected != 0 {
		t.Fatalf("settled attempt still listed: inspected=%d err=%v", again.Inspected, err)
	}
}
