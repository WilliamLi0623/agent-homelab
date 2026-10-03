package sessionruntime

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/WilliamLi0623/codex-homelab/internal/store"
)

type fakeRuntime struct {
	available         bool
	availableErr      error
	availableVMIDs    map[int]bool
	availableCalls    []int
	state             RuntimeState
	cloneErr          error
	startErr          error
	stopErr           error
	deleteErr         error
	deleteTakesEffect bool
	detachErr         error
	detachCalls       int
	observeErr        error
	observeCalls      int
	workspaceMissing  bool
	workspaceErr      error
	onDetach          func()
	onWorkspaceExists func()
	onReady           func()
	onStopCall        func()
	verifyErr         error
	readyErr          error
	readyCalls        int
	workspaceVolumeID string
	cloneCalls        int
	startCalls        int
	stopCalls         int
	deleteCalls       int
	verifyCalls       int
	lastClone         RuntimeRequest
}

func (r *fakeRuntime) TargetAvailable(_ context.Context, vmid int) (bool, error) {
	r.availableCalls = append(r.availableCalls, vmid)
	if r.availableErr != nil {
		return false, r.availableErr
	}
	if r.availableVMIDs != nil {
		return r.availableVMIDs[vmid], nil
	}
	return r.available, nil
}
func (r *fakeRuntime) Clone(_ context.Context, request RuntimeRequest) (string, error) {
	r.cloneCalls++
	r.lastClone = request
	if request.WorkspaceVolumeID != "" {
		r.workspaceVolumeID = request.WorkspaceVolumeID
	} else if r.workspaceVolumeID == "" {
		r.workspaceVolumeID = fmt.Sprintf("pool:subvol-%d-disk-1", request.VMID)
	}
	if r.cloneErr == nil {
		r.state = RuntimeStopped
	}
	if r.cloneErr != nil {
		return "", r.cloneErr
	}
	return r.workspaceVolumeID, nil
}
func (r *fakeRuntime) WorkspaceVolume(context.Context, int) (string, error) {
	return r.workspaceVolumeID, nil
}
func (r *fakeRuntime) DetachWorkspace(_ context.Context, _ int, expected string) error {
	r.detachCalls++
	if r.onDetach != nil {
		r.onDetach()
	}
	if expected != r.workspaceVolumeID {
		return errors.New("workspace volume mismatch")
	}
	return r.detachErr
}
func (r *fakeRuntime) WorkspaceVolumeExists(context.Context, string) (bool, error) {
	if r.onWorkspaceExists != nil {
		r.onWorkspaceExists()
	}
	if r.workspaceErr != nil {
		return false, r.workspaceErr
	}
	return r.workspaceVolumeID != "" && !r.workspaceMissing, nil
}
func (r *fakeRuntime) Start(context.Context, int) error {
	r.startCalls++
	if r.startErr == nil {
		r.state = RuntimeRunning
	}
	return r.startErr
}
func (r *fakeRuntime) Stop(context.Context, int) error {
	r.stopCalls++
	if r.onStopCall != nil {
		r.onStopCall()
	}
	if r.stopErr == nil {
		r.state = RuntimeStopped
	}
	return r.stopErr
}
func (r *fakeRuntime) Observe(context.Context, int) (RuntimeState, error) {
	r.observeCalls++
	if r.observeErr != nil {
		return RuntimeUnknown, r.observeErr
	}
	return r.state, nil
}
func (r *fakeRuntime) VerifyIdentity(context.Context, store.SessionRuntimeBinding) error {
	r.verifyCalls++
	return r.verifyErr
}
func (r *fakeRuntime) CheckReady(context.Context, store.SessionRuntimeBinding) error {
	r.readyCalls++
	if r.onReady != nil {
		r.onReady()
	}
	return r.readyErr
}
func (r *fakeRuntime) Delete(context.Context, int) error {
	r.deleteCalls++
	if r.deleteErr == nil || r.deleteTakesEffect {
		r.state = RuntimeMissing
	}
	return r.deleteErr
}

type gatedTargetRuntime struct {
	*fakeRuntime
	mu      sync.Mutex
	calls   []int
	arrived chan struct{}
	release chan struct{}
	once    sync.Once
}

func (r *gatedTargetRuntime) TargetAvailable(_ context.Context, vmid int) (bool, error) {
	r.mu.Lock()
	r.calls = append(r.calls, vmid)
	callCount := len(r.calls)
	r.mu.Unlock()
	if callCount <= 2 {
		r.arrived <- struct{}{}
		if callCount == 2 {
			r.once.Do(func() { close(r.release) })
		}
		<-r.release
	}
	return true, nil
}

func setupManager(t *testing.T, runtime Runtime) (*store.Store, *Manager) {
	t.Helper()
	return setupManagerAt(t, filepath.Join(t.TempDir(), "sessions.sqlite"), runtime)
}

func setupManagerAt(t *testing.T, path string, runtime Runtime) (*store.Store, *Manager) {
	t.Helper()
	db, err := store.Open(path)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := time.Now().UTC()
	if err := db.CreateSession(context.Background(), store.Session{ID: "session-a", Title: "A", State: "READY", PreferredBackend: "codex-a", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}
	if err := db.CreateSessionEpoch(context.Background(), store.SessionEpoch{ID: "epoch-a", SessionID: "session-a", Sequence: 1, Backend: "codex-a", IdentityID: "identity-a", State: "ACTIVE", StartedAt: now}); err != nil {
		t.Fatalf("CreateSessionEpoch() error = %v", err)
	}
	manager, err := NewManager(db, runtime, Config{TemplateVMID: 3900, SystemStorage: "local", WorkspaceStorage: "pool", WorkspaceSizeGiB: 32})
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	return db, manager
}

func TestCreateStopResumeDeleteSessionRuntimeLifecycle(t *testing.T) {
	runtime := &fakeRuntime{available: true, state: RuntimeMissing}
	db, manager := setupManager(t, runtime)
	ctx := context.Background()
	binding, err := manager.Create(ctx, CreateRequest{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if binding.State != "READY" || binding.VMID != store.SessionVMIDMin || runtime.lastClone.TemplateVMID != 3900 || runtime.lastClone.SystemStorage != "local" {
		t.Fatalf("created binding=%+v clone=%+v, want ready Session runtime on reserved VMID and SSD template config", binding, runtime.lastClone)
	}
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-1"); !errors.Is(err, ErrInvalidConfig) || runtime.deleteCalls != 0 {
		t.Fatalf("Replace() with reused generation error=%v delete_calls=%d; want validation before mutation", err, runtime.deleteCalls)
	}
	if err := manager.Stop(ctx, "session-a", "epoch-a"); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	if err := manager.Resume(ctx, "session-a", "epoch-a"); err != nil {
		t.Fatalf("Resume() error = %v", err)
	}
	replaced, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2")
	if err != nil {
		t.Fatalf("Replace() error = %v", err)
	}
	if replaced.State != "READY" || replaced.PendingOperation != "" || replaced.Generation != "gen-2" || replaced.VMID < store.SessionVMIDMin || replaced.VMID > store.SessionVMIDMax {
		t.Fatalf("replacement binding = %+v, want ready new generation in Session VMID range", replaced)
	}
	history, err := db.ListSessionRuntimeBindingHistory(ctx, "session-a", "epoch-a")
	if err != nil {
		t.Fatalf("read replaced runtime history: %v", err)
	}
	if len(history) != 1 || history[0].Generation != "gen-1" {
		t.Fatalf("archived generations = %+v, want only gen-1", history)
	}
	if err := manager.Stop(ctx, "session-a", "epoch-a"); err != nil {
		t.Fatalf("Stop(before delete) error = %v", err)
	}
	if err := manager.Delete(ctx, "session-a", "epoch-a"); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	got, err := db.GetSessionRuntimeBinding(ctx, "session-a", "epoch-a")
	if err != nil || got.State != "DELETED" || got.PendingOperation != "" {
		t.Fatalf("deleted binding=%+v error=%v, want DELETED with no pending operation", got, err)
	}
	if runtime.cloneCalls != 2 || runtime.startCalls != 3 || runtime.stopCalls != 3 || runtime.verifyCalls != 8 || runtime.deleteCalls != 2 {
		t.Fatalf("runtime calls clone/start/stop/verify/delete=%d/%d/%d/%d/%d", runtime.cloneCalls, runtime.startCalls, runtime.stopCalls, runtime.verifyCalls, runtime.deleteCalls)
	}
}

func TestCreateSkipsGloballyOccupiedSessionVMIDsWithoutPersistingBindings(t *testing.T) {
	runtime := &fakeRuntime{availableVMIDs: map[int]bool{4002: true}}
	db, manager := setupManager(t, runtime)

	binding, err := manager.Create(context.Background(), CreateRequest{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if binding.VMID != 4002 || binding.State != "READY" {
		t.Fatalf("Create() binding = %+v, want READY on first globally available Session VMID 4002", binding)
	}
	if got := fmt.Sprint(runtime.availableCalls); got != "[4000 4001 4002]" {
		t.Fatalf("TargetAvailable() candidates = %s, want [4000 4001 4002]", got)
	}
	if runtime.cloneCalls != 1 || runtime.lastClone.VMID != 4002 {
		t.Fatalf("Clone() calls=%d VMID=%d, want exactly one clone for 4002", runtime.cloneCalls, runtime.lastClone.VMID)
	}
	for _, vmid := range []int{4000, 4001} {
		if _, err := db.GetSessionRuntimeBindingByVMID(context.Background(), vmid); !errors.Is(err, store.ErrSessionRuntimeBindingNotFound) {
			t.Fatalf("skipped VMID %d has binding error=%v, want no persisted reservation", vmid, err)
		}
	}
}

func TestCreateStopsOnUnknownVMIDAvailabilityWithoutTryingAnotherCandidate(t *testing.T) {
	preflightErr := errors.New("Proxmox preflight unavailable")
	runtime := &fakeRuntime{availableErr: preflightErr}
	db, manager := setupManager(t, runtime)

	binding, err := manager.Create(context.Background(), CreateRequest{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"})
	if !errors.Is(err, preflightErr) || binding.State != "" || binding.VMID != 0 {
		t.Fatalf("Create() binding=%+v error=%v, want preflight error before reservation", binding, err)
	}
	if got := fmt.Sprint(runtime.availableCalls); got != "[4000]" || runtime.cloneCalls != 0 {
		t.Fatalf("preflight calls=%s clone calls=%d, want only 4000 and no clone", got, runtime.cloneCalls)
	}
	if _, err := db.GetSessionRuntimeBinding(context.Background(), "session-a", "epoch-a"); !errors.Is(err, store.ErrSessionRuntimeBindingNotFound) {
		t.Fatalf("unknown preflight left a Session binding: error=%v", err)
	}
}

func TestCreateRetryReturnsExistingReadyBindingWithoutRescanningOrCloning(t *testing.T) {
	runtime := &fakeRuntime{available: true}
	db, manager := setupManager(t, runtime)
	request := CreateRequest{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"}

	first, err := manager.Create(context.Background(), request)
	if err != nil || first.State != "READY" {
		t.Fatalf("first Create() = %+v, %v; want READY", first, err)
	}
	probesAfterFirst, clonesAfterFirst := len(runtime.availableCalls), runtime.cloneCalls
	second, err := manager.Create(context.Background(), request)
	if err != nil || second.ID != first.ID || second.VMID != first.VMID || second.Generation != first.Generation || second.State != "READY" {
		t.Fatalf("retry Create() = %+v, %v; want same terminal READY binding %+v", second, err, first)
	}
	if len(runtime.availableCalls) != probesAfterFirst || runtime.cloneCalls != clonesAfterFirst || runtime.cloneCalls != 1 {
		t.Fatalf("retry changed probes/clones: probes=%v clones=%d; want no new probe and one total clone", runtime.availableCalls, runtime.cloneCalls)
	}
	stored, err := db.GetSessionRuntimeBinding(context.Background(), request.SessionID, request.EpochID)
	if err != nil || stored.ID != request.ID || stored.State != "READY" {
		t.Fatalf("stored binding after retry=%+v error=%v", stored, err)
	}
}

func TestCreateRejectsInvalidRequestBeforeProbingVMIDs(t *testing.T) {
	runtime := &fakeRuntime{available: false}
	_, manager := setupManager(t, runtime)
	_, err := manager.Create(context.Background(), CreateRequest{SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"})
	if !errors.Is(err, store.ErrSessionRuntimeBindingInvalid) {
		t.Fatalf("Create() error=%v, want invalid request", err)
	}
	if len(runtime.availableCalls) != 0 || runtime.cloneCalls != 0 {
		t.Fatalf("invalid request caused probes/clones=%v/%d, want none", runtime.availableCalls, runtime.cloneCalls)
	}
}

func TestCreateRetryRejectsMismatchedImmutableRequestIdentity(t *testing.T) {
	for _, tc := range []struct {
		name    string
		request CreateRequest
	}{
		{name: "binding ID", request: CreateRequest{ID: "other-binding", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"}},
		{name: "generation", request: CreateRequest{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtime := &fakeRuntime{available: true}
			_, manager := setupManager(t, runtime)
			original := CreateRequest{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"}
			if _, err := manager.Create(context.Background(), original); err != nil {
				t.Fatalf("initial Create(): %v", err)
			}
			probesAfterCreate := len(runtime.availableCalls)
			if _, err := manager.Create(context.Background(), tc.request); !errors.Is(err, store.ErrSessionRuntimeBindingConflict) {
				t.Fatalf("mismatched retry error=%v, want binding conflict", err)
			}
			if len(runtime.availableCalls) != probesAfterCreate || runtime.cloneCalls != 1 {
				t.Fatalf("mismatched retry caused probes/clones=%v/%d; want no new probe and one clone", runtime.availableCalls, runtime.cloneCalls)
			}
		})
	}
}

func TestCreateRetryFailsClosedForExistingAllocatingOrUnknownBinding(t *testing.T) {
	for _, state := range []string{"ALLOCATING", "UNKNOWN"} {
		t.Run(state, func(t *testing.T) {
			runtime := &fakeRuntime{available: true}
			db, manager := setupManager(t, runtime)
			now := time.Now().UTC()
			binding, err := db.AllocateSessionRuntimeBinding(context.Background(), store.SessionRuntimeBinding{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1", State: "ALLOCATING", CreatedAt: now, UpdatedAt: now})
			if err != nil {
				t.Fatalf("AllocateSessionRuntimeBinding(): %v", err)
			}
			if state == "UNKNOWN" {
				if err := db.UpdateSessionRuntimeBindingState(context.Background(), binding.ID, "ALLOCATING", "UNKNOWN", "", now.Add(time.Second)); err != nil {
					t.Fatalf("set UNKNOWN: %v", err)
				}
			}
			request := CreateRequest{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"}
			if _, err := manager.Create(context.Background(), request); !errors.Is(err, store.ErrSessionRuntimeBindingConflict) {
				t.Fatalf("Create() over existing %s binding error=%v, want fail-closed conflict", state, err)
			}
			if len(runtime.availableCalls) != 0 || runtime.cloneCalls != 0 {
				t.Fatalf("existing %s binding caused probes/clones=%v/%d, want none", state, runtime.availableCalls, runtime.cloneCalls)
			}
		})
	}
}

func TestConcurrentSameEpochCreatesObserveExistingBindingInsteadOfScanningAnotherVMID(t *testing.T) {
	baseRuntime := &fakeRuntime{available: true}
	runtime := &gatedTargetRuntime{fakeRuntime: baseRuntime, arrived: make(chan struct{}, 2), release: make(chan struct{})}
	db, manager := setupManager(t, runtime)
	secondManager, err := NewManager(db, runtime, Config{TemplateVMID: 3900, SystemStorage: "local", WorkspaceStorage: "pool", WorkspaceSizeGiB: 32})
	if err != nil {
		t.Fatalf("NewManager(second): %v", err)
	}
	request := CreateRequest{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"}
	type result struct {
		binding store.SessionRuntimeBinding
		err     error
	}
	results := make(chan result, 2)
	for _, current := range []*Manager{manager, secondManager} {
		go func(current *Manager) {
			binding, err := current.Create(context.Background(), request)
			results <- result{binding: binding, err: err}
		}(current)
	}
	first, second := <-results, <-results
	for _, got := range []result{first, second} {
		if got.binding.ID != request.ID || got.binding.SessionID != request.SessionID || got.binding.EpochID != request.EpochID || got.binding.Generation != request.Generation {
			t.Errorf("concurrent Create() returned binding=%+v, want the shared immutable request identity", got.binding)
		}
		if got.err != nil && !errors.Is(got.err, store.ErrSessionRuntimeBindingConflict) {
			t.Errorf("concurrent Create() error=%v, want success or fail-closed existing-binding conflict", got.err)
		}
	}
	runtime.mu.Lock()
	calls := append([]int(nil), runtime.calls...)
	runtime.mu.Unlock()
	if fmt.Sprint(calls) != "[4000 4000]" || baseRuntime.cloneCalls != 1 {
		t.Fatalf("candidate probes=%v clone calls=%d, want two probes of 4000 and exactly one clone", calls, baseRuntime.cloneCalls)
	}
	stored, err := db.GetSessionRuntimeBinding(context.Background(), request.SessionID, request.EpochID)
	if err != nil || stored.ID != request.ID || stored.State != "READY" {
		t.Fatalf("final concurrent binding=%+v error=%v, want one READY binding", stored, err)
	}
}

// Removing the runtime-readiness check must never promote a merely running
// container to READY. Persist uncertainty without replaying its start request.
func TestCreateRunningSessionWaitsForRuntimeReadiness(t *testing.T) {
	runtime := &fakeRuntime{available: true, readyErr: ErrRuntimeNotReady}
	db, manager := setupManager(t, runtime)
	ctx := context.Background()
	binding, err := manager.Create(ctx, CreateRequest{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"})
	if !errors.Is(err, ErrOutcomeUnknown) || binding.State != "UNKNOWN" || binding.PendingOperation != "start" {
		t.Fatalf("Create() binding=%+v error=%v, want UNKNOWN start rather than READY", binding, err)
	}
	stored, err := db.GetSessionRuntimeBinding(ctx, "session-a", "epoch-a")
	if err != nil || stored.State != "UNKNOWN" || runtime.readyCalls != 1 {
		t.Fatalf("stored=%+v error=%v readiness checks=%d", stored, err, runtime.readyCalls)
	}
	if _, err := manager.Reconcile(ctx, "session-a", "epoch-a"); !errors.Is(err, ErrRuntimeNotReady) {
		t.Fatalf("Reconcile(unready) error=%v, want readiness rejection", err)
	}
	runtime.readyErr = nil
	binding, err = manager.Reconcile(ctx, "session-a", "epoch-a")
	if err != nil || binding.State != "READY" || runtime.cloneCalls != 1 || runtime.startCalls != 1 {
		t.Fatalf("Reconcile(ready) binding=%+v error=%v clone/start=%d/%d", binding, err, runtime.cloneCalls, runtime.startCalls)
	}
}

func TestResumeRunningSessionWaitsForRuntimeReadiness(t *testing.T) {
	runtime := &fakeRuntime{available: true}
	db, manager := setupManager(t, runtime)
	ctx := context.Background()
	if _, err := manager.Create(ctx, CreateRequest{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"}); err != nil {
		t.Fatal(err)
	}
	if err := manager.Stop(ctx, "session-a", "epoch-a"); err != nil {
		t.Fatal(err)
	}
	runtime.readyErr = ErrRuntimeNotReady
	if err := manager.Resume(ctx, "session-a", "epoch-a"); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("Resume() error=%v, want UNKNOWN", err)
	}
	binding, err := db.GetSessionRuntimeBinding(ctx, "session-a", "epoch-a")
	if err != nil || binding.State != "UNKNOWN" || binding.PendingOperation != "start" {
		t.Fatalf("resumed binding=%+v error=%v, want UNKNOWN start", binding, err)
	}
}

func TestReconcileRunningSessionRequiresReadinessForEveryPendingOperation(t *testing.T) {
	for _, pending := range []string{"create", "start", "stop"} {
		t.Run(pending, func(t *testing.T) {
			runtime := &fakeRuntime{available: true, state: RuntimeRunning, readyErr: ErrRuntimeNotReady, workspaceVolumeID: "pool:subvol-4000-disk-1"}
			db, manager := setupManager(t, runtime)
			ctx := context.Background()
			now := time.Now().UTC()
			_, err := db.AllocateSessionRuntimeBinding(ctx, store.SessionRuntimeBinding{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1", State: "ALLOCATING", CreatedAt: now, UpdatedAt: now})
			if err != nil {
				t.Fatal(err)
			}
			states := []string{"ALLOCATING", "CREATING"}
			if pending != "create" {
				states = append(states, "STARTING")
			}
			if pending == "stop" {
				states = append(states, "READY", "STOPPING")
			}
			states = append(states, "UNKNOWN")
			for i := 1; i < len(states); i++ {
				if err := db.UpdateSessionRuntimeBindingState(ctx, "binding-a", states[i-1], states[i], "", now); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := manager.Reconcile(ctx, "session-a", "epoch-a"); !errors.Is(err, ErrRuntimeNotReady) {
				t.Fatalf("Reconcile() error=%v, want readiness rejection", err)
			}
			binding, err := db.GetSessionRuntimeBinding(ctx, "session-a", "epoch-a")
			if err != nil || binding.State != "UNKNOWN" || binding.PendingOperation != pending || runtime.startCalls != 0 || runtime.cloneCalls != 0 || runtime.stopCalls != 0 {
				t.Fatalf("binding=%+v error=%v; reconciliation must retain UNKNOWN without mutation", binding, err)
			}
		})
	}
}

func TestUnknownCreateIsReconciledByObservationWithoutRetry(t *testing.T) {
	runtime := &fakeRuntime{available: true, cloneErr: ErrOutcomeUnknown, state: RuntimeMissing}
	db, manager := setupManager(t, runtime)
	ctx := context.Background()
	_, err := manager.Create(ctx, CreateRequest{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"})
	if !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("Create() error = %v, want unknown outcome", err)
	}
	binding, err := db.GetSessionRuntimeBinding(ctx, "session-a", "epoch-a")
	if err != nil || binding.State != "UNKNOWN" || binding.PendingOperation != "create" {
		t.Fatalf("persisted ambiguous create=%+v error=%v", binding, err)
	}
	if _, err := manager.Reconcile(ctx, "session-a", "epoch-a"); !errors.Is(err, ErrReconciliationNeeded) {
		t.Fatalf("Reconcile() error = %v, want fail-closed result for missing ambiguous create", err)
	}
	if runtime.cloneCalls != 1 {
		t.Fatalf("clone was retried %d times, want exactly one request", runtime.cloneCalls)
	}
}

func TestUnknownCreateWithMatchingStoppedLXCReconcilesWithoutCloningAgain(t *testing.T) {
	runtime := &fakeRuntime{available: true, cloneErr: ErrOutcomeUnknown, state: RuntimeStopped}
	_, manager := setupManager(t, runtime)
	ctx := context.Background()
	_, err := manager.Create(ctx, CreateRequest{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"})
	if !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("Create() error = %v, want unknown outcome", err)
	}
	binding, err := manager.Reconcile(ctx, "session-a", "epoch-a")
	if err != nil || binding.State != "STOPPED" {
		t.Fatalf("Reconcile() binding=%+v error=%v, want verified STOPPED runtime", binding, err)
	}
	if runtime.cloneCalls != 1 || runtime.verifyCalls != 1 {
		t.Fatalf("clone/identity calls = %d/%d, want 1/1", runtime.cloneCalls, runtime.verifyCalls)
	}
}

func TestExhaustedOccupiedSessionVMIDRangeDoesNotPersistBinding(t *testing.T) {
	runtime := &fakeRuntime{available: false, state: RuntimeRunning}
	db, manager := setupManager(t, runtime)
	_, err := manager.Create(context.Background(), CreateRequest{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"})
	if !errors.Is(err, store.ErrSessionRuntimeBindingConflict) {
		t.Fatalf("Create() error = %v, want exhausted Session VMID range", err)
	}
	if runtime.cloneCalls != 0 {
		t.Fatalf("Clone() calls = %d, want none when all VMIDs are occupied", runtime.cloneCalls)
	}
	if _, getErr := db.GetSessionRuntimeBinding(context.Background(), "session-a", "epoch-a"); !errors.Is(getErr, store.ErrSessionRuntimeBindingNotFound) {
		t.Fatalf("exhausted search left a binding, lookup error = %v", getErr)
	}
}

func TestStopRefusesRuntimeWhenOwnershipIdentityDoesNotMatch(t *testing.T) {
	runtime := &fakeRuntime{available: true, state: RuntimeRunning}
	db, manager := setupManager(t, runtime)
	ctx := context.Background()
	if _, err := manager.Create(ctx, CreateRequest{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"}); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	runtime.verifyErr = errors.New("foreign owner")
	if err := manager.Stop(ctx, "session-a", "epoch-a"); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("Stop() error = %v, want fail-closed UNKNOWN", err)
	}
	if runtime.stopCalls != 0 {
		t.Fatalf("Stop() external calls = %d, want zero when identity check fails", runtime.stopCalls)
	}
	binding, err := db.GetSessionRuntimeBinding(ctx, "session-a", "epoch-a")
	if err != nil || binding.State != "UNKNOWN" || binding.PendingOperation != "stop" {
		t.Fatalf("persisted identity mismatch binding=%+v error=%v", binding, err)
	}
}

func TestAmbiguousDeleteReconcilesMissingRuntimeWithoutRetry(t *testing.T) {
	runtime := &fakeRuntime{available: true, state: RuntimeMissing}
	db, manager := setupManager(t, runtime)
	ctx := context.Background()
	if _, err := manager.Create(ctx, CreateRequest{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"}); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if err := manager.Stop(ctx, "session-a", "epoch-a"); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	runtime.deleteErr = ErrOutcomeUnknown
	if err := manager.Delete(ctx, "session-a", "epoch-a"); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("Delete() error = %v, want unknown outcome", err)
	}
	runtime.state = RuntimeMissing
	binding, err := manager.Reconcile(ctx, "session-a", "epoch-a")
	if err != nil || binding.State != "DELETED" {
		t.Fatalf("Reconcile() binding=%+v error=%v, want DELETED", binding, err)
	}
	if runtime.deleteCalls != 1 {
		t.Fatalf("Delete() external calls = %d, want one without retry", runtime.deleteCalls)
	}
	history, err := db.ListSessionRuntimeBindingHistory(ctx, "session-a", "epoch-a")
	if err != nil || len(history) != 1 || history[0].VMID != binding.VMID {
		t.Fatalf("deleted generation history=%+v error=%v", history, err)
	}
}

func TestNewManagerRejectsNonSessionTemplateOrMissingSSDStorage(t *testing.T) {
	runtime := &fakeRuntime{}
	db, _ := setupManager(t, runtime)
	if _, err := NewManager(db, runtime, Config{TemplateVMID: 3004, SystemStorage: "local"}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("worker template accepted: %v", err)
	}
	if _, err := NewManager(db, runtime, Config{TemplateVMID: 3900}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("missing system storage accepted: %v", err)
	}
	if _, err := NewManager(db, runtime, Config{TemplateVMID: 3900, SystemStorage: "pool"}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("HDD pool accepted for Session system disk: %v", err)
	}
	if _, err := NewManager(db, runtime, Config{TemplateVMID: 3900, SystemStorage: "local", WorkspaceStorage: "local", WorkspaceSizeGiB: 32}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("SSD system storage accepted for Session workspace disk: %v", err)
	}
}

// reopenManager simulates a Controller restart: a fresh SQLite handle and
// Manager over the same database file and the same (unchanged) Proxmox state.
func reopenManager(t *testing.T, path string, runtime Runtime) (*store.Store, *Manager) {
	t.Helper()
	db, err := store.Open(path)
	if err != nil {
		t.Fatalf("reopen Store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	manager, err := NewManager(db, runtime, Config{TemplateVMID: 3900, SystemStorage: "local", WorkspaceStorage: "pool", WorkspaceSizeGiB: 32})
	if err != nil {
		t.Fatalf("NewManager(after restart): %v", err)
	}
	return db, manager
}

func createReadyRuntime(t *testing.T, manager *Manager) store.SessionRuntimeBinding {
	t.Helper()
	binding, err := manager.Create(context.Background(), CreateRequest{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"})
	if err != nil || binding.State != "READY" {
		t.Fatalf("Create() = %+v, %v; want READY", binding, err)
	}
	return binding
}

type runtimeCalls struct{ clone, start, stop, detach, del, verify, available int }

func (r *fakeRuntime) calls() runtimeCalls {
	return runtimeCalls{clone: r.cloneCalls, start: r.startCalls, stop: r.stopCalls, detach: r.detachCalls, del: r.deleteCalls, verify: r.verifyCalls, available: len(r.availableCalls)}
}

func TestReplaceAmbiguousDeleteSurvivesRestartAndCompletesExactTarget(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "sessions.sqlite")
	runtime := &fakeRuntime{available: true}
	db, manager := setupManagerAt(t, path, runtime)
	original := createReadyRuntime(t, manager)
	workspace := runtime.workspaceVolumeID

	// The guest is really deleted, but the acknowledgement is lost.
	runtime.deleteErr, runtime.deleteTakesEffect = ErrOutcomeUnknown, true
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("Replace() error = %v, want unknown outcome", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close Store before restart: %v", err)
	}
	runtime.deleteErr, runtime.deleteTakesEffect = nil, false
	db, manager = reopenManager(t, path, runtime)
	persisted, err := db.GetSessionRuntimeBinding(ctx, "session-a", "epoch-a")
	if err != nil || persisted.State != "UNKNOWN" || persisted.PendingOperation != "replace" || persisted.Generation != "gen-1" {
		t.Fatalf("persisted binding after restart = %+v, %v; want UNKNOWN replace of gen-1", persisted, err)
	}
	before := runtime.calls()
	reconciled, err := manager.Reconcile(ctx, "session-a", "epoch-a")
	if err != nil || reconciled.State != "ALLOCATING" || reconciled.Generation != "gen-2" || reconciled.VMID != original.VMID {
		t.Fatalf("Reconcile() = %+v, %v; want gen-2 prepared on VMID %d", reconciled, err, original.VMID)
	}
	if after := runtime.calls(); after != before {
		t.Fatalf("Reconcile() issued runtime calls %+v -> %+v; want observation only", before, after)
	}
	replaced, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2")
	if err != nil || replaced.State != "READY" || replaced.Generation != "gen-2" || replaced.VMID != original.VMID || replaced.ID != original.ID {
		t.Fatalf("Replace(retry) = %+v, %v; want READY gen-2 on VMID %d", replaced, err, original.VMID)
	}
	if runtime.deleteCalls != 1 || runtime.detachCalls != 1 || runtime.cloneCalls != 2 {
		t.Fatalf("detach/delete/clone = %d/%d/%d, want 1/1/2 (no replay; one clone per generation)", runtime.detachCalls, runtime.deleteCalls, runtime.cloneCalls)
	}
	if runtime.lastClone.WorkspaceVolumeID != workspace || runtime.lastClone.Generation != "gen-2" || runtime.lastClone.VMID != original.VMID {
		t.Fatalf("replacement clone = %+v, want workspace %q reattached on VMID %d", runtime.lastClone, workspace, original.VMID)
	}
	session, err := db.GetSession(ctx, "session-a")
	if err != nil || session.WorkspaceVolumeID != workspace {
		t.Fatalf("Session workspace = %q, %v; want retained %q", session.WorkspaceVolumeID, err, workspace)
	}
	history, err := db.ListSessionRuntimeBindingHistory(ctx, "session-a", "epoch-a")
	if err != nil || len(history) != 1 || history[0].Generation != "gen-1" || history[0].VMID != original.VMID {
		t.Fatalf("history = %+v, %v; want exactly one archived gen-1", history, err)
	}
}

func TestReplacePersistsIntentBeforeDetachAndDelete(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "sessions.sqlite")
	runtime := &fakeRuntime{available: true}
	_, manager := setupManagerAt(t, path, runtime)
	createReadyRuntime(t, manager)
	// An independent SQLite handle stands in for a restarted Controller that
	// reads the database at the instant the external side effect is issued.
	observer, err := store.Open(path)
	if err != nil {
		t.Fatalf("open observer Store: %v", err)
	}
	t.Cleanup(func() { _ = observer.Close() })
	assertDurableIntent := func(step string) {
		binding, err := observer.GetSessionRuntimeBinding(ctx, "session-a", "epoch-a")
		if err != nil || binding.State != "REPLACING" || binding.PendingOperation != "replace" || binding.Generation != "gen-1" {
			t.Errorf("binding at %s = %+v, %v; want durable REPLACING of gen-1", step, binding, err)
		}
		intent, err := observer.GetPendingSessionRuntimeReplacement(ctx, binding.ID)
		if err != nil || intent.TargetGeneration != "gen-2" || intent.SourceGeneration != "gen-1" || intent.VMID != binding.VMID || intent.WorkspaceVolumeID != runtime.workspaceVolumeID {
			t.Errorf("intent at %s = %+v, %v; want exact gen-1 -> gen-2", step, intent, err)
		}
	}
	runtime.onDetach = func() { assertDurableIntent("detach") }
	runtime.deleteErr = nil
	deleteSeen := false
	runtime.onWorkspaceExists = func() {
		if !deleteSeen {
			deleteSeen = true
			assertDurableIntent("post-delete observation")
		}
	}
	if replaced, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); err != nil || replaced.State != "READY" || replaced.Generation != "gen-2" {
		t.Fatalf("Replace() = %+v, %v; want READY gen-2", replaced, err)
	}
	if runtime.detachCalls != 1 || runtime.deleteCalls != 1 || !deleteSeen {
		t.Fatalf("detach/delete calls = %d/%d (post-delete observed %t), want 1/1", runtime.detachCalls, runtime.deleteCalls, deleteSeen)
	}
}

func TestReplaceAmbiguousDeleteWithGuestPresentNeverReplaysDelete(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "sessions.sqlite")
	runtime := &fakeRuntime{available: true}
	db, manager := setupManagerAt(t, path, runtime)
	createReadyRuntime(t, manager)
	runtime.deleteErr = ErrOutcomeUnknown // lost request: the old guest still exists
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("Replace() error = %v, want unknown outcome", err)
	}
	_ = db.Close()
	runtime.deleteErr = nil
	db, manager = reopenManager(t, path, runtime)
	before := runtime.calls()
	if _, err := manager.Reconcile(ctx, "session-a", "epoch-a"); !errors.Is(err, ErrReconciliationNeeded) {
		t.Fatalf("Reconcile() error = %v, want reconciliation needed", err)
	}
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, ErrReconciliationNeeded) {
		t.Fatalf("Replace(retry) error = %v, want reconciliation needed", err)
	}
	if after := runtime.calls(); after != before {
		t.Fatalf("runtime calls %+v -> %+v; want no detach/delete/clone replay", before, after)
	}
	binding, err := db.GetSessionRuntimeBinding(ctx, "session-a", "epoch-a")
	if err != nil || binding.State != "UNKNOWN" || binding.PendingOperation != "replace" || binding.Generation != "gen-1" {
		t.Fatalf("binding = %+v, %v; want retained UNKNOWN replace of gen-1", binding, err)
	}
	if intent, err := db.GetPendingSessionRuntimeReplacement(ctx, binding.ID); err != nil || intent.TargetGeneration != "gen-2" {
		t.Fatalf("pending intent = %+v, %v; want retained gen-2 target", intent, err)
	}
}

func TestReplaceReconciliationNeverAdvancesWithoutProof(t *testing.T) {
	for _, tc := range []struct {
		name   string
		inject func(*fakeRuntime)
	}{
		{name: "PVE observation failure", inject: func(r *fakeRuntime) { r.observeErr = errors.New("PVE API unavailable") }},
		{name: "workspace volume missing", inject: func(r *fakeRuntime) { r.workspaceMissing = true }},
		{name: "workspace lookup failure", inject: func(r *fakeRuntime) { r.workspaceErr = errors.New("storage API unavailable") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			runtime := &fakeRuntime{available: true}
			db, manager := setupManager(t, runtime)
			createReadyRuntime(t, manager)
			runtime.deleteErr, runtime.deleteTakesEffect = ErrOutcomeUnknown, true
			if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, ErrOutcomeUnknown) {
				t.Fatalf("Replace() error = %v, want unknown outcome", err)
			}
			runtime.deleteErr, runtime.deleteTakesEffect = nil, false
			tc.inject(runtime)
			before := runtime.calls()
			if _, err := manager.Reconcile(ctx, "session-a", "epoch-a"); err == nil {
				t.Fatal("Reconcile() succeeded without proof")
			}
			if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); err == nil {
				t.Fatal("Replace(retry) succeeded without proof")
			}
			if after := runtime.calls(); after != before {
				t.Fatalf("runtime calls %+v -> %+v; want observation only", before, after)
			}
			binding, err := db.GetSessionRuntimeBinding(ctx, "session-a", "epoch-a")
			if err != nil || binding.State != "UNKNOWN" || binding.PendingOperation != "replace" || binding.Generation != "gen-1" {
				t.Fatalf("binding = %+v, %v; want retained UNKNOWN replace of gen-1", binding, err)
			}
			if history, _ := db.ListSessionRuntimeBindingHistory(ctx, "session-a", "epoch-a"); len(history) != 0 {
				t.Fatalf("history = %+v; want source generation not archived", history)
			}
		})
	}
}

func TestReplaceIdentityMismatchStopsBeforeDetachOrDelete(t *testing.T) {
	ctx := context.Background()
	runtime := &fakeRuntime{available: true}
	db, manager := setupManager(t, runtime)
	createReadyRuntime(t, manager)
	if err := manager.Stop(ctx, "session-a", "epoch-a"); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	runtime.verifyErr = errors.New("foreign owner")
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("Replace() error = %v, want fail-closed UNKNOWN", err)
	}
	if runtime.detachCalls != 0 || runtime.deleteCalls != 0 {
		t.Fatalf("detach/delete = %d/%d after identity mismatch, want 0/0", runtime.detachCalls, runtime.deleteCalls)
	}
	// The guest still exists, so nothing proves the replacement may advance.
	if _, err := manager.Reconcile(ctx, "session-a", "epoch-a"); !errors.Is(err, ErrReconciliationNeeded) {
		t.Fatalf("Reconcile() error = %v, want reconciliation needed", err)
	}
	binding, err := db.GetSessionRuntimeBinding(ctx, "session-a", "epoch-a")
	if err != nil || binding.State != "UNKNOWN" || binding.PendingOperation != "replace" || binding.Generation != "gen-1" {
		t.Fatalf("binding = %+v, %v; want UNKNOWN replace of gen-1", binding, err)
	}
}

func TestReplaceRetryAfterReadyIsIdempotentAndArchivedGenerationsAreNotReused(t *testing.T) {
	ctx := context.Background()
	runtime := &fakeRuntime{available: true}
	db, manager := setupManager(t, runtime)
	createReadyRuntime(t, manager)
	if replaced, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); err != nil || replaced.State != "READY" {
		t.Fatalf("Replace() = %+v, %v; want READY", replaced, err)
	}
	first, err := db.GetSessionRuntimeBinding(ctx, "session-a", "epoch-a")
	if err != nil {
		t.Fatalf("read replacement binding: %v", err)
	}
	before, observes := runtime.calls(), runtime.observeCalls
	again, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2")
	if err != nil || again != first {
		t.Fatalf("Replace(retry) = %+v, %v; want exact binding %+v", again, err, first)
	}
	if after := runtime.calls(); after != before || runtime.observeCalls != observes {
		t.Fatalf("terminal retry issued runtime calls %+v -> %+v (observe %d -> %d); want none", before, after, observes, runtime.observeCalls)
	}
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-1"); !errors.Is(err, store.ErrSessionRuntimeBindingConflict) {
		t.Fatalf("Replace(archived gen-1) error = %v, want conflict", err)
	}
	if after := runtime.calls(); after != before {
		t.Fatalf("rejected archived-generation replace issued runtime calls %+v -> %+v; want none", before, after)
	}
	binding, err := db.GetSessionRuntimeBinding(ctx, "session-a", "epoch-a")
	if err != nil || binding != first {
		t.Fatalf("binding after rejected replace = %+v, %v; want untouched %+v", binding, err, first)
	}
}

func TestReplaceRejectsDifferentTargetWhileIntentIsPending(t *testing.T) {
	ctx := context.Background()
	runtime := &fakeRuntime{available: true}
	db, manager := setupManager(t, runtime)
	createReadyRuntime(t, manager)
	runtime.deleteErr, runtime.deleteTakesEffect = ErrOutcomeUnknown, true
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("Replace() error = %v, want unknown outcome", err)
	}
	before, observes := runtime.calls(), runtime.observeCalls
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-3"); !errors.Is(err, store.ErrSessionRuntimeBindingConflict) {
		t.Fatalf("Replace(gen-3) error = %v, want conflict", err)
	}
	if after := runtime.calls(); after != before || runtime.observeCalls != observes {
		t.Fatalf("conflicting target issued runtime calls %+v -> %+v; want none", before, after)
	}
	intent, err := db.GetPendingSessionRuntimeReplacement(ctx, "binding-a")
	if err != nil || intent.TargetGeneration != "gen-2" {
		t.Fatalf("pending intent = %+v, %v; want unchanged gen-2", intent, err)
	}
}

func TestReplaceInterruptedAfterDetachNeverDetachesOrDeletesAgain(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "sessions.sqlite")
	runtime := &fakeRuntime{available: true}
	db, manager := setupManagerAt(t, path, runtime)
	createReadyRuntime(t, manager)
	runtime.detachErr = ErrOutcomeUnknown
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("Replace() error = %v, want unknown outcome", err)
	}
	_ = db.Close()
	runtime.detachErr = nil
	db, manager = reopenManager(t, path, runtime)
	for i := 0; i < 2; i++ {
		if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, ErrReconciliationNeeded) {
			t.Fatalf("Replace(retry %d) error = %v, want reconciliation needed", i, err)
		}
	}
	if runtime.detachCalls != 1 || runtime.deleteCalls != 0 || runtime.cloneCalls != 1 {
		t.Fatalf("detach/delete/clone = %d/%d/%d, want 1/0/1", runtime.detachCalls, runtime.deleteCalls, runtime.cloneCalls)
	}
	binding, err := db.GetSessionRuntimeBinding(ctx, "session-a", "epoch-a")
	if err != nil || binding.State != "UNKNOWN" || binding.PendingOperation != "replace" {
		t.Fatalf("binding = %+v, %v; want UNKNOWN replace", binding, err)
	}
}

func TestReplaceInterruptedDuringStoreCompletionResumesWithoutSideEffectReplay(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "sessions.sqlite")
	runtime := &fakeRuntime{available: true}
	db, manager := setupManagerAt(t, path, runtime)
	original := createReadyRuntime(t, manager)
	// The Controller process loses its database just before the completion
	// transaction, after the delete has been observed to take effect.
	runtime.onWorkspaceExists = func() { _ = db.Close() }
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); err == nil {
		t.Fatal("Replace() succeeded with a closed Store")
	}
	runtime.onWorkspaceExists = nil
	db, manager = reopenManager(t, path, runtime)
	interrupted, err := db.GetSessionRuntimeBinding(ctx, "session-a", "epoch-a")
	if err != nil || interrupted.State != "REPLACING" || interrupted.PendingOperation != "replace" {
		t.Fatalf("interrupted binding = %+v, %v; want REPLACING replace", interrupted, err)
	}
	replaced, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2")
	if err != nil || replaced.State != "READY" || replaced.Generation != "gen-2" || replaced.VMID != original.VMID {
		t.Fatalf("Replace(after restart) = %+v, %v; want READY gen-2 on VMID %d", replaced, err, original.VMID)
	}
	if runtime.detachCalls != 1 || runtime.deleteCalls != 1 || runtime.cloneCalls != 2 {
		t.Fatalf("detach/delete/clone = %d/%d/%d, want 1/1/2", runtime.detachCalls, runtime.deleteCalls, runtime.cloneCalls)
	}
	if history, err := db.ListSessionRuntimeBindingHistory(ctx, "session-a", "epoch-a"); err != nil || len(history) != 1 || history[0].Generation != "gen-1" {
		t.Fatalf("history = %+v, %v; want one archived gen-1", history, err)
	}
}

func TestDeleteRemainsDistinctFromReplace(t *testing.T) {
	ctx := context.Background()
	runtime := &fakeRuntime{available: true}
	db, manager := setupManager(t, runtime)
	createReadyRuntime(t, manager)
	if err := manager.Stop(ctx, "session-a", "epoch-a"); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	runtime.deleteErr, runtime.deleteTakesEffect = ErrOutcomeUnknown, true
	if err := manager.Delete(ctx, "session-a", "epoch-a"); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("Delete() error = %v, want unknown outcome", err)
	}
	pending, err := db.GetSessionRuntimeBinding(ctx, "session-a", "epoch-a")
	if err != nil || pending.State != "UNKNOWN" || pending.PendingOperation != "delete" {
		t.Fatalf("ambiguous delete = %+v, %v; want UNKNOWN delete", pending, err)
	}
	if _, err := db.GetPendingSessionRuntimeReplacement(ctx, pending.ID); !errors.Is(err, store.ErrSessionRuntimeReplacementNotFound) {
		t.Fatalf("Delete synthesized a replacement intent: %v", err)
	}
	deleted, err := manager.Reconcile(ctx, "session-a", "epoch-a")
	if err != nil || deleted.State != "DELETED" || deleted.Generation != "gen-1" {
		t.Fatalf("Reconcile() = %+v, %v; want DELETED gen-1 with no target generation", deleted, err)
	}
	if runtime.cloneCalls != 1 || runtime.deleteCalls != 1 {
		t.Fatalf("clone/delete = %d/%d, want 1/1", runtime.cloneCalls, runtime.deleteCalls)
	}
}

func TestConcurrentReconcileDuringInFlightReplaceCompletesOnceWithoutClone(t *testing.T) {
	ctx := context.Background()
	runtime := &fakeRuntime{available: true}
	db, manager := setupManager(t, runtime)
	original := createReadyRuntime(t, manager)
	other, err := NewManager(db, runtime, Config{TemplateVMID: 3900, SystemStorage: "local", WorkspaceStorage: "pool", WorkspaceSizeGiB: 32})
	if err != nil {
		t.Fatalf("NewManager(other): %v", err)
	}
	var reconciled store.SessionRuntimeBinding
	var reconcileErr error
	once := false
	// A second Controller worker reconciles the REPLACING binding after the
	// delete took effect but before the original Replace completes it.
	runtime.onWorkspaceExists = func() {
		if !once {
			once = true
			reconciled, reconcileErr = other.Reconcile(ctx, "session-a", "epoch-a")
		}
	}
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, store.ErrSessionRuntimeBindingConflict) {
		t.Fatalf("in-flight Replace() error = %v, want completion conflict after concurrent reconcile", err)
	}
	if reconcileErr != nil || reconciled.State != "ALLOCATING" || reconciled.Generation != "gen-2" || reconciled.VMID != original.VMID {
		t.Fatalf("concurrent Reconcile() = %+v, %v; want gen-2 ALLOCATING on same VMID", reconciled, reconcileErr)
	}
	if runtime.cloneCalls != 1 || runtime.deleteCalls != 1 || runtime.detachCalls != 1 {
		t.Fatalf("clone/delete/detach = %d/%d/%d, want 1/1/1 (no clone from either racer)", runtime.cloneCalls, runtime.deleteCalls, runtime.detachCalls)
	}
	runtime.onWorkspaceExists = nil
	replaced, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2")
	if err != nil || replaced.State != "READY" || runtime.cloneCalls != 2 {
		t.Fatalf("Replace(retry) = %+v, %v clones=%d; want READY with exactly one replacement clone", replaced, err, runtime.cloneCalls)
	}
	if history, err := db.ListSessionRuntimeBindingHistory(ctx, "session-a", "epoch-a"); err != nil || len(history) != 1 {
		t.Fatalf("history = %+v, %v; want exactly one archived generation", history, err)
	}
}

func TestReplaceAllocationUnknownBeforeCloneIsRecoverableWithoutCloneReplay(t *testing.T) {
	ctx := context.Background()
	runtime := &fakeRuntime{available: true}
	db, manager := setupManager(t, runtime)
	original := createReadyRuntime(t, manager)
	// The old guest is deleted and the replacement completed, but the read-only
	// VMID preflight for the new generation fails before any clone is issued.
	runtime.availableErr = errors.New("Proxmox nextid unavailable")
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("Replace() error = %v, want unknown outcome", err)
	}
	stalled, err := db.GetSessionRuntimeBinding(ctx, "session-a", "epoch-a")
	if err != nil || stalled.State != "UNKNOWN" || stalled.PendingOperation != "allocate" || stalled.Generation != "gen-2" {
		t.Fatalf("stalled binding = %+v, %v; want UNKNOWN allocate of gen-2", stalled, err)
	}
	runtime.availableErr = nil
	before, observes := runtime.calls(), runtime.observeCalls
	reconciled, err := manager.Reconcile(ctx, "session-a", "epoch-a")
	if err != nil || reconciled.State != "ALLOCATING" || reconciled.PendingOperation != "allocate" || reconciled.Generation != "gen-2" || reconciled.VMID != original.VMID {
		t.Fatalf("Reconcile() = %+v, %v; want ALLOCATING gen-2 on VMID %d", reconciled, err, original.VMID)
	}
	if after := runtime.calls(); after != before || runtime.observeCalls != observes {
		t.Fatalf("Reconcile(allocate) issued runtime calls %+v -> %+v; want none (nothing was issued)", before, after)
	}
	replaced, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2")
	if err != nil || replaced.State != "READY" || replaced.Generation != "gen-2" || replaced.VMID != original.VMID {
		t.Fatalf("Replace(retry) = %+v, %v; want READY gen-2", replaced, err)
	}
	if runtime.cloneCalls != 2 || runtime.deleteCalls != 1 || runtime.detachCalls != 1 {
		t.Fatalf("clone/delete/detach = %d/%d/%d, want 2/1/1", runtime.cloneCalls, runtime.deleteCalls, runtime.detachCalls)
	}
}

func TestReconcileUnknownCreateAfterCloneRequestStillRefusesCloneRetry(t *testing.T) {
	ctx := context.Background()
	runtime := &fakeRuntime{available: true, cloneErr: ErrOutcomeUnknown, state: RuntimeMissing}
	db, manager := setupManager(t, runtime)
	if _, err := manager.Create(ctx, CreateRequest{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"}); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("Create() error = %v, want unknown outcome", err)
	}
	if _, err := manager.Reconcile(ctx, "session-a", "epoch-a"); !errors.Is(err, ErrReconciliationNeeded) {
		t.Fatalf("Reconcile() error = %v, want fail-closed after possible clone", err)
	}
	binding, err := db.GetSessionRuntimeBinding(ctx, "session-a", "epoch-a")
	if err != nil || binding.State != "UNKNOWN" || binding.PendingOperation != "create" || runtime.cloneCalls != 1 {
		t.Fatalf("binding = %+v, %v clones=%d; want UNKNOWN create retained and one clone", binding, err, runtime.cloneCalls)
	}
}

// An operation deadline that expires after a side effect has been observed to
// succeed must not leave the binding in a transient, unreconcilable state.
func TestDeadlineAfterObservedSideEffectStillPersistsTransition(t *testing.T) {
	t.Run("create readiness", func(t *testing.T) {
		runtime := &fakeRuntime{available: true}
		db, manager := setupManager(t, runtime)
		ctx, cancel := context.WithCancel(context.Background())
		runtime.onReady = cancel
		binding, err := manager.Create(ctx, CreateRequest{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"})
		if err != nil || binding.State != "READY" {
			t.Fatalf("Create() = %+v, %v; want READY after verified readiness", binding, err)
		}
		if stored, err := db.GetSessionRuntimeBinding(context.Background(), "session-a", "epoch-a"); err != nil || stored.State != "READY" {
			t.Fatalf("stored = %+v, %v; want persisted READY", stored, err)
		}
	})
	t.Run("stop", func(t *testing.T) {
		runtime := &fakeRuntime{available: true}
		db, manager := setupManager(t, runtime)
		createReadyRuntime(t, manager)
		ctx, cancel := context.WithCancel(context.Background())
		runtime.onStopCall = cancel
		if err := manager.Stop(ctx, "session-a", "epoch-a"); err != nil {
			t.Fatalf("Stop() error = %v, want persisted STOPPED after observed stop", err)
		}
		if stored, err := db.GetSessionRuntimeBinding(context.Background(), "session-a", "epoch-a"); err != nil || stored.State != "STOPPED" {
			t.Fatalf("stored = %+v, %v; want persisted STOPPED, not STOPPING", stored, err)
		}
	})
}

// An operation whose context has already expired must refuse before its first
// state-entering write: nothing reached Proxmox, so it must not manufacture an
// UNKNOWN that observation alone can never resolve.
func TestExpiredContextRefusesBeforeFirstStateChange(t *testing.T) {
	expired, cancel := context.WithCancel(context.Background())
	cancel()
	for _, tc := range []struct {
		name      string
		stopFirst bool
		run       func(*Manager) error
		want      string
	}{
		{name: "stop", run: func(m *Manager) error { return m.Stop(expired, "session-a", "epoch-a") }, want: "READY"},
		{name: "resume", stopFirst: true, run: func(m *Manager) error { return m.Resume(expired, "session-a", "epoch-a") }, want: "STOPPED"},
		{name: "delete", stopFirst: true, run: func(m *Manager) error { return m.Delete(expired, "session-a", "epoch-a") }, want: "STOPPED"},
		{name: "replace", stopFirst: true, run: func(m *Manager) error {
			_, err := m.Replace(expired, "session-a", "epoch-a", "gen-2")
			return err
		}, want: "STOPPED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtime := &fakeRuntime{available: true}
			db, manager := setupManager(t, runtime)
			createReadyRuntime(t, manager)
			if tc.stopFirst {
				if err := manager.Stop(context.Background(), "session-a", "epoch-a"); err != nil {
					t.Fatalf("Stop() error = %v", err)
				}
			}
			before := runtime.calls()
			if err := tc.run(manager); !errors.Is(err, context.Canceled) || errors.Is(err, ErrOutcomeUnknown) {
				t.Fatalf("error = %v, want plain context.Canceled without UNKNOWN", err)
			}
			if after := runtime.calls(); after != before {
				t.Fatalf("runtime calls %+v -> %+v; want none", before, after)
			}
			binding, err := db.GetSessionRuntimeBinding(context.Background(), "session-a", "epoch-a")
			if err != nil || binding.State != tc.want || binding.PendingOperation != "" {
				t.Fatalf("binding = %+v, %v; want unchanged %s", binding, err, tc.want)
			}
			if _, err := db.GetPendingSessionRuntimeReplacement(context.Background(), binding.ID); !errors.Is(err, store.ErrSessionRuntimeReplacementNotFound) {
				t.Fatalf("expired context left a replacement intent: %v", err)
			}
		})
	}
}

func TestExpiredContextRefusesBeforeCreatingReservedRuntime(t *testing.T) {
	runtime := &fakeRuntime{available: true}
	db, manager := setupManager(t, runtime)
	now := time.Now().UTC()
	reserved, err := db.ReserveSessionRuntimeBinding(context.Background(), store.SessionRuntimeBinding{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", VMID: 4000, Generation: "gen-1", State: "ALLOCATING", CreatedAt: now, UpdatedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	expired, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := manager.createReserved(expired, reserved); !errors.Is(err, context.Canceled) || errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("createReserved(expired) error = %v, want plain context.Canceled", err)
	}
	binding, err := db.GetSessionRuntimeBinding(context.Background(), "session-a", "epoch-a")
	if err != nil || binding.State != "ALLOCATING" || binding.PendingOperation != "allocate" || runtime.cloneCalls != 0 {
		t.Fatalf("binding = %+v, %v clones=%d; want untouched ALLOCATING/allocate", binding, err, runtime.cloneCalls)
	}
}
