package orchestrator

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/capacity"
	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// doneBoundary names where the process stopped after the release committed
// DONE: the admission still held with the claim present, the admission still
// held after the claim was deleted, or everything settled.
type doneBoundary string

const (
	doneHeldClaimPresent doneBoundary = "held_claim_present"
	doneHeldClaimDeleted doneBoundary = "held_claim_deleted"
	doneSettled          doneBoundary = "settled"
)

type doneFixture struct {
	path          string
	task, attempt string
	claim         store.CapacityClaim
}

// newDoneFixture builds a completed attempt whose release reached DONE and
// stops at boundary, then closes the database. Synthetic data only.
func newDoneFixture(t *testing.T, boundary doneBoundary) doneFixture {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "controller.sqlite")
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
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
	claim, _, err := db.ClaimCapacity(ctx, store.CapacityClaimRequest{TaskID: task.ID, AttemptID: attempt.ID, Generation: deterministicGeneration(task.ID, attempt.ID), Priority: 1})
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
	if _, err := db.AdvanceReleaseProgress(ctx, task.ID, attempt.ID, progress.Occurrence(), store.ReleaseStepDone, store.ReleaseStateCompleted, ""); err != nil {
		t.Fatal(err)
	}
	if boundary != doneHeldClaimPresent {
		if err := db.DeleteCapacityClaimIfState(ctx, task.ID, attempt.ID, claim.VMID, store.CapacityClaimed); err != nil {
			t.Fatal(err)
		}
	}
	if boundary == doneSettled {
		if err := db.EndExecutionRelease(ctx, task.ID, attempt.ID); err != nil {
			t.Fatal(err)
		}
	}
	return doneFixture{path: path, task: task.ID, attempt: attempt.ID, claim: claim}
}

type doneRecovery struct {
	db         *store.Store
	adapter    *CapacityAdapter
	proxmox    *adapterRuntime
	ops        *adapterReleaseOps
	kubernetes *p18Runtime
}

func (f doneFixture) open(t *testing.T) doneRecovery {
	t.Helper()
	db, err := store.Open(f.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	r := doneRecovery{db: db, proxmox: &adapterRuntime{}, ops: &adapterReleaseOps{}, kubernetes: &p18Runtime{}}
	r.adapter = NewCapacityAdapterWithConfig(db, capacity.NewManager(r.proxmox, capacity.VMIDRange{Min: 3000, Max: 3899}), CapacityAdapterConfig{Priority: 1, TemplateVMID: 3900, ReleaseOperations: r.ops})
	return r
}

func (r doneRecovery) observe(t *testing.T) ObservationReport {
	t.Helper()
	report, err := NewObservationLoop(r.db, NewLegacyResultConsumer(r.db, k3s.New(r.kubernetes, r.db), r.adapter)).RunOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return report
}

// noPlatformCalls asserts that recovery read only the ledger: no release
// step, no Proxmox mutation and no Kubernetes Job create, observation,
// collection or cancellation.
func (r doneRecovery) noPlatformCalls(t *testing.T) {
	t.Helper()
	k := r.kubernetes
	if len(r.ops.order) != 0 || r.proxmox.createCalls != 0 || r.proxmox.startCalls != 0 || r.proxmox.destroyCalls != 0 || k.created != 0 || k.observes != 0 || k.collects != 0 || k.cancelled != 0 {
		t.Fatalf("recovery reached the platform: release=%v proxmox=%+v jobs created=%d observed=%d collected=%d cancelled=%d", r.ops.order, *r.proxmox, k.created, k.observes, k.collects, k.cancelled)
	}
}

// A completed attempt whose release committed DONE, but whose process stopped
// before the RELEASE admission was settled, stays in the observation queue,
// with or without its claim. Recovery settles it from the completed-release
// record alone, under the admission the finished release still holds.
func TestObservationResumesReleaseAdmissionAfterDoneCommit(t *testing.T) {
	t.Parallel()
	for _, boundary := range []doneBoundary{doneHeldClaimPresent, doneHeldClaimDeleted} {
		t.Run(string(boundary), func(t *testing.T) {
			f := newDoneFixture(t, boundary)
			r := f.open(t)
			ctx := context.Background()
			held, err := r.db.GetExecutionHandle(ctx, f.attempt)
			if err != nil || !held.Unresolved() || held.OperationKind != store.ExecutionOperationRelease {
				t.Fatalf("fixture boundary: handle=%+v err=%v", held, err)
			}
			report := r.observe(t)
			handle, handleErr := r.db.GetExecutionHandle(ctx, f.attempt)
			_, claimErr := r.db.GetCapacityClaim(ctx, f.task, f.attempt)
			if report.Inspected != 1 || report.Completed != 1 || handleErr != nil || handle.State != store.ExecutionHandleReleased || !errors.Is(claimErr, store.ErrCapacityClaimNotFound) {
				t.Fatalf("DONE recovery stranded: inspected=%d completed=%d errors=%v handle=%s/%s claimErr=%v", report.Inspected, report.Completed, report.Errors, handle.State, handle.OperationKind, claimErr)
			}
			r.noPlatformCalls(t)
			if again := r.observe(t); again.Inspected != 0 {
				t.Fatalf("settled attempt still listed: inspected=%d", again.Inspected)
			}
		})
	}
}

// After the original release fully settled, the attempt is never provisioned
// again: a replacement claim is refused before any platform call, so DONE
// recovery can never meet a live replacement worker. Synthetic data only.
func TestReleasedAttemptCannotBeProvisionedAgain(t *testing.T) {
	t.Parallel()
	f := newDoneFixture(t, doneSettled)
	r := f.open(t)
	ctx := context.Background()
	_, err := r.adapter.Create(ctx, ClaimRequest{TaskID: f.task, AttemptID: f.attempt})
	// The fixture's task is terminal, so the execution admission that guards
	// every claim refuses first; a released attempt of a live task is refused
	// by ErrCapacityAttemptReleased (TestP18RedispatchAfterRejectedCreateClaimsNoSecondWorker).
	if !errors.Is(err, store.ErrCancellationRequested) || r.proxmox.createCalls != 0 || r.proxmox.startCalls != 0 {
		t.Fatalf("replacement provisioned for a released attempt: err=%v creates=%d starts=%d", err, r.proxmox.createCalls, r.proxmox.startCalls)
	}
	if _, claimErr := r.db.GetCapacityClaim(ctx, f.task, f.attempt); !errors.Is(claimErr, store.ErrCapacityClaimNotFound) {
		t.Fatalf("refused provision left a claim: %v", claimErr)
	}
	if err := r.db.Close(); err != nil {
		t.Fatal(err)
	}
	r = f.open(t)
	if report := r.observe(t); report.Inspected != 0 {
		t.Fatalf("settled attempt listed after refused provision: inspected=%d errors=%v", report.Inspected, report.Errors)
	}
	r.noPlatformCalls(t)
}

// Defence in depth: a claim that exists after the release settled (here
// written directly, as an older build could have) cannot be attributed to the
// finished release. DONE recovery leaves it recorded and reports it.
func TestDoneRecoveryKeepsAClaimItCannotAttribute(t *testing.T) {
	t.Parallel()
	f := newDoneFixture(t, doneSettled)
	raw, err := sql.Open("sqlite", f.path+"?_pragma=busy_timeout%3d5000")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO capacity_nodes(id, vmid, generation, task_id, attempt_id, priority, state, created_at) VALUES ('replacement-claim', ?, ?, ?, ?, 1, 'CLAIMED', '2026-11-30T00:00:00Z')`, f.claim.VMID, f.claim.Generation, f.task, f.attempt); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	r := f.open(t)
	ctx := context.Background()
	report := r.observe(t)
	claim, claimErr := r.db.GetCapacityClaim(ctx, f.task, f.attempt)
	if claimErr != nil || claim.ID != "replacement-claim" || report.Completed != 0 || len(report.Errors) != 1 || !errors.Is(report.Errors[0], ErrCompletionReleasePending) {
		t.Fatalf("unattributable claim deleted or not reported: claim=%+v err=%v completed=%d errors=%v", claim, claimErr, report.Completed, report.Errors)
	}
	r.noPlatformCalls(t)
}

// Malformed stored DONE evidence (here an empty occurrence marker) is
// validated before anything is deleted: the claim and the held admission stay
// recorded and the validation failure is reported. Synthetic corruption only.
func TestDoneRecoveryValidatesStoredEvidenceBeforeDeletingTheClaim(t *testing.T) {
	t.Parallel()
	f := newDoneFixture(t, doneHeldClaimPresent)
	raw, err := sql.Open("sqlite", f.path+"?_pragma=busy_timeout%3d5000")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`UPDATE release_progress SET updated_at = '' WHERE task_id = ? AND attempt_id = ?`, f.task, f.attempt); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	r := f.open(t)
	ctx := context.Background()
	report := r.observe(t)
	claim, claimErr := r.db.GetCapacityClaim(ctx, f.task, f.attempt)
	handle, handleErr := r.db.GetExecutionHandle(ctx, f.attempt)
	if claimErr != nil || claim.ID != f.claim.ID || handleErr != nil || !handle.Unresolved() || handle.OperationKind != store.ExecutionOperationRelease || report.Completed != 0 || len(report.Errors) != 1 {
		t.Fatalf("malformed DONE evidence lost state: claim=%+v err=%v handle=%s/%s completed=%d errors=%v", claim, claimErr, handle.State, handle.OperationKind, report.Completed, report.Errors)
	}
	r.noPlatformCalls(t)
}
