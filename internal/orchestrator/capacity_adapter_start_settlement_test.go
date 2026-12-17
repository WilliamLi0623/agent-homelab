package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/capacity"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// startSettlementRuntime clones successfully and then answers the start with
// startErr. Its read-back reports the cloned guest in readState (with its
// expected hostname unless foreignName is set), or readErr.
type startSettlementRuntime struct {
	capacityReviewRuntime
	startErr     error
	readState    capacity.NodeState
	readErr      error
	foreignName  bool
	identityErr  error
	inventoryErr error
}

func (r *startSettlementRuntime) Start(ctx context.Context, vmid int) error {
	r.calls = append(r.calls, "start")
	r.startCalls++
	return r.startErr
}

func (r *startSettlementRuntime) Observe(ctx context.Context, vmid int) (capacity.Node, error) {
	r.calls = append(r.calls, "observe")
	if r.lastCreate.VMID != vmid {
		// Before the clone: the target VMID preflight.
		if r.inventoryErr != nil {
			return capacity.Node{}, r.inventoryErr
		}
		return capacity.Node{}, capacity.ErrNotFound
	}
	if r.readErr != nil {
		return capacity.Node{}, r.readErr
	}
	name := r.lastCreate.Hostname
	if r.foreignName {
		name = "foreign-guest"
	}
	return capacity.Node{VMID: vmid, KubeNode: name, State: r.readState}, nil
}

func (r *startSettlementRuntime) VerifyIdentity(ctx context.Context, node capacity.Node) error {
	r.calls = append(r.calls, "identity")
	if r.identityErr != nil {
		return r.identityErr
	}
	return r.adapterRuntime.VerifyIdentity(ctx, node)
}

func countCalls(calls []string, name string) int {
	n := 0
	for _, call := range calls {
		if call == name {
			n++
		}
	}
	return n
}

// TestRefusedOrFailedStartIsReleasedExactlyOnce is the audit P2 regression
// (TestAudcapRefusedStartIsEventuallyReleased): after a definite start refusal,
// or an UNKNOWN start whose owned guest reads back stopped, the clone is
// released through the normal release path exactly once and the cancellation
// completes. No clone or start is ever repeated.
func TestRefusedOrFailedStartIsReleasedExactlyOnce(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"definite-4xx", "task-failed-unknown", "untyped-start-error"} {
		t.Run(mode, func(t *testing.T) {
			db, path, control, _, req := preparationReviewFixture(t)
			ctx := context.Background()
			runtime := &startSettlementRuntime{readState: capacity.NodeStopped}
			switch mode {
			case "definite-4xx":
				runtime.startErr = fmt.Errorf("%w: synthetic HTTP 403", capacity.ErrRejected)
			case "task-failed-unknown":
				runtime.startErr = fmt.Errorf("%w: task failed", capacity.ErrUnknown)
			default:
				runtime.startErr = errors.New("synthetic untyped start failure")
			}
			ops := &adapterReleaseOps{}
			adapter, err := NewControlledCapacityAdapter(db, capacity.NewManager(runtime, capacity.VMIDRange{Min: 3000, Max: 3899}), CapacityAdapterConfig{TemplateVMID: 3900, Priority: 1, ReleaseOperations: ops}, control)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = adapter.Create(ctx, ClaimRequest{TaskID: req.TaskID, AttemptID: req.AttemptID}); err == nil {
				t.Fatal("create succeeded")
			}
			claim, err := db.GetCapacityClaim(ctx, req.TaskID, req.AttemptID)
			if err != nil {
				t.Fatal(err)
			}
			phase, _ := db.CapacityAdmissionPhase(ctx, req.TaskID, req.AttemptID)
			switch mode {
			case "definite-4xx":
				// The typed refusal itself is the evidence: no read-back needed.
				if claim.State != store.CapacityClaimed || phase != "START_FAILED" {
					t.Fatalf("definite refusal left claim=%s phase=%s", claim.State, phase)
				}
			case "task-failed-unknown":
				// An UNKNOWN start stays UNKNOWN until a read-back settles it.
				if claim.State != store.CapacityUnknown || phase != "START" {
					t.Fatalf("unknown start left claim=%s phase=%s", claim.State, phase)
				}
			default:
				if claim.State != store.CapacityCreating || phase != "START" {
					t.Fatalf("untyped start error left claim=%s phase=%s", claim.State, phase)
				}
			}
			if got := strings.Join(runtime.calls, ","); got != "observe,clone,start" {
				t.Fatalf("provisioning calls=%s", got)
			}
			// Re-dispatch of the same attempt never clones or starts again.
			if _, err := adapter.Create(ctx, ClaimRequest{TaskID: req.TaskID, AttemptID: req.AttemptID}); err == nil {
				t.Fatal("re-dispatch succeeded")
			}
			m, err := db.RequestTaskCancellation(ctx, req.TaskID, store.CancellationRequest{IdempotencyKey: "start-settlement"})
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
			adapter.store = db
			adapter.releaseGate = maintenanceReleaseGate{db}
			service, err := NewExecutionMaintenance(db, &neverStartedReviewWorker{db: db}, adapter)
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 5; i++ {
				if err = service.RunOnce(ctx); err != nil {
					t.Fatal(err)
				}
			}
			after, err := db.GetCancellation(ctx, m.ID)
			if err != nil {
				t.Fatal(err)
			}
			if after.State != "SETTLED" || after.CleanupState != "DONE" {
				t.Errorf("cancellation stranded: state=%s cleanup=%s", after.State, after.CleanupState)
			}
			if got := strings.Join(ops.order, ","); got != "cordon,drain,remove-node,verify-node-removed,verify-identity,stop,verify-stopped,destroy" {
				t.Errorf("release calls=%s, want one full release", got)
			}
			if _, err := db.GetCapacityClaim(ctx, req.TaskID, req.AttemptID); !errors.Is(err, store.ErrCapacityClaimNotFound) {
				t.Errorf("released claim still present: %v", err)
			}
			if runtime.startCalls != 1 || countCalls(runtime.calls, "clone") != 1 {
				t.Errorf("start/clone replayed: calls=%v", runtime.calls)
			}
			// A released attempt is never provisioned again.
			if _, err := adapter.Create(ctx, ClaimRequest{TaskID: req.TaskID, AttemptID: req.AttemptID}); err == nil {
				t.Error("released attempt provisioned again")
			}
			if runtime.startCalls != 1 || countCalls(runtime.calls, "clone") != 1 {
				t.Errorf("start/clone after release: calls=%v", runtime.calls)
			}
		})
	}
}

// TestUnknownStartWithoutStoppedOwnedReadbackStaysUnknown: only an attributable
// read-back of the owned guest, stopped, settles an UNKNOWN start. Every other
// observation keeps it UNKNOWN with no release step and no second start.
func TestUnknownStartWithoutStoppedOwnedReadbackStaysUnknown(t *testing.T) {
	t.Parallel()
	cases := map[string]func(*startSettlementRuntime){
		"read-unknown":       func(r *startSettlementRuntime) { r.readErr = capacity.ErrUnknown },
		"guest-absent":       func(r *startSettlementRuntime) { r.readErr = capacity.ErrNotFound },
		"state-unknown":      func(r *startSettlementRuntime) { r.readState = capacity.NodeUnknown },
		"foreign-name":       func(r *startSettlementRuntime) { r.foreignName = true },
		"identity-mismatch":  func(r *startSettlementRuntime) { r.identityErr = capacity.ErrIdentityInvalid },
		"identity-read-fail": func(r *startSettlementRuntime) { r.identityErr = capacity.ErrUnknown },
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			db, _, control, _, req := preparationReviewFixture(t)
			ctx := context.Background()
			runtime := &startSettlementRuntime{readState: capacity.NodeStopped, startErr: fmt.Errorf("%w: task failed", capacity.ErrUnknown)}
			ops := &adapterReleaseOps{}
			adapter, err := NewControlledCapacityAdapter(db, capacity.NewManager(runtime, capacity.VMIDRange{Min: 3000, Max: 3899}), CapacityAdapterConfig{TemplateVMID: 3900, Priority: 1, ReleaseOperations: ops}, control)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = adapter.Create(ctx, ClaimRequest{TaskID: req.TaskID, AttemptID: req.AttemptID}); !errors.Is(err, capacity.ErrUnknown) {
				t.Fatalf("create err=%v", err)
			}
			setup(runtime)
			if _, err = db.RequestTaskCancellation(ctx, req.TaskID, store.CancellationRequest{IdempotencyKey: "unknown-start"}); err != nil {
				t.Fatal(err)
			}
			adapter.releaseGate = maintenanceReleaseGate{db}
			service, err := NewExecutionMaintenance(db, &neverStartedReviewWorker{db: db}, adapter)
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 3; i++ {
				if err = service.RunOnce(ctx); err != nil {
					t.Fatal(err)
				}
			}
			claim, err := db.GetCapacityClaim(ctx, req.TaskID, req.AttemptID)
			if err != nil {
				t.Fatal(err)
			}
			phase, _ := db.CapacityAdmissionPhase(ctx, req.TaskID, req.AttemptID)
			if claim.State != store.CapacityUnknown || phase != "START" {
				t.Errorf("claim=%s phase=%s, want UNKNOWN/START", claim.State, phase)
			}
			if len(ops.order) != 0 || runtime.startCalls != 1 {
				t.Errorf("release=%v starts=%d", ops.order, runtime.startCalls)
			}
		})
	}
}

// TestUnknownStartReadBackRunningStillRecordsReady is the positive control: a
// running owned guest is recorded READY, not START_FAILED.
func TestUnknownStartReadBackRunningStillRecordsReady(t *testing.T) {
	t.Parallel()
	db, _, control, _, req := preparationReviewFixture(t)
	ctx := context.Background()
	runtime := &startSettlementRuntime{readState: capacity.NodeRunning, startErr: fmt.Errorf("%w: wait for task", capacity.ErrUnknown)}
	adapter, err := NewControlledCapacityAdapter(db, capacity.NewManager(runtime, capacity.VMIDRange{Min: 3000, Max: 3899}), CapacityAdapterConfig{TemplateVMID: 3900, Priority: 1, ReleaseOperations: &adapterReleaseOps{}}, control)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = adapter.Create(ctx, ClaimRequest{TaskID: req.TaskID, AttemptID: req.AttemptID}); !errors.Is(err, capacity.ErrUnknown) {
		t.Fatalf("create err=%v", err)
	}
	if err = adapter.ReconcileProvisioning(ctx, req.TaskID, req.AttemptID); err != nil {
		t.Fatal(err)
	}
	phase, _ := db.CapacityAdmissionPhase(ctx, req.TaskID, req.AttemptID)
	claim, _ := db.GetCapacityClaim(ctx, req.TaskID, req.AttemptID)
	if phase != "READY" || claim.State != store.CapacityClaimed || runtime.startCalls != 1 {
		t.Fatalf("phase=%s claim=%s starts=%d", phase, claim.State, runtime.startCalls)
	}
}

// TestStartFailedIsNeverAStartAdmission: the recorded START_FAILED phase does
// not admit another START, and the store refuses to record it for any claim
// that is not an admitted START.
func TestStartFailedIsNeverAStartAdmission(t *testing.T) {
	t.Parallel()
	db, _, control, _, req := preparationReviewFixture(t)
	ctx := context.Background()
	runtime := &startSettlementRuntime{readState: capacity.NodeStopped, startErr: fmt.Errorf("%w: synthetic HTTP 400", capacity.ErrRejected)}
	adapter, err := NewControlledCapacityAdapter(db, capacity.NewManager(runtime, capacity.VMIDRange{Min: 3000, Max: 3899}), CapacityAdapterConfig{TemplateVMID: 3900, Priority: 1, ReleaseOperations: &adapterReleaseOps{}}, control)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = adapter.Create(ctx, ClaimRequest{TaskID: req.TaskID, AttemptID: req.AttemptID}); !errors.Is(err, capacity.ErrRejected) {
		t.Fatalf("create err=%v", err)
	}
	if err := db.BeginCapacityMutation(ctx, req.TaskID, req.AttemptID, "START"); !errors.Is(err, store.ErrCapacityClaimConflict) {
		t.Fatalf("START admitted again after START_FAILED: %v", err)
	}
	claim, err := db.GetCapacityClaim(ctx, req.TaskID, req.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.RecordCapacityStartFailed(ctx, claim); !errors.Is(err, store.ErrCapacityClaimConflict) {
		t.Fatalf("START_FAILED recorded twice: %v", err)
	}
	if err := db.RecordCapacityReady(ctx, claim); !errors.Is(err, store.ErrCapacityClaimConflict) {
		t.Fatalf("START_FAILED claim recorded READY: %v", err)
	}
	if err := adapter.ReconcileProvisioning(ctx, req.TaskID, req.AttemptID); err != nil {
		t.Fatal(err)
	}
	if runtime.startCalls != 1 || countCalls(runtime.calls, "clone") != 1 {
		t.Fatalf("calls=%v", runtime.calls)
	}
}

// TestFailedVMIDPreflightLeavesAttemptDispatchable is the audit P3 regression:
// a failed read-only availability check mutated nothing, so it refuses to
// proceed for now (no UNKNOWN), and a later dispatch of the same attempt
// provisions normally.
func TestFailedVMIDPreflightLeavesAttemptDispatchable(t *testing.T) {
	t.Parallel()
	db, _, control, _, req := preparationReviewFixture(t)
	ctx := context.Background()
	runtime := &startSettlementRuntime{inventoryErr: fmt.Errorf("%w: synthetic inventory 503", capacity.ErrUnknown)}
	adapter, err := NewControlledCapacityAdapter(db, capacity.NewManager(runtime, capacity.VMIDRange{Min: 3000, Max: 3899}), CapacityAdapterConfig{TemplateVMID: 3900, Priority: 1, ReleaseOperations: &adapterReleaseOps{}}, control)
	if err != nil {
		t.Fatal(err)
	}
	_, err = adapter.Create(ctx, ClaimRequest{TaskID: req.TaskID, AttemptID: req.AttemptID})
	if err == nil || errors.Is(err, capacity.ErrUnknown) || errors.Is(err, ErrCapacityUnknown) || !errors.Is(err, ErrCapacityPreflightUnavailable) {
		t.Fatalf("preflight failure err=%v, want a non-UNKNOWN preflight refusal", err)
	}
	if _, err := db.GetCapacityClaim(ctx, req.TaskID, req.AttemptID); !errors.Is(err, store.ErrCapacityClaimNotFound) {
		t.Fatalf("claim kept after a refused preflight: %v", err)
	}
	if _, err := db.CapacityAdmissionPhase(ctx, req.TaskID, req.AttemptID); !errors.Is(err, store.ErrExecutionProtocolNotFound) {
		t.Fatalf("admission kept after a refused preflight: %v", err)
	}
	if countCalls(runtime.calls, "clone") != 0 {
		t.Fatalf("clone after failed preflight: %v", runtime.calls)
	}
	runtime.inventoryErr = nil
	runtime.readState = capacity.NodeRunning
	if _, err = adapter.Create(ctx, ClaimRequest{TaskID: req.TaskID, AttemptID: req.AttemptID}); err != nil {
		t.Fatalf("re-dispatch after a refused preflight: %v", err)
	}
	if countCalls(runtime.calls, "clone") != 1 || runtime.startCalls != 1 {
		t.Fatalf("calls=%v", runtime.calls)
	}
}

// TestPreflightRefusalCannotClearARealUnknown: the preflight refusal applies
// only to a claim this caller just reserved. A claim whose clone outcome is
// UNKNOWN is not preflighted again and stays UNKNOWN on every re-dispatch.
func TestPreflightRefusalCannotClearARealUnknown(t *testing.T) {
	t.Parallel()
	db, _, control, _, req := preparationReviewFixture(t)
	ctx := context.Background()
	runtime := &startSettlementRuntime{}
	runtime.createErr = capacity.ErrUnknown
	adapter, err := NewControlledCapacityAdapter(db, capacity.NewManager(runtime, capacity.VMIDRange{Min: 3000, Max: 3899}), CapacityAdapterConfig{TemplateVMID: 3900, Priority: 1, ReleaseOperations: &adapterReleaseOps{}}, control)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = adapter.Create(ctx, ClaimRequest{TaskID: req.TaskID, AttemptID: req.AttemptID}); !errors.Is(err, capacity.ErrUnknown) {
		t.Fatalf("create err=%v", err)
	}
	runtime.inventoryErr = fmt.Errorf("%w: synthetic inventory 503", capacity.ErrUnknown)
	before := len(runtime.calls)
	for i := 0; i < 2; i++ {
		if _, err = adapter.Create(ctx, ClaimRequest{TaskID: req.TaskID, AttemptID: req.AttemptID}); !errors.Is(err, ErrCapacityUnknown) {
			t.Fatalf("re-dispatch err=%v, want ErrCapacityUnknown", err)
		}
	}
	if len(runtime.calls) != before {
		t.Fatalf("re-dispatch of an UNKNOWN claim touched the platform: %v", runtime.calls[before:])
	}
	claim, err := db.GetCapacityClaim(ctx, req.TaskID, req.AttemptID)
	if err != nil || claim.State != store.CapacityUnknown {
		t.Fatalf("claim=%+v err=%v", claim, err)
	}
	phase, _ := db.CapacityAdmissionPhase(ctx, req.TaskID, req.AttemptID)
	if phase != "CLONE" {
		t.Fatalf("phase=%s, want CLONE", phase)
	}
}

// gapRuntime records the order of the owner's start and the release steps,
// and models the guest: stopped until a successful start, then running.
type gapRuntime struct {
	startSettlementRuntime
	order *[]string
}

func (r *gapRuntime) Start(ctx context.Context, vmid int) error {
	*r.order = append(*r.order, "start")
	r.calls = append(r.calls, "start")
	r.startCalls++
	if r.startErr == nil {
		r.readState = capacity.NodeRunning
	}
	return r.startErr
}

type orderedReleaseOps struct {
	adapterReleaseOps
	order *[]string
}

func (o *orderedReleaseOps) Destroy(ctx context.Context, node capacity.Node) error {
	*o.order = append(*o.order, "destroy")
	return o.adapterReleaseOps.Destroy(ctx, node)
}

// TestCancellationBetweenStartAdmissionAndStartCannotReleaseTheClone is the R2
// regression for the review's non-blocking P2: a cancellation whose
// maintenance pass runs after the START admission committed and before the
// owner submits its start must not read the not-yet-started clone back as
// START_FAILED and release it. The owner's one start and the cancellation's
// read-back are mutually exclusive; the worker is released once, after the
// start outcome is recorded.
func TestCancellationBetweenStartAdmissionAndStartCannotReleaseTheClone(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"start-succeeds", "start-unknown-stays-stopped"} {
		t.Run(mode, func(t *testing.T) {
			db, _, _, _, req := preparationReviewFixture(t)
			ctx := context.Background()
			var order []string
			runtime := &gapRuntime{startSettlementRuntime: startSettlementRuntime{readState: capacity.NodeStopped}, order: &order}
			if mode == "start-unknown-stays-stopped" {
				runtime.startErr = fmt.Errorf("%w: task failed", capacity.ErrUnknown)
			}
			ops := &orderedReleaseOps{order: &order}
			adapter, err := NewControlledCapacityAdapter(db, capacity.NewManager(runtime, capacity.VMIDRange{Min: 3000, Max: 3899}), CapacityAdapterConfig{TemplateVMID: 3900, Priority: 1, ReleaseOperations: ops}, maintenanceReleaseGate{db})
			if err != nil {
				t.Fatal(err)
			}
			service, err := NewExecutionMaintenance(db, &neverStartedReviewWorker{db: db}, adapter)
			if err != nil {
				t.Fatal(err)
			}
			var m store.ExecutionMaintenance
			adapter.afterStartAdmission = func() {
				// The cancellation lands exactly in the gap and maintenance runs.
				var e error
				if m, e = db.RequestTaskCancellation(ctx, req.TaskID, store.CancellationRequest{IdempotencyKey: "start-gap"}); e != nil {
					t.Fatal(e)
				}
				for i := 0; i < 3; i++ {
					if e = service.RunOnce(ctx); e != nil {
						t.Fatal(e)
					}
				}
				if phase, _ := db.CapacityAdmissionPhase(ctx, req.TaskID, req.AttemptID); phase != "START" {
					t.Errorf("read-back settled phase %s while the owner's start was pending", phase)
				}
			}
			_, createErr := adapter.Create(ctx, ClaimRequest{TaskID: req.TaskID, AttemptID: req.AttemptID})
			if (createErr == nil) != (mode == "start-succeeds") {
				t.Fatalf("create err=%v", createErr)
			}
			if got := strings.Join(order, ","); got != "start" {
				t.Fatalf("order at owner return=%s, want only the owner's start (no release before or around it)", got)
			}
			for i := 0; i < 5; i++ {
				if err = service.RunOnce(ctx); err != nil {
					t.Fatal(err)
				}
			}
			after, err := db.GetCancellation(ctx, m.ID)
			if err != nil {
				t.Fatal(err)
			}
			if after.State != "SETTLED" || after.CleanupState != "DONE" {
				t.Errorf("cancellation stranded: state=%s cleanup=%s", after.State, after.CleanupState)
			}
			if got := strings.Join(order, ","); got != "start,destroy" {
				t.Errorf("order=%s, want start,destroy", got)
			}
			if got := strings.Join(ops.adapterReleaseOps.order, ","); got != "cordon,drain,remove-node,verify-node-removed,verify-identity,stop,verify-stopped,destroy" {
				t.Errorf("release calls=%s, want one full release", got)
			}
			if runtime.startCalls != 1 || countCalls(runtime.calls, "clone") != 1 {
				t.Errorf("calls=%v", runtime.calls)
			}
		})
	}
}
