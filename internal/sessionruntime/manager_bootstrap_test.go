package sessionruntime

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

type managerBootstrapDriver struct {
	applyCalls   int
	observeCalls []store.SessionBootstrapStage
	applyErr     error
	// applyErrStage limits applyErr to one stage (others succeed).
	applyErrStage store.SessionBootstrapStage
	observeReady  bool
	cancel        context.CancelFunc
}

func (d *managerBootstrapDriver) VerifyIdentity(context.Context, store.SessionRuntimeBinding) error {
	return nil
}
func (d *managerBootstrapDriver) Apply(_ context.Context, _ store.SessionRuntimeBinding, stage store.SessionBootstrapStage) (store.SessionBootstrapEvidence, error) {
	d.applyCalls++
	if d.cancel != nil {
		d.cancel()
	}
	if d.applyErrStage != "" && stage != d.applyErrStage {
		return store.SessionBootstrapEvidence{SHA256: strings.Repeat("a", 64)}, nil
	}
	return store.SessionBootstrapEvidence{SHA256: strings.Repeat("a", 64)}, d.applyErr
}
func (d *managerBootstrapDriver) Observe(_ context.Context, _ store.SessionRuntimeBinding, stage store.SessionBootstrapStage) (store.SessionBootstrapEvidence, bool, error) {
	d.observeCalls = append(d.observeCalls, stage)
	if !d.observeReady {
		return store.SessionBootstrapEvidence{}, false, nil
	}
	return store.SessionBootstrapEvidence{SHA256: strings.Repeat("a", 64)}, true, nil
}

func TestManagerBootstrapCreateAndResume(t *testing.T) {
	t.Parallel()
	runtime := &fakeRuntime{available: true}
	db, manager := setupManager(t, runtime)
	driver := &managerBootstrapDriver{observeReady: true}
	coordinator, err := NewBootstrapCoordinator(db, driver)
	if err != nil {
		t.Fatal(err)
	}
	manager.config.Bootstrap = coordinator
	ctx := context.Background()
	binding, err := manager.Create(ctx, CreateRequest{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"})
	if err != nil || binding.State != "READY" || driver.applyCalls != 9 || len(driver.observeCalls) != 5 || runtime.readyCalls != 0 {
		t.Fatalf("create: state=%s applies=%d observed=%d runtime_ready=%d error=%v", binding.State, driver.applyCalls, len(driver.observeCalls), runtime.readyCalls, err)
	}
	if err := manager.Stop(ctx, "session-a", "epoch-a"); err != nil {
		t.Fatal(err)
	}
	if err := manager.Resume(ctx, "session-a", "epoch-a"); err != nil {
		t.Fatal(err)
	}
	if driver.applyCalls != 9 || len(driver.observeCalls) != 10 || runtime.readyCalls != 0 {
		t.Fatalf("resume replayed bootstrap or skipped readiness: apply=%d observed=%d runtime_ready=%d", driver.applyCalls, len(driver.observeCalls), runtime.readyCalls)
	}
}

func TestManagerBootstrapUnknownCannotReplayOrBecomeReady(t *testing.T) {
	t.Parallel()
	for _, canceled := range []bool{false, true} {
		t.Run(map[bool]string{false: "driver failure", true: "cancellation"}[canceled], func(t *testing.T) {
			runtime := &fakeRuntime{available: true}
			db, manager := setupManager(t, runtime)
			driver := &managerBootstrapDriver{applyErr: errors.New("sensitive upstream value")}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if canceled {
				driver.cancel = cancel
			}
			coordinator, err := NewBootstrapCoordinator(db, driver)
			if err != nil {
				t.Fatal(err)
			}
			manager.config.Bootstrap = coordinator
			_, err = manager.Create(ctx, CreateRequest{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"})
			if !errors.Is(err, ErrOutcomeUnknown) || strings.Contains(err.Error(), "sensitive upstream value") {
				t.Fatalf("unsafe create error: %v", err)
			}
			binding, err := db.GetSessionRuntimeBinding(context.Background(), "session-a", "epoch-a")
			if err != nil || binding.State != "UNKNOWN" {
				t.Fatalf("binding not durable UNKNOWN: %+v error=%v", binding, err)
			}
			if _, err := manager.Reconcile(context.Background(), "session-a", "epoch-a"); err == nil {
				t.Fatal("incomplete bootstrap accepted READY")
			}
			if driver.applyCalls != 1 || runtime.readyCalls != 0 || runtime.cloneCalls != 1 || runtime.startCalls != 1 {
				t.Fatalf("unsafe replay/readiness: apply=%d ready=%d clone=%d start=%d", driver.applyCalls, runtime.readyCalls, runtime.cloneCalls, runtime.startCalls)
			}
		})
	}
}

func TestManagerBootstrapRejectsBindingReadyWhenStageReadbackFails(t *testing.T) {
	t.Parallel()
	runtime := &fakeRuntime{available: true}
	db, manager := setupManager(t, runtime)
	driver := &managerBootstrapDriver{}
	coordinator, err := NewBootstrapCoordinator(db, driver)
	if err != nil {
		t.Fatal(err)
	}
	manager.config.Bootstrap = coordinator
	binding, err := manager.Create(context.Background(), CreateRequest{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"})
	if !errors.Is(err, ErrOutcomeUnknown) || binding.State != "UNKNOWN" || driver.applyCalls != 9 || len(driver.observeCalls) != 1 || runtime.readyCalls != 0 {
		t.Fatalf("bootstrap completion bypassed read-only readiness: binding=%+v applies=%d observed=%d runtime_ready=%d error=%v", binding, driver.applyCalls, len(driver.observeCalls), runtime.readyCalls, err)
	}
}

func TestManagerBootstrapResumeMissingCheckpointsFailsClosed(t *testing.T) {
	t.Parallel()
	runtime := &fakeRuntime{available: true}
	db, manager := setupManager(t, runtime)
	ctx := context.Background()
	if _, err := manager.Create(ctx, CreateRequest{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"}); err != nil {
		t.Fatal(err)
	}
	if err := manager.Stop(ctx, "session-a", "epoch-a"); err != nil {
		t.Fatal(err)
	}
	driver := &managerBootstrapDriver{}
	coordinator, err := NewBootstrapCoordinator(db, driver)
	if err != nil {
		t.Fatal(err)
	}
	manager.config.Bootstrap = coordinator
	if err := manager.Resume(ctx, "session-a", "epoch-a"); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("resume error=%v", err)
	}
	binding, err := db.GetSessionRuntimeBinding(ctx, "session-a", "epoch-a")
	if err != nil || binding.State != "UNKNOWN" || driver.applyCalls != 0 || runtime.readyCalls != 1 {
		t.Fatalf("resume bypassed missing checkpoints: binding=%+v applies=%d ready=%d error=%v", binding, driver.applyCalls, runtime.readyCalls, err)
	}
}

func TestManagerRejectsBootstrapFromDifferentStore(t *testing.T) {
	t.Parallel()
	runtime := &fakeRuntime{available: true}
	db, manager := setupManager(t, runtime)
	other, _ := setupManager(t, &fakeRuntime{available: true})
	coordinator, err := NewBootstrapCoordinator(other, &managerBootstrapDriver{})
	if err != nil {
		t.Fatal(err)
	}
	config := manager.config
	config.Bootstrap = coordinator
	if _, err := NewManager(db, runtime, config); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("cross-store bootstrap accepted: %v", err)
	}
}

// A bootstrap interrupted mid-way leaves UNKNOWN/start with only a prefix of
// checkpoints. Reconcile resolves that prefix by observation and records the
// running guest as STARTING; a retry then continues with stages that were
// never claimed, observing (never re-applying) the resolved ones.
func TestManagerBootstrapInterruptedMidwayContinuesAfterReconcile(t *testing.T) {
	t.Parallel()
	for _, verified := range []bool{true, false} {
		t.Run(map[bool]string{true: "stage proven", false: "stage unproven"}[verified], func(t *testing.T) {
			runtime := &fakeRuntime{available: true}
			db, manager := setupManager(t, runtime)
			driver := &managerBootstrapDriver{applyErr: errors.New("console closed"), applyErrStage: store.SessionBootstrapGuestIdentity}
			coordinator, err := NewBootstrapCoordinator(db, driver)
			if err != nil {
				t.Fatal(err)
			}
			manager.config.Bootstrap = coordinator
			ctx := context.Background()
			request := CreateRequest{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"}
			if _, err := manager.Create(ctx, request); !errors.Is(err, ErrOutcomeUnknown) {
				t.Fatalf("Create() error = %v, want unknown outcome", err)
			}
			if driver.applyCalls != 2 {
				t.Fatalf("applies = %d, want isolation and guest_identity only", driver.applyCalls)
			}
			driver.observeReady = verified
			binding, err := manager.Reconcile(ctx, "session-a", "epoch-a")
			if !verified {
				if err == nil || driver.applyCalls != 2 {
					t.Fatalf("Reconcile() = %+v, %v applies=%d; want hold without applying", binding, err, driver.applyCalls)
				}
				if stored, _ := db.GetSessionRuntimeBinding(ctx, "session-a", "epoch-a"); stored.State != "UNKNOWN" {
					t.Fatalf("binding = %+v; want UNKNOWN held", stored)
				}
				return
			}
			if err != nil || binding.State != "STARTING" || driver.applyCalls != 2 {
				t.Fatalf("Reconcile() = %+v, %v applies=%d; want STARTING with nothing applied", binding, err, driver.applyCalls)
			}
			ready, err := manager.Create(ctx, request)
			if err != nil || ready.State != "READY" || driver.applyCalls != 9 || runtime.cloneCalls != 1 || runtime.startCalls != 1 {
				t.Fatalf("Create(retry) = %+v, %v applies=%d clone/start=%d/%d; want READY applying only the 7 unclaimed stages", ready, err, driver.applyCalls, runtime.cloneCalls, runtime.startCalls)
			}
		})
	}
}

func TestBootstrapErrorClassNeverIncludesErrorText(t *testing.T) {
	t.Parallel()
	err := fmt.Errorf("%w: install: %w", errBootstrapGuestIdentityStage, fmt.Errorf("%w: token=secret-value", ErrConsoleHandshake))
	class := bootstrapErrorClass(err)
	if class != "console_handshake,guest_identity_stage" || strings.Contains(class, "secret") {
		t.Fatalf("class = %q; want only the typed class", class)
	}
	if got := bootstrapErrorClass(errors.New("access-token-should-not-appear")); got != "unclassified" {
		t.Fatalf("unknown error class = %q, want unclassified", got)
	}
}

// A generation whose bootstrap is stuck (UNKNOWN/start or STARTING) can be
// stopped so it can be replaced; stopping converges to a definite state and
// replays nothing. A guest already stopped is recorded without a stop call.
func TestStopAcceptsAGenerationWhoseBootstrapIsStuck(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		alreadyStopped bool
	}{{name: "running"}, {name: "already stopped", alreadyStopped: true}} {
		t.Run(tc.name, func(t *testing.T) {
			runtime := &fakeRuntime{available: true}
			db, manager := setupManager(t, runtime)
			driver := &managerBootstrapDriver{applyErr: errors.New("console closed"), applyErrStage: store.SessionBootstrapGuestIdentity}
			coordinator, err := NewBootstrapCoordinator(db, driver)
			if err != nil {
				t.Fatal(err)
			}
			manager.config.Bootstrap = coordinator
			ctx := context.Background()
			created, err := manager.Create(ctx, CreateRequest{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"})
			if !errors.Is(err, ErrOutcomeUnknown) {
				t.Fatalf("Create() error = %v, want unknown outcome", err)
			}
			if tc.alreadyStopped {
				runtime.guests[created.VMID].state = RuntimeStopped
			}
			stops := runtime.stopCalls
			if err := manager.Stop(ctx, "session-a", "epoch-a"); err != nil {
				t.Fatalf("Stop() error = %v", err)
			}
			wantStops := stops + 1

			if runtime.stopCalls != wantStops {
				t.Fatalf("stop calls = %d, want %d", runtime.stopCalls, wantStops)
			}
			binding, err := db.GetSessionRuntimeBinding(ctx, "session-a", "epoch-a")
			if err != nil || binding.State != "STOPPED" {
				t.Fatalf("binding = %+v, %v; want STOPPED", binding, err)
			}
			driver.applyErr, driver.observeReady = nil, true
			replaced, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2")
			if err != nil || replaced.State != "READY" || replaced.Generation != "gen-2" || replaced.VMID == created.VMID {
				t.Fatalf("Replace() = %+v, %v; want READY gen-2 on a new VMID", replaced, err)
			}
		})
	}
}

// Review of a02541b (P1): a Stop that lands between Create recording STARTING
// and its Start taking effect must not finalize STOPPED, or the database says
// STOPPED while the guest runs. The Stop is injected synchronously at the
// instant Start is issued, before it takes effect.
func TestStopCannotFinalizeBeforeAnInflightStart(t *testing.T) {
	t.Parallel()
	runtime := &fakeRuntime{available: true}
	db, manager := setupManager(t, runtime)
	ctx := context.Background()
	var stopErr error
	injected := false
	runtime.onStartCall = func() {
		if injected {
			return
		}
		injected = true
		stopErr = manager.Stop(ctx, "session-a", "epoch-a")
	}
	created, err := manager.Create(ctx, CreateRequest{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"})
	if !injected {
		t.Fatal("Start was never issued")
	}
	if !errors.Is(stopErr, ErrOperationInProgress) || !errors.Is(stopErr, store.ErrSessionRuntimeBindingConflict) {
		t.Fatalf("overlapping Stop() error = %v; want an in-progress conflict", stopErr)
	}
	if err != nil || created.State != "READY" {
		t.Fatalf("Create() = %+v, %v; want the in-flight start to finish READY", created, err)
	}
	binding, err := db.GetSessionRuntimeBinding(ctx, "session-a", "epoch-a")
	if err != nil || binding.State != "READY" || runtime.guests[binding.VMID].state != RuntimeRunning {
		t.Fatalf("binding = %+v, %v; want READY with the guest running, never STOPPED over a running guest", binding, err)
	}
	if err := manager.Stop(ctx, "session-a", "epoch-a"); err != nil {
		t.Fatalf("Stop() after the operation finished = %v", err)
	}
}

// A Start issued before a Controller restart may still be queued in Proxmox
// while the guest looks stopped; Stop must not record STOPPED until no
// Proxmox task is active for the guest.
func TestStopOfStuckGenerationWaitsForActiveProxmoxTask(t *testing.T) {
	t.Parallel()
	runtime := &fakeRuntime{available: true}
	db, manager := setupManager(t, runtime)
	driver := &managerBootstrapDriver{applyErr: errors.New("console closed"), applyErrStage: store.SessionBootstrapGuestIdentity}
	coordinator, err := NewBootstrapCoordinator(db, driver)
	if err != nil {
		t.Fatal(err)
	}
	manager.config.Bootstrap = coordinator
	ctx := context.Background()
	created, err := manager.Create(ctx, CreateRequest{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"})
	if !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("Create() error = %v, want unknown outcome", err)
	}
	runtime.guests[created.VMID].state = RuntimeStopped
	runtime.activeTaskVMIDs = map[int]bool{created.VMID: true}
	if err := manager.Stop(ctx, "session-a", "epoch-a"); !errors.Is(err, ErrReconciliationNeeded) {
		t.Fatalf("Stop() with an active Proxmox task = %v; want reconciliation needed", err)
	}
	if binding, err := db.GetSessionRuntimeBinding(ctx, "session-a", "epoch-a"); err != nil || binding.State == "STOPPED" {
		t.Fatalf("binding = %+v, %v; must not be STOPPED while a Proxmox task is active", binding, err)
	}
	runtime.activeTaskVMIDs = nil
	if err := manager.Stop(ctx, "session-a", "epoch-a"); err != nil {
		t.Fatalf("Stop() once quiescent = %v", err)
	}
	if binding, err := db.GetSessionRuntimeBinding(ctx, "session-a", "epoch-a"); err != nil || binding.State != "STOPPED" {
		t.Fatalf("binding = %+v, %v; want STOPPED", binding, err)
	}
}
