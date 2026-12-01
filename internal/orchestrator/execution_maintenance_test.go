package orchestrator

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/capacity"
	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

type maintenanceFixtureData struct {
	db            *store.Store
	path          string
	task, attempt string
	turn          store.ExecutionTurn
	ops           *adapterReleaseOps
	worker        *maintenanceProofWorker
	service       *ExecutionMaintenance
}
type maintenanceProofWorker struct {
	db           *store.Store
	ready        bool
	posts, reads int
}

func (w *maintenanceProofWorker) ReconcileMaintenance(ctx context.Context, m store.ExecutionMaintenance) error {
	req, created, err := w.db.BeginMaintenanceStop(ctx, m.ID)
	if err != nil {
		return err
	}
	if created {
		w.posts++
	} else {
		w.reads++
	}
	if !w.ready {
		_ = w.db.MarkMaintenanceUnknown(ctx, m.ID)
		return k3s.ErrUnknown
	}
	return w.db.RecordMaintenanceQuiescence(ctx, m.ID, wp.StopReceipt{Version: wp.Version, Binding: req.Binding, OperationID: req.OperationID, PreviousRevision: req.PreviousRevision, Revision: req.Revision, State: wp.StopQuiescent})
}

type maintenanceReleaseGate struct{ db *store.Store }

func (g maintenanceReleaseGate) MayRelease(ctx context.Context, task, attempt string) error {
	return g.db.MaintenanceAllowsRelease(ctx, task, attempt)
}
func newMaintenanceFixture(t *testing.T) *maintenanceFixtureData {
	t.Helper()
	ctx := context.Background()
	f := &maintenanceFixtureData{path: filepath.Join(t.TempDir(), "maintenance.sqlite"), ops: &adapterReleaseOps{}}
	var err error
	f.db, err = store.Open(f.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.db.Close() })
	task, _, err := f.db.CreateTask(ctx, domain.NewTask("maintenance-task", "example.invalid/repo", "main", "work", "maintenance-key"))
	if err != nil {
		t.Fatal(err)
	}
	_, attempt, err := f.db.StartAttempt(ctx, task.ID, "worker")
	if err != nil {
		t.Fatal(err)
	}
	f.task, f.attempt = task.ID, attempt.ID
	spec := wp.Spec{Version: 1, TaskID: task.ID, AttemptID: attempt.ID, Repository: task.Repository, RepositoryIdentity: "sha256:" + strings.Repeat("a", 64), RequestedRef: "main", CanonicalRef: "refs/heads/main", BaseCommit: strings.Repeat("b", 40), ObjectFormat: "sha1", Branch: wp.ExpectedBranch(task.ID, attempt.ID), ValidationCommand: []string{"true"}, InitialPromptSHA256: wp.Hash([]byte("initial")), RouteSHA256: strings.Repeat("c", 64)}
	if _, _, err = f.db.EnsureAttemptExecutionSpec(ctx, store.AttemptExecutionSpec{TaskID: task.ID, AttemptID: attempt.ID, Branch: spec.Branch, ValidationCommand: spec.ValidationCommand}); err != nil {
		t.Fatal(err)
	}
	if _, _, err = f.db.PinExecutionInput(ctx, spec, "initial", "key", strings.Repeat("d", 64)); err != nil {
		t.Fatal(err)
	}
	if _, _, err = f.db.RecordExecutionHandle(ctx, task.ID, attempt.ID, "k3s", "job", "RUNNING"); err != nil {
		t.Fatal(err)
	}
	if _, err = f.db.PinExecutionTarget(ctx, task.ID, attempt.ID, "job", "job-original", "pod", "pod-original"); err != nil {
		t.Fatal(err)
	}
	f.turn, _, err = f.db.BeginInitialTurn(ctx, task.ID, attempt.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = f.db.ClaimCapacity(ctx, store.CapacityClaimRequest{TaskID: task.ID, AttemptID: attempt.ID, Generation: "generation-one", Priority: 1}); err != nil {
		t.Fatal(err)
	}
	f.assemble(t)
	return f
}
func (f *maintenanceFixtureData) assemble(t *testing.T) {
	t.Helper()
	old := f.worker
	f.worker = &maintenanceProofWorker{db: f.db}
	if old != nil {
		f.worker.ready, f.worker.posts, f.worker.reads = old.ready, old.posts, old.reads
	}
	adapter, err := NewControlledCapacityAdapter(f.db, capacity.NewManager(&adapterRuntime{}, capacity.VMIDRange{Min: 3000, Max: 3899}), CapacityAdapterConfig{TemplateVMID: 3900, Priority: 1, ReleaseOperations: f.ops}, maintenanceReleaseGate{f.db})
	if err != nil {
		t.Fatal(err)
	}
	f.service, err = NewExecutionMaintenance(f.db, f.worker, adapter)
	if err != nil {
		t.Fatal(err)
	}
}
func (f *maintenanceFixtureData) restart(t *testing.T) {
	t.Helper()
	if err := f.db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(f.path)
	if err != nil {
		t.Fatal(err)
	}
	f.db = db
	f.assemble(t)
}

func runQuiescentCancellationRecovery(t *testing.T) {
	f := newMaintenanceFixture(t)
	ctx := context.Background()
	m, err := f.service.RequestCancellation(ctx, f.task, store.CancellationRequest{ExpectedAttemptID: f.attempt, IdempotencyKey: "stable-cancel"})
	if err != nil {
		t.Fatal(err)
	}
	if err = f.service.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	task, err := f.db.GetTask(ctx, f.task)
	if err != nil || task.State == domain.TaskCancelled || len(f.ops.order) != 0 {
		t.Fatal("request/unknown ACK claimed stop or released", task, err, f.ops.order)
	}
	late := wp.TurnReceipt{Version: 1, Binding: f.turn.Request.Binding, OperationID: f.turn.Request.OperationID, Revision: f.turn.Request.Revision, State: wp.Succeeded, CommitSHA: strings.Repeat("a", 40), ThreadID: "thread", ValidationExitCode: new(int)}
	if f.db.SettleExecutionTurn(ctx, late) == nil {
		t.Fatal("late worker success crossed cancel revision")
	}
	f.restart(t)
	f.worker.ready = true
	if err = f.service.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	done, err := f.db.GetCancellation(ctx, m.ID)
	if err != nil || done.State != "SETTLED" || done.CleanupState != "DONE" || f.worker.posts != 1 || f.worker.reads != 1 {
		t.Fatal("cancel recovery", done, err, f.worker.posts, f.worker.reads)
	}
	task, err = f.db.GetTask(ctx, f.task)
	if err != nil || task.State != domain.TaskCancelled {
		t.Fatal(task, err)
	}
	if _, err = f.db.GetCapacityClaim(ctx, f.task, f.attempt); !errors.Is(err, store.ErrCapacityClaimNotFound) {
		t.Fatal("claim retained", err)
	}
	h, err := f.db.GetExecutionHandle(ctx, f.attempt)
	if err != nil || h.State != store.ExecutionHandleReleased {
		t.Fatal(h, err)
	}
	effects := len(f.ops.order)
	if err = f.service.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if len(f.ops.order) != effects {
		t.Fatal("cleanup repeated")
	}
}
func TestCancellationRecoveryWaitsForQuiescenceAcrossRestart(t *testing.T) {
	runQuiescentCancellationRecovery(t)
}
func TestFailedTurnTerminalCleanupSurvivesRestart(t *testing.T) {
	f := newMaintenanceFixture(t)
	ctx := context.Background()
	failed := wp.TurnReceipt{Version: 1, Binding: f.turn.Request.Binding, OperationID: f.turn.Request.OperationID, Revision: f.turn.Request.Revision, State: wp.Failed, ErrorCode: "execution_failed"}
	if err := f.db.SettleExecutionTurn(ctx, failed); err != nil {
		t.Fatal(err)
	}
	m, err := f.db.QueueFailedTurn(ctx, f.task, f.attempt)
	if err != nil {
		t.Fatal(err)
	}
	task, _ := f.db.GetTask(ctx, f.task)
	if task.State != domain.TaskFailed {
		t.Fatal("failure not terminal")
	}
	f.restart(t)
	f.worker.ready = true
	if err = f.service.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	done, err := f.db.GetCancellation(ctx, m.ID)
	if err != nil || done.CleanupState != "DONE" {
		t.Fatal(done, err)
	}
	task, _ = f.db.GetTask(ctx, f.task)
	if task.State != domain.TaskFailed {
		t.Fatal("failure changed during cleanup")
	}
}
func TestCancellationDoneReleaseClaimDeletionRecoversOnlyLocally(t *testing.T) {
	f := newMaintenanceFixture(t)
	ctx := context.Background()
	m, err := f.service.RequestCancellation(ctx, f.task, store.CancellationRequest{IdempotencyKey: "cancel-cleanup"})
	if err != nil {
		t.Fatal(err)
	}
	f.worker.ready = true
	raw, err := sql.Open("sqlite", f.path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err = raw.Exec(`CREATE TRIGGER fail_claim_cleanup BEFORE DELETE ON capacity_nodes BEGIN SELECT RAISE(ABORT,'synthetic failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err = f.service.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	pending, err := f.db.GetCancellation(ctx, m.ID)
	if err != nil || pending.CleanupState != "PENDING" {
		t.Fatal(pending, err)
	}
	effects := len(f.ops.order)
	if effects == 0 {
		t.Fatal("fixture never released")
	}
	if _, err = raw.Exec(`DROP TRIGGER fail_claim_cleanup`); err != nil {
		t.Fatal(err)
	}
	f.restart(t)
	if err = f.service.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	done, err := f.db.GetCancellation(ctx, m.ID)
	if err != nil || done.CleanupState != "DONE" || len(f.ops.order) != effects {
		t.Fatal("release effects replayed", done, err, len(f.ops.order), effects)
	}
}
