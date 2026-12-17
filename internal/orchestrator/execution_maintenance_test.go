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
	t.Parallel()
	runQuiescentCancellationRecovery(t)
}
func TestFailedTurnTerminalCleanupSurvivesRestart(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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

func TestMaintenanceReviewRecoversDoneAfterClaimDeleted(t *testing.T) {
	t.Parallel()
	for _, fault := range []bool{false, true} {
		t.Run(map[bool]string{false: "control", true: "settlement-lost"}[fault], func(t *testing.T) {
			f := newMaintenanceFixture(t)
			ctx := context.Background()
			f.worker.ready = true
			m, err := f.service.RequestCancellation(ctx, f.task, store.CancellationRequest{IdempotencyKey: "claimless-review"})
			if err != nil {
				t.Fatal(err)
			}
			raw, err := sql.Open("sqlite", f.path)
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			if fault {
				if _, err = raw.Exec(`CREATE TRIGGER fail_final_settlement BEFORE UPDATE ON execution_handles WHEN NEW.state='RELEASED' BEGIN SELECT RAISE(ABORT,'synthetic settlement failure'); END`); err != nil {
					t.Fatal(err)
				}
			}
			if err = f.service.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err = f.db.GetCapacityClaim(ctx, f.task, f.attempt); !errors.Is(err, store.ErrCapacityClaimNotFound) {
				t.Fatal("claim should be deleted", err)
			}
			progress, err := f.db.GetReleaseProgress(ctx, f.task, f.attempt)
			if err != nil || progress.Step != store.ReleaseStepDone || progress.State != store.ReleaseStateCompleted {
				t.Fatal("missing completion evidence", err)
			}
			want := []string{"cordon", "drain", "remove-node", "verify-node-removed", "verify-identity", "stop", "verify-stopped", "destroy"}
			if strings.Join(f.ops.order, ",") != strings.Join(want, ",") {
				t.Fatal(f.ops.order)
			}
			if fault {
				if _, err = raw.Exec(`DROP TRIGGER fail_final_settlement`); err != nil {
					t.Fatal(err)
				}
			}
			f.restart(t)
			for i := 0; i < 3; i++ {
				if err = f.service.RunOnce(ctx); err != nil {
					t.Fatal(err)
				}
			}
			done, err := f.db.GetCancellation(ctx, m.ID)
			if err != nil || done.CleanupState != "DONE" {
				t.Errorf("cleanup=%s err=%v", done.CleanupState, err)
			}
			h, err := f.db.GetExecutionHandle(ctx, f.attempt)
			if err != nil || h.State != store.ExecutionHandleReleased || h.OperationID != "" {
				t.Errorf("handle=%s/%s err=%v", h.State, h.OperationKind, err)
			}
			if strings.Join(f.ops.order, ",") != strings.Join(want, ",") {
				t.Fatal("release replayed", f.ops.order)
			}
		})
	}
}

type capacityReviewRuntime struct {
	adapterRuntime
	calls        []string
	inventoryErr error
}

func (r *capacityReviewRuntime) Observe(ctx context.Context, vmid int) (capacity.Node, error) {
	r.calls = append(r.calls, "observe")
	if r.inventoryErr != nil {
		return capacity.Node{}, r.inventoryErr
	}
	return r.adapterRuntime.Observe(ctx, vmid)
}
func (r *capacityReviewRuntime) Create(ctx context.Context, req capacity.CreateRequest) (capacity.Node, error) {
	r.calls = append(r.calls, "clone")
	return r.adapterRuntime.Create(ctx, req)
}
func (r *capacityReviewRuntime) Start(ctx context.Context, vmid int) error {
	r.calls = append(r.calls, "start")
	return r.adapterRuntime.Start(ctx, vmid)
}
func (r *capacityReviewRuntime) VerifyIdentity(ctx context.Context, node capacity.Node) error {
	r.calls = append(r.calls, "identity")
	return r.adapterRuntime.VerifyIdentity(ctx, node)
}
func TestCapacityReviewCancellationAtProvisioningBoundaries(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"ready-control", "ready-lost", "preflight-unavailable", "unknown-start"} {
		t.Run(mode, func(t *testing.T) {
			db, path, control, _, req := preparationReviewFixture(t)
			ctx := context.Background()
			runtime := &capacityReviewRuntime{}
			ops := &adapterReleaseOps{}
			adapter, err := NewControlledCapacityAdapter(db, capacity.NewManager(runtime, capacity.VMIDRange{Min: 3000, Max: 3899}), CapacityAdapterConfig{TemplateVMID: 3900, Priority: 1, ReleaseOperations: ops}, control)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			if mode == "ready-lost" || mode == "unknown-start" {
				if _, err = raw.Exec(`CREATE TRIGGER fail_ready BEFORE UPDATE OF phase ON execution_capacity_admissions WHEN NEW.phase='READY' BEGIN SELECT RAISE(ABORT,'synthetic lost READY'); END`); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "preflight-unavailable" {
				runtime.inventoryErr = errors.New("synthetic inventory read unavailable")
			}
			_, err = adapter.Create(ctx, ClaimRequest{TaskID: req.TaskID, AttemptID: req.AttemptID})
			if (err == nil) != (mode == "ready-control") {
				t.Fatal("unexpected create result", err)
			}
			if mode == "ready-lost" || mode == "unknown-start" {
				claim, e := db.GetCapacityClaim(ctx, req.TaskID, req.AttemptID)
				if e != nil {
					t.Fatal(e)
				}
				phase, e := db.CapacityAdmissionPhase(ctx, req.TaskID, req.AttemptID)
				if e != nil {
					t.Fatal(e)
				}
				if claim.State == store.CapacityClaimed && phase == "START" {
					t.Error("completed state committed without READY")
				}
				if _, err = raw.Exec(`DROP TRIGGER fail_ready`); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "unknown-start" {
				runtime.inventoryErr = capacity.ErrUnknown
			}
			wantCalls := []string{"observe", "clone", "start"}
			if mode == "preflight-unavailable" {
				wantCalls = []string{"observe"}
			}
			if strings.Join(runtime.calls, ",") != strings.Join(wantCalls, ",") {
				t.Fatal("unexpected provisioning calls", runtime.calls)
			}
			m, err := db.RequestTaskCancellation(ctx, req.TaskID, store.CancellationRequest{IdempotencyKey: "provision-review"})
			if err != nil {
				t.Fatal(err)
			}
			if err = db.Close(); err != nil {
				t.Fatal(err)
			}
			db, err = store.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			// The cancellation worker's never-started proof uses only this reopened DB.
			worker := &neverStartedReviewWorker{db: db}
			adapter.store = db
			adapter.releaseGate = maintenanceReleaseGate{db}
			service, err := NewExecutionMaintenance(db, worker, adapter)
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 2; i++ {
				if err = service.RunOnce(ctx); err != nil {
					t.Fatal(err)
				}
			}
			after, err := db.GetCancellation(ctx, m.ID)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "unknown-start" {
				if after.TerminalRecorded || len(ops.order) != 0 {
					t.Fatal("unknown start released")
				}
			} else if after.State != "SETTLED" || after.CleanupState != "DONE" {
				t.Errorf("cancellation stranded: state=%s cleanup=%s", after.State, after.CleanupState)
			}
			if mode == "ready-lost" {
				wantCalls = append(wantCalls, "observe", "identity")
			}
			if mode == "unknown-start" {
				wantCalls = append(wantCalls, "observe", "observe")
			}
			if strings.Join(runtime.calls, ",") != strings.Join(wantCalls, ",") {
				t.Errorf("recovery calls=%v want=%v", runtime.calls, wantCalls)
			}
			wantOps := "cordon,drain,remove-node,verify-node-removed,verify-identity,stop,verify-stopped,destroy"
			if mode == "preflight-unavailable" || mode == "unknown-start" {
				wantOps = ""
			}
			if strings.Join(ops.order, ",") != wantOps {
				t.Errorf("release calls=%v", ops.order)
			}
		})
	}
}

type neverStartedReviewWorker struct{ db *store.Store }

func (w *neverStartedReviewWorker) ReconcileMaintenance(ctx context.Context, m store.ExecutionMaintenance) error {
	yes, err := w.db.SettleNeverStarted(ctx, m.ID)
	if err != nil {
		return err
	}
	if !yes {
		return k3s.ErrUnknownUnresolved
	}
	return nil
}

func TestCapacityReviewRefusalDeletesReservationAndAdmissionTogether(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"explicit-occupied", "clone-occupied", "refused-delete-fault", "reserved-delete-fault", "refused-control"} {
		t.Run(mode, func(t *testing.T) {
			db, path, _, _, req := preparationReviewFixture(t)
			ctx := context.Background()
			runtime := &capacityReviewRuntime{}
			adapter := NewCapacityAdapter(db, capacity.NewManager(runtime, capacity.VMIDRange{Min: 3000, Max: 3899}), 3900)
			request := CapacityClaimRequest{TaskID: req.TaskID, AttemptID: req.AttemptID, Generation: "review-generation", Priority: 1, VMID: 3000}
			if strings.Contains(mode, "occupied") || mode == "reserved-delete-fault" {
				runtime.occupied = map[int]bool{3000: true}
			}
			if mode == "clone-occupied" {
				runtime.occupied = nil
				runtime.createErr = capacity.ErrVMIDOccupied
			}
			if strings.HasPrefix(mode, "refused") {
				runtime.createErr = capacity.ErrRejected
			}
			raw, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			fault := strings.HasSuffix(mode, "fault")
			if fault {
				if _, err = raw.Exec(`CREATE TRIGGER fail_admission_delete BEFORE DELETE ON execution_capacity_admissions BEGIN SELECT RAISE(ABORT,'synthetic delete failure'); END`); err != nil {
					t.Fatal(err)
				}
			}
			if _, err = adapter.Claim(ctx, request); err == nil {
				t.Fatal("refusal accepted")
			}
			_, claimErr := db.GetCapacityClaim(ctx, req.TaskID, req.AttemptID)
			_, admissionErr := db.CapacityAdmissionPhase(ctx, req.TaskID, req.AttemptID)
			if (claimErr == nil) != (admissionErr == nil) {
				t.Error("split reservation/admission deletion")
			}
			if fault {
				if _, err = raw.Exec(`DROP TRIGGER fail_admission_delete`); err != nil {
					t.Fatal(err)
				}
			}
			want := []string{"observe"}
			if mode == "clone-occupied" || strings.HasPrefix(mode, "refused") {
				want = append(want, "clone")
			}
			if strings.Join(runtime.calls, ",") != strings.Join(want, ",") {
				t.Fatal(runtime.calls)
			}
			if err = db.Close(); err != nil {
				t.Fatal(err)
			}
			db, err = store.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			adapter.store = db
			runtime.occupied = nil
			runtime.createErr = nil
			if _, err = adapter.Claim(ctx, request); err != nil {
				t.Errorf("definite refusal stranded retry: %v", err)
			}
			want = append(want, "observe", "clone", "start")
			if strings.Join(runtime.calls, ",") != strings.Join(want, ",") {
				t.Errorf("calls=%v want=%v", runtime.calls, want)
			}
		})
	}
}

func TestCapacityReviewContradictoryRefusalKeepsUnknown(t *testing.T) {
	t.Parallel()
	db, _, _, _, req := preparationReviewFixture(t)
	ctx := context.Background()
	runtime := &capacityReviewRuntime{adapterRuntime: adapterRuntime{createErr: errors.Join(capacity.ErrVMIDOccupied, capacity.ErrUnknown)}}
	adapter := NewCapacityAdapter(db, capacity.NewManager(runtime, capacity.VMIDRange{Min: 3000, Max: 3899}), 3900)
	request := CapacityClaimRequest{TaskID: req.TaskID, AttemptID: req.AttemptID, Generation: "review", Priority: 1, VMID: 3000}
	_, err := adapter.Claim(ctx, request)
	claim, readErr := db.GetCapacityClaim(ctx, req.TaskID, req.AttemptID)
	if !errors.Is(err, capacity.ErrUnknown) || readErr != nil || claim.State != store.CapacityUnknown {
		t.Fatalf("contradictory refusal dropped uncertain claim: state=%s err=%v read=%v", claim.State, err, readErr)
	}
	if _, err = adapter.Claim(ctx, request); !errors.Is(err, ErrCapacityUnknown) {
		t.Fatal("unknown retried", err)
	}
	if strings.Join(runtime.calls, ",") != "observe,clone" {
		t.Fatal(runtime.calls)
	}
}

func TestMaintenanceReviewProvisioningReadCannotSuppressWorkerStop(t *testing.T) {
	t.Parallel()
	f := newMaintenanceFixture(t)
	ctx := context.Background()
	f.worker.ready = true
	raw, err := sql.Open("sqlite", f.path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err = raw.Exec(`UPDATE execution_capacity_admissions SET phase='START' WHERE task_id=? AND attempt_id=?`, f.task, f.attempt); err != nil {
		t.Fatal(err)
	}
	runtime := &capacityReviewRuntime{inventoryErr: capacity.ErrUnknown}
	f.service.capacity.(*CapacityAdapter).manager = capacity.NewManager(runtime, capacity.VMIDRange{Min: 3000, Max: 3899})
	m, err := f.service.RequestCancellation(ctx, f.task, store.CancellationRequest{IdempotencyKey: "independent-stop"})
	if err != nil {
		t.Fatal(err)
	}
	if err = f.service.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	after, err := f.db.GetCancellation(ctx, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.State != "SETTLED" || f.worker.posts != 1 || f.worker.reads != 0 {
		t.Fatalf("capacity read suppressed stop: state=%s posts=%d reads=%d", after.State, f.worker.posts, f.worker.reads)
	}
	if len(runtime.calls) != 0 {
		t.Fatal("unnecessary provisioning read", runtime.calls)
	}
	if strings.Join(f.ops.order, ",") != "cordon,drain,remove-node,verify-node-removed,verify-identity,stop,verify-stopped,destroy" {
		t.Fatal(f.ops.order)
	}
}
func TestCapacityReviewLegacyOrphanReservation(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"RESERVED", "CLONE", "control"} {
		t.Run(phase, func(t *testing.T) {
			db, _, _, _, req := preparationReviewFixture(t)
			ctx := context.Background()
			request := CapacityClaimRequest{TaskID: req.TaskID, AttemptID: req.AttemptID, Generation: "review", Priority: 1, VMID: 3000}
			if phase != "control" {
				claim, _, err := db.ClaimCapacity(ctx, store.CapacityClaimRequest{TaskID: req.TaskID, AttemptID: req.AttemptID, Generation: request.Generation, Priority: 1, VMID: 3000})
				if err != nil {
					t.Fatal(err)
				}
				state := store.CapacityClaimed
				if phase == "CLONE" {
					if err = db.BeginCapacityMutation(ctx, req.TaskID, req.AttemptID, "CLONE"); err != nil {
						t.Fatal(err)
					}
					state = store.CapacityCreating
				}
				// The old implementation could delete this claim before deleting
				// its admission. Only RESERVED proves no external admission.
				if err = db.DeleteCapacityClaimIfState(ctx, req.TaskID, req.AttemptID, claim.VMID, state); err != nil {
					t.Fatal(err)
				}
			}
			runtime := &capacityReviewRuntime{}
			adapter := NewCapacityAdapter(db, capacity.NewManager(runtime, capacity.VMIDRange{Min: 3000, Max: 3899}), 3900)
			_, err := adapter.Claim(ctx, request)
			if phase == "CLONE" {
				if err == nil || len(runtime.calls) != 0 {
					t.Fatal("unproven clone replayed", err, runtime.calls)
				}
			} else if err != nil || strings.Join(runtime.calls, ",") != "observe,clone,start" {
				t.Fatal("local orphan stranded", err, runtime.calls)
			}
		})
	}
}
