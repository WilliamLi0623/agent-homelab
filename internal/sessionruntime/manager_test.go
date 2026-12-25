package sessionruntime

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

type fakeGuest struct {
	state RuntimeState
}

// fakeRuntime is a deterministic Proxmox boundary with per-VMID guests and a
// single Session workspace volume owned by at most one guest. Like PVE 9.2 it
// destroys a guest's referenced volumes with the guest, and like the real
// adapter Delete refuses unless the referenced workspace is explicitly
// discarded, so a Manager bug that would lose the workspace fails the test.
var errForeignGuest = errors.New("guest has a foreign owner")

type fakeRuntime struct {
	available         bool
	availableErr      error
	availableVMIDs    map[int]bool
	availableCalls    []int
	guests            map[int]*fakeGuest
	cloneErr          error
	cloneTakesEffect  bool
	startErr          error
	stopErr           error
	deleteErr         error
	deleteTakesEffect bool
	moveErr           error
	moveTakesEffect   bool
	moveCalls         int
	observeErr        error
	observeCalls      int
	referencesErr     error
	// extraReferences adds other pool volumes a guest config references.
	extraReferences   map[int]map[string]string
	isolatedErr       error
	workspaceMissing  bool
	workspaceErr      error
	onWorkspaceExists func()
	onReady           func()
	onStopCall        func()
	onStartCall       func()
	verifyErr         error
	// foreignVMID fails the ownership check of this one guest.
	foreignVMID int
	readyErr    error
	readyCalls  int
	// workspaceVolumeID is the current ID of the Session workspace volume and
	// workspaceOwner the VMID whose config references it (0: none).
	workspaceVolumeID string
	workspaceOwner    int
	// workspaceKey is the config key referencing the workspace ("mp0", or
	// "unusedN" after a legacy detach). PVE can reassign an unused volume only
	// to an unused key, so such a move needs a separate attach to mp0.
	workspaceKey string
	attachErr    error
	attachCalls  int
	lockedVMIDs  map[int]bool
	// activeTaskVMIDs simulates a PVE task (e.g. a reassign holding only a
	// file lock) still running for a guest.
	activeTaskVMIDs map[int]bool
	cloneCalls      int
	startCalls      int
	stopCalls       int
	deleteCalls     int
	verifyCalls     int
	lastClone       RuntimeRequest
	// onCall runs at the start of every state-changing call (clone, move,
	// delete) so tests can read durable state at that instant.
	onCall            func(string)
	mutationCalls     []MutationRequest
	mutationEvents    []string
	onMutationSubmit  func(MutationRequest) (MutationSubmission, error)
	onMutationObserve func(string) (MutationTaskObservation, error)
	// rejectKind makes every submission of one kind a definite rejection
	// without effect; the other kinds keep their default behavior.
	rejectKind string
	// onPrepare overrides preparation per request; tests use it to inject a
	// transient successor-preparation failure while the default stays
	// available via prepareDefault.
	onPrepare func(context.Context, MutationRequest) (PreparedMutation, error)
	// One-shot transient failures, consumed by the next matching call, let
	// tests inject a readback error at an exact step without disturbing
	// earlier identical calls.
	failVerifyOnce          error
	failObserveOnce         error
	failWorkspaceVolumeOnce error
}

// taskAcceptanceSubmission builds the recorded task submission matching the
// prepared expectation: clone tasks address the source template, other
// workers the operation VMID. Asynchronous steps complete through their
// recorded task, never through a synchronous claim. Each submission is a
// distinct ledger task instance.
func taskAcceptanceSubmission(request MutationRequest) MutationSubmission {
	taskType, taskID := issuanceTaskType(request.Kind), fmt.Sprint(request.VMID)
	if request.Kind == "clone" {
		taskID = fmt.Sprint(request.Clone.TemplateVMID)
	}
	return MutationSubmission{Kind: MutationTaskAccepted,
		UPID: fmt.Sprintf("UPID:pve-node:%08X:00000001:00000001:%s:%s:root@pam!unit:", fakeTaskSeq.Add(1), taskType, taskID),
		Node: "pve-node"}
}

// fakeTaskSeq issues ledger-unique task instances across fake submissions:
// the settlement ledger refuses any UPID that already settled.
var fakeTaskSeq atomic.Uint64

func (r *fakeRuntime) PrepareMutation(ctx context.Context, request MutationRequest) (PreparedMutation, error) {
	if r.onPrepare != nil {
		return r.onPrepare(ctx, request)
	}
	return r.prepareDefault(request)
}

func (r *fakeRuntime) prepareDefault(request MutationRequest) (PreparedMutation, error) {
	expected := store.TaskExpectation{Version: 1, SessionID: request.SessionID, EpochID: request.EpochID, Generation: request.Generation, Node: "pve-node", Principal: "root@pam!unit", SourceVMID: request.VMID, TargetVMID: request.VMID, TaskType: issuanceTaskType(request.Kind), TaskID: fmt.Sprint(request.VMID)}
	switch request.Kind {
	case "clone":
		expected.SourceVMID = request.Clone.TemplateVMID
		expected.TaskID = fmt.Sprint(expected.SourceVMID)
	case "config", "attach":
		expected.TaskType, expected.TaskID = "", ""
	case "move":
		expected.SourceVMID, expected.TargetVMID = request.SourceVMID, request.TargetVMID
		expected.SourceKey, expected.TargetKey, expected.VolumeID = "mp0", "mp0", request.VolumeID
		if r.workspaceKey != "" {
			expected.SourceKey = r.workspaceKey
		}
		if strings.HasPrefix(expected.SourceKey, "unused") {
			expected.TargetKey = "unused0"
		}
		expected.SourceDigest, expected.TargetDigest = "source-fixture-digest", "target-fixture-digest"
		expected.TaskID = fmt.Sprintf("%d-%s>%d-%s", expected.SourceVMID, expected.SourceKey, expected.TargetVMID, expected.TargetKey)
	}
	return PreparedMutation{Request: request, Expectation: expected}, nil
}

func (r *fakeRuntime) SubmitPreparedMutation(ctx context.Context, plan PreparedMutation) (MutationSubmission, error) {
	result, err := r.SubmitMutation(ctx, plan.Request)
	if err == nil && r.onMutationSubmit == nil && result.Kind == MutationTaskAccepted {
		result.UPID = fmt.Sprintf("UPID:pve-node:%08X:00000001:00000001:%s:%s:root@pam!unit:", len(r.mutationCalls), plan.Expectation.TaskType, plan.Expectation.TaskID)
	}
	return result, err
}

// SubmitMutation is the explicit one-request test boundary. The delegated
// legacy helpers model the same external effect, while the event list lets
// tests assert the Manager persisted issuance and UPID before crossing it.
func (r *fakeRuntime) SubmitMutation(ctx context.Context, request MutationRequest) (MutationSubmission, error) {
	r.mutationCalls = append(r.mutationCalls, request)
	r.mutationEvents = append(r.mutationEvents, "submit:"+request.Kind)
	if r.rejectKind == request.Kind {
		return MutationSubmission{Kind: MutationSynchronousRejected}, nil
	}
	var declared *MutationSubmission
	if r.onMutationSubmit != nil {
		result, err := r.onMutationSubmit(request)
		if err != nil {
			return result, err
		}
		declared = &result
		if result.Kind == MutationSynchronousRejected {
			return result, nil
		}
	}
	switch request.Kind {
	case "clone":
		_, err := r.Clone(ctx, request.Clone)
		if err != nil {
			return MutationSubmission{Kind: MutationAmbiguous}, err
		}
	case "config":
		if request.Clone.WorkspaceVolumeID != "" {
			r.workspaceVolumeID, r.workspaceOwner, r.workspaceKey = request.Clone.WorkspaceVolumeID, request.VMID, "mp0"
		}
	case "start":
		if err := r.Start(ctx, request.VMID); err != nil {
			return MutationSubmission{Kind: MutationAmbiguous}, err
		}
	case "stop":
		if err := r.Stop(ctx, request.VMID); err != nil {
			return MutationSubmission{Kind: MutationAmbiguous}, err
		}
	case "destroy":
		if err := r.Delete(ctx, request.VMID, request.DiscardWorkspace); err != nil {
			return MutationSubmission{Kind: MutationAmbiguous}, err
		}
	case "move":
		if _, err := r.MoveWorkspace(ctx, request.SourceVMID, request.VolumeID, request.TargetVMID); err != nil {
			return MutationSubmission{Kind: MutationAmbiguous}, err
		}
	case "attach":
		if err := r.AttachWorkspace(ctx, request.VMID, request.VolumeID); err != nil {
			return MutationSubmission{Kind: MutationAmbiguous}, err
		}
	default:
		return MutationSubmission{Kind: MutationAmbiguous}, errors.New("unexpected mutation kind")
	}
	if declared != nil {
		return *declared, nil
	}
	if request.Kind == "config" || request.Kind == "attach" {
		return MutationSubmission{Kind: MutationSynchronousSucceeded}, nil
	}
	upid := fmt.Sprintf("UPID:pve-node:%08X:00000001:00000001:%s:%d:root@pam!unit:", len(r.mutationCalls), issuanceTaskType(request.Kind), request.VMID)
	return MutationSubmission{Kind: MutationTaskAccepted, UPID: upid, Node: "pve-node"}, nil
}

func (r *fakeRuntime) ObserveMutationTask(_ context.Context, upid string) (MutationTaskObservation, error) {
	r.mutationEvents = append(r.mutationEvents, "observe:"+upid)
	if r.onMutationObserve != nil {
		return r.onMutationObserve(upid)
	}
	return completeTestTaskObservation(upid), nil
}

func (r *fakeRuntime) called(name string) {
	if r.onCall != nil {
		r.onCall(name)
	}
}

func (r *fakeRuntime) guest(vmid int) *fakeGuest {
	if r.guests == nil {
		r.guests = make(map[int]*fakeGuest)
	}
	return r.guests[vmid]
}

func (r *fakeRuntime) TargetAvailable(_ context.Context, vmid int) (bool, error) {
	r.availableCalls = append(r.availableCalls, vmid)
	if r.availableErr != nil {
		return false, r.availableErr
	}
	if r.guest(vmid) != nil {
		return false, nil
	}
	if r.availableVMIDs != nil {
		return r.availableVMIDs[vmid], nil
	}
	return r.available, nil
}

func (r *fakeRuntime) Clone(_ context.Context, request RuntimeRequest) (string, error) {
	r.called("clone")
	r.cloneCalls++
	r.lastClone = request
	if r.cloneErr != nil && !r.cloneTakesEffect {
		return "", r.cloneErr
	}
	r.guest(request.VMID)
	r.guests[request.VMID] = &fakeGuest{state: RuntimeStopped}
	if request.WithoutWorkspace {
		return "", r.cloneErr
	}
	if request.WorkspaceVolumeID != "" {
		r.workspaceVolumeID = request.WorkspaceVolumeID
	} else if r.workspaceVolumeID == "" {
		r.workspaceVolumeID = fmt.Sprintf("pool:subvol-%d-disk-1", request.VMID)
	}
	r.workspaceOwner = request.VMID
	if r.cloneErr != nil {
		return "", r.cloneErr
	}
	return r.workspaceVolumeID, nil
}

func (r *fakeRuntime) key() string {
	if r.workspaceKey == "" {
		return "mp0"
	}
	return r.workspaceKey
}

func (r *fakeRuntime) WorkspaceVolume(_ context.Context, vmid int) (string, error) {
	if r.failWorkspaceVolumeOnce != nil {
		err := r.failWorkspaceVolumeOnce
		r.failWorkspaceVolumeOnce = nil
		return "", err
	}
	if r.workspaceOwner != vmid || r.workspaceVolumeID == "" || r.key() != "mp0" {
		return "", errors.New("Session workspace mount mp0 is missing")
	}
	return r.workspaceVolumeID, nil
}

func (r *fakeRuntime) WorkspaceReferences(_ context.Context, vmid int) (map[string]string, error) {
	if r.referencesErr != nil {
		return nil, r.referencesErr
	}
	if r.lockedVMIDs[vmid] {
		return nil, ErrGuestLocked
	}
	references := map[string]string{}
	if r.workspaceOwner == vmid && r.workspaceVolumeID != "" {
		references[r.key()] = r.workspaceVolumeID
	}
	for key, volume := range r.extraReferences[vmid] {
		references[key] = volume
	}
	return references, nil
}

func (r *fakeRuntime) MoveWorkspace(_ context.Context, source int, volumeID string, target int) (string, error) {
	r.called("move")
	r.moveCalls++
	if r.workspaceOwner != source || volumeID != r.workspaceVolumeID || r.guest(target) == nil {
		return "", errors.New("workspace move precondition failed")
	}
	if r.moveErr != nil && !r.moveTakesEffect {
		return "", r.moveErr
	}
	r.workspaceVolumeID = fmt.Sprintf("pool:subvol-%d-disk-0", target)
	r.workspaceOwner = target
	if r.moveErr != nil {
		return "", r.moveErr
	}
	if r.key() != "mp0" {
		r.workspaceKey = "unused0"
	}
	return r.workspaceVolumeID, nil
}

func (r *fakeRuntime) ActiveTasks(_ context.Context, vmid int) (bool, error) {
	return r.activeTaskVMIDs[vmid], nil
}

func (r *fakeRuntime) AttachWorkspace(_ context.Context, vmid int, volumeID string) error {
	r.called("attach")
	r.attachCalls++
	if r.workspaceOwner != vmid || volumeID != r.workspaceVolumeID || r.key() == "mp0" {
		return errors.New("attach precondition failed")
	}
	if r.attachErr != nil {
		return r.attachErr
	}
	r.workspaceKey = "mp0"
	return nil
}

func (r *fakeRuntime) WorkspaceVolumeExists(_ context.Context, volumeID string) (bool, error) {
	if r.onWorkspaceExists != nil {
		r.onWorkspaceExists()
	}
	if r.workspaceErr != nil {
		return false, r.workspaceErr
	}
	return volumeID != "" && volumeID == r.workspaceVolumeID && !r.workspaceMissing, nil
}

func (r *fakeRuntime) Start(_ context.Context, vmid int) error {
	r.startCalls++
	if r.onStartCall != nil {
		r.onStartCall()
	}
	if r.startErr == nil {
		if guest := r.guest(vmid); guest != nil {
			guest.state = RuntimeRunning
		}
	}
	return r.startErr
}

func (r *fakeRuntime) Stop(_ context.Context, vmid int) error {
	r.stopCalls++
	if r.onStopCall != nil {
		r.onStopCall()
	}
	if r.stopErr == nil {
		if guest := r.guest(vmid); guest != nil {
			guest.state = RuntimeStopped
		}
	}
	return r.stopErr
}

func (r *fakeRuntime) Observe(_ context.Context, vmid int) (RuntimeState, error) {
	r.observeCalls++
	if r.failObserveOnce != nil {
		err := r.failObserveOnce
		r.failObserveOnce = nil
		return RuntimeUnknown, err
	}
	if r.observeErr != nil {
		return RuntimeUnknown, r.observeErr
	}
	if guest := r.guest(vmid); guest != nil {
		return guest.state, nil
	}
	return RuntimeMissing, nil
}

func (r *fakeRuntime) VerifyIdentity(_ context.Context, binding store.SessionRuntimeBinding) error {
	r.verifyCalls++
	if r.foreignVMID != 0 && binding.VMID == r.foreignVMID {
		return errForeignGuest
	}
	if r.failVerifyOnce != nil {
		err := r.failVerifyOnce
		r.failVerifyOnce = nil
		return err
	}
	return r.verifyErr
}

func (r *fakeRuntime) VerifyIsolated(context.Context, int) error { return r.isolatedErr }

func (r *fakeRuntime) CheckReady(context.Context, store.SessionRuntimeBinding) error {
	r.readyCalls++
	if r.onReady != nil {
		r.onReady()
	}
	return r.readyErr
}

func (r *fakeRuntime) Delete(_ context.Context, vmid int, discardWorkspace string) error {
	r.called("delete")
	r.deleteCalls++
	if r.workspaceOwner == vmid && r.workspaceVolumeID != "" && discardWorkspace != r.workspaceVolumeID {
		return ErrWorkspaceStillReferenced
	}
	if r.deleteErr != nil && !r.deleteTakesEffect {
		return r.deleteErr
	}
	delete(r.guests, vmid)
	if r.workspaceOwner == vmid {
		r.workspaceVolumeID, r.workspaceOwner = "", 0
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
	return setupManagerAtWithEpochState(t, path, runtime, "ACTIVE")
}

func setupManagerAtWithEpochState(t *testing.T, path string, runtime Runtime, epochState string) (*store.Store, *Manager) {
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
	if err := db.CreateSessionEpoch(context.Background(), store.SessionEpoch{ID: "epoch-a", SessionID: "session-a", Sequence: 1, Backend: "codex-a", IdentityID: "identity-a", State: epochState, StartedAt: now}); err != nil {
		t.Fatalf("CreateSessionEpoch() error = %v", err)
	}
	manager, err := NewManager(db, runtime, Config{TemplateVMID: 3900, SystemStorage: "local", WorkspaceStorage: "pool", WorkspaceSizeGiB: 32})
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	return db, manager
}

func TestCreateStopResumeDeleteSessionRuntimeLifecycle(t *testing.T) {
	t.Parallel()
	runtime := &fakeRuntime{available: true}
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
	if err := manager.Delete(ctx, "session-a", "epoch-a", true); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	got, err := db.GetSessionRuntimeBinding(ctx, "session-a", "epoch-a")
	if err != nil || got.State != "DELETED" || got.PendingOperation != "" {
		t.Fatalf("deleted binding=%+v error=%v, want DELETED with no pending operation", got, err)
	}
	if runtime.cloneCalls != 2 || runtime.startCalls != 3 || runtime.stopCalls != 3 || runtime.verifyCalls != 12 || runtime.deleteCalls != 2 {
		t.Fatalf("runtime calls clone/start/stop/verify/delete=%d/%d/%d/%d/%d", runtime.cloneCalls, runtime.startCalls, runtime.stopCalls, runtime.verifyCalls, runtime.deleteCalls)
	}
}

func TestManagerMutationCutoverPersistsIssuanceBeforeEverySubmission(t *testing.T) {
	t.Parallel()
	runtime := &fakeRuntime{available: true}
	db, manager := setupManager(t, runtime)
	runtime.onMutationSubmit = func(request MutationRequest) (MutationSubmission, error) {
		binding, err := db.GetSessionRuntimeBinding(context.Background(), "session-a", "epoch-a")
		if err != nil {
			return MutationSubmission{}, err
		}
		tuple, err := db.ReadBindingTuple(context.Background(), binding.ID)
		if err != nil {
			return MutationSubmission{}, err
		}
		if tuple.OpID == "" || tuple.OpKind != request.Kind || tuple.OpVMID != request.VMID {
			t.Errorf("%s submitted without its exact durable issuance: %+v", request.Kind, tuple)
		}
		if request.Kind == "config" {
			return MutationSubmission{Kind: MutationSynchronousSucceeded}, nil
		}
		return taskAcceptanceSubmission(request), nil
	}
	_, err := manager.Create(context.Background(), CreateRequest{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"})
	if err != nil {
		t.Fatalf("Create(): %v", err)
	}
	want := []string{"clone", "config", "start"}
	if len(runtime.mutationCalls) != len(want) {
		t.Fatalf("mutating submissions = %v, want %v", runtime.mutationCalls, want)
	}
	for i, kind := range want {
		if runtime.mutationCalls[i].Kind != kind {
			t.Fatalf("submission %d kind=%q, want %q", i, runtime.mutationCalls[i].Kind, kind)
		}
	}
}

func TestCreateSkipsGloballyOccupiedSessionVMIDsWithoutPersistingBindings(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()

	for _, pending := range []string{"create", "start", "stop"} {
		t.Run(pending, func(t *testing.T) {
			runtime := &fakeRuntime{available: true, readyErr: ErrRuntimeNotReady}
			path := filepath.Join(t.TempDir(), "legacy.sqlite")
			db, manager := setupManagerAt(t, path, runtime)
			ctx := context.Background()
			now := time.Now().UTC()
			// A historical markerless UNKNOWN is not a proven successful tail.
			err := db.CreateSessionRuntimeBinding(ctx, store.SessionRuntimeBinding{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1", VMID: 4000, State: "ALLOCATING", CreatedAt: now, UpdatedAt: now})
			if err != nil {
				t.Fatal(err)
			}
			fixture, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			_, err = fixture.ExecContext(ctx, `UPDATE session_runtime_bindings SET state='UNKNOWN',pending_operation=?,revision=revision+1 WHERE id='binding-a'`, pending)
			_ = fixture.Close()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := manager.Reconcile(ctx, "session-a", "epoch-a"); !errors.Is(err, ErrReconciliationNeeded) {
				t.Fatal(err)
			}
			got, err := db.ReadBindingTuple(ctx, "binding-a")
			if err != nil || got.State != "UNKNOWN" || got.PendingOperation != pending || got.OpID != "" || got.ForeignWrite {
				t.Fatalf("legacy changed: %+v %v", got, err)
			}
			if len(runtime.mutationCalls) != 0 || runtime.readyCalls != 0 {
				t.Fatal("legacy readback admitted effects or readiness")
			}
		})
	}
}

func TestUnknownCreateIsReconciledByObservationWithoutRetry(t *testing.T) {
	t.Parallel()
	runtime := &fakeRuntime{available: true, cloneErr: ErrOutcomeUnknown}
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

func TestUnknownCreateWithMatchingStoppedLXCKeepsUnrecordedIssuanceOpen(t *testing.T) {
	t.Parallel()

	runtime := &fakeRuntime{available: true, cloneErr: ErrOutcomeUnknown, cloneTakesEffect: true}
	db, manager := setupManager(t, runtime)
	ctx := context.Background()
	if _, err := manager.Create(ctx, CreateRequest{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"}); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatal(err)
	}
	before, err := db.ReadBindingTuple(ctx, "binding-a")
	if err != nil {
		t.Fatal(err)
	}
	got, err := manager.Reconcile(ctx, "session-a", "epoch-a")
	after, _ := db.ReadBindingTuple(ctx, "binding-a")
	if !errors.Is(err, ErrReconciliationNeeded) || got.State != "UNKNOWN" || before != after || runtime.cloneCalls != 1 || runtime.startCalls != 0 {
		t.Fatalf("status fabricated settlement: %+v %v before=%+v after=%+v", got, err, before, after)
	}
}

func TestExhaustedOccupiedSessionVMIDRangeDoesNotPersistBinding(t *testing.T) {
	t.Parallel()
	runtime := &fakeRuntime{available: false}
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
	t.Parallel()

	runtime := &fakeRuntime{available: true}
	db, manager := setupManager(t, runtime)
	createReadyRuntime(t, manager)
	before, _ := db.ReadBindingTuple(context.Background(), "binding-a")
	runtime.verifyErr = errors.New("foreign owner")
	if err := manager.Stop(context.Background(), "session-a", "epoch-a"); !errors.Is(err, runtime.verifyErr) {
		t.Fatal(err)
	}
	after, _ := db.ReadBindingTuple(context.Background(), "binding-a")
	if before != after || runtime.stopCalls != 0 {
		t.Fatalf("read-only rejection changed tuple: %+v -> %+v", before, after)
	}
}

func TestNewManagerRejectsNonSessionTemplateOrMissingSSDStorage(t *testing.T) {
	t.Parallel()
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

type runtimeCalls struct{ clone, start, stop, move, del, verify, available int }

func (r *fakeRuntime) calls() runtimeCalls {
	return runtimeCalls{clone: r.cloneCalls, start: r.startCalls, stop: r.stopCalls, move: r.moveCalls, del: r.deleteCalls, verify: r.verifyCalls, available: len(r.availableCalls)}
}

func TestReplaceMovesWorkspaceToNewVMIDBeforeDestroyingSource(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runtime := &fakeRuntime{available: true}
	db, manager := setupManager(t, runtime)
	original := createReadyRuntime(t, manager)
	replaced, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2")
	if err != nil || replaced.State != "READY" || replaced.Generation != "gen-2" || replaced.VMID != 4001 || replaced.ID != original.ID {
		t.Fatalf("Replace() = %+v, %v; want READY gen-2 on new VMID 4001", replaced, err)
	}
	if !runtime.lastClone.WithoutWorkspace || runtime.lastClone.VMID != 4001 || runtime.lastClone.Generation != "gen-2" {
		t.Fatalf("replacement clone = %+v; want an isolated clone without workspace on 4001", runtime.lastClone)
	}
	if runtime.cloneCalls != 2 || runtime.moveCalls != 1 || runtime.deleteCalls != 1 {
		t.Fatalf("clone/move/delete = %d/%d/%d, want 2/1/1", runtime.cloneCalls, runtime.moveCalls, runtime.deleteCalls)
	}
	if state, _ := runtime.Observe(ctx, original.VMID); state != RuntimeMissing {
		t.Fatalf("source guest state = %s, want destroyed", state)
	}
	if runtime.workspaceOwner != 4001 || runtime.workspaceVolumeID != "pool:subvol-4001-disk-0" {
		t.Fatalf("workspace %q owned by %d; want moved to 4001", runtime.workspaceVolumeID, runtime.workspaceOwner)
	}
	session, err := db.GetSession(ctx, "session-a")
	if err != nil || session.WorkspaceVolumeID != "pool:subvol-4001-disk-0" {
		t.Fatalf("Session workspace = %q, %v; want moved volume recorded", session.WorkspaceVolumeID, err)
	}
	history, err := db.ListSessionRuntimeBindingHistory(ctx, "session-a", "epoch-a")
	if err != nil || len(history) != 1 || history[0].Generation != "gen-1" || history[0].VMID != original.VMID {
		t.Fatalf("history = %+v, %v; want gen-1 archived on %d", history, err, original.VMID)
	}
	// The released source VMID is free again for future allocations.
	if _, err := db.GetSessionRuntimeBindingByVMID(ctx, original.VMID); !errors.Is(err, store.ErrSessionRuntimeBindingNotFound) {
		t.Fatalf("source VMID still bound: %v", err)
	}
}

func TestReplacePersistsEachPhaseBeforeItsSideEffect(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "sessions.sqlite")
	runtime := &fakeRuntime{available: true}
	_, manager := setupManagerAt(t, path, runtime)
	createReadyRuntime(t, manager)
	observer, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = observer.Close() })
	seen := map[string]string{}
	runtime.onCall = func(call string) {
		binding, err := observer.GetSessionRuntimeBinding(ctx, "session-a", "epoch-a")
		if err != nil || binding.PendingOperation != "replace" || binding.Generation != "gen-1" {
			t.Errorf("%s: binding = %+v, %v; want durable replacement of gen-1", call, binding, err)
		}
		intent, err := observer.GetPendingSessionRuntimeReplacement(ctx, binding.ID)
		if err != nil || intent.TargetGeneration != "gen-2" || intent.TargetVMID != 4001 {
			t.Errorf("%s: intent = %+v, %v", call, intent, err)
		}
		seen[call] = intent.Phase
	}
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); err != nil {
		t.Fatalf("Replace() error = %v", err)
	}
	want := map[string]string{"clone": store.ReplacementCloneRequested, "move": store.ReplacementMoveRequested, "delete": store.ReplacementDestroyRequested}
	for call, phase := range want {
		if seen[call] != phase {
			t.Errorf("phase durable at %s = %q, want %q", call, seen[call], phase)
		}
	}
}

// Lost acknowledgements without a durable UPID remain unresolved across
// restart. Neither observation nor an explicit retry resends the step.
func TestReplaceAmbiguousStepSurvivesRestartWithoutReplay(t *testing.T) {
	t.Parallel()

	for _, step := range []string{"clone", "move", "delete"} {
		t.Run(step, func(t *testing.T) {
			ctx := context.Background()
			path := filepath.Join(t.TempDir(), "sessions.sqlite")
			runtime := &fakeRuntime{available: true}
			db, manager := setupManagerAt(t, path, runtime)
			createReadyRuntime(t, manager)
			switch step {
			case "clone":
				runtime.cloneErr, runtime.cloneTakesEffect = ErrOutcomeUnknown, true
			case "move":
				runtime.moveErr, runtime.moveTakesEffect = ErrOutcomeUnknown, true
			case "delete":
				runtime.deleteErr, runtime.deleteTakesEffect = ErrOutcomeUnknown, true
			}
			if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, ErrOutcomeUnknown) {
				t.Fatal(err)
			}
			intent, err := db.GetPendingSessionRuntimeReplacement(ctx, "binding-a")
			if err != nil {
				t.Fatal(err)
			}
			before, err := db.ReadReplacementTuple(ctx, "binding-a", intent.TargetGeneration)
			if err != nil {
				t.Fatal(err)
			}
			_ = db.Close()
			runtime.cloneErr, runtime.moveErr, runtime.deleteErr = nil, nil, nil
			db, manager = reopenManager(t, path, runtime)
			calls := len(runtime.mutationCalls)
			for i := 0; i < 2; i++ {
				if _, err := manager.Reconcile(ctx, "session-a", "epoch-a"); !errors.Is(err, ErrReconciliationNeeded) {
					t.Fatal(err)
				}
				if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, ErrReconciliationNeeded) {
					t.Fatal(err)
				}
			}
			after, _ := db.ReadReplacementTuple(ctx, "binding-a", "gen-2")
			if before != after || calls != len(runtime.mutationCalls) {
				t.Fatalf("ambiguous %s replayed: %+v -> %+v", step, before, after)
			}
		})
	}
}

// A clone or destroy that was lost before it took effect is never re-issued;
// the replacement holds for an operator decision with the workspace intact.
func TestReplaceLostStepIsNeverReissued(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"clone", "delete"} {
		t.Run(step, func(t *testing.T) {
			ctx := context.Background()
			runtime := &fakeRuntime{available: true}
			db, manager := setupManager(t, runtime)
			createReadyRuntime(t, manager)
			workspace := runtime.workspaceVolumeID
			switch step {
			case "clone":
				runtime.cloneErr = ErrOutcomeUnknown
			case "move":
				runtime.moveErr = ErrOutcomeUnknown
			case "delete":
				runtime.deleteErr = ErrOutcomeUnknown
			}
			if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, ErrOutcomeUnknown) {
				t.Fatalf("Replace() error = %v, want unknown outcome", err)
			}
			runtime.cloneErr, runtime.moveErr, runtime.deleteErr = nil, nil, nil
			before := runtime.calls()
			for i := 0; i < 2; i++ {
				if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, ErrReconciliationNeeded) {
					t.Fatalf("Replace(retry %d) error = %v, want reconciliation needed", i, err)
				}
			}
			if after := runtime.calls(); after.clone != before.clone || after.move != before.move || after.del != before.del {
				t.Fatalf("lost %s was re-issued: %+v -> %+v", step, before, after)
			}
			binding, err := db.GetSessionRuntimeBinding(ctx, "session-a", "epoch-a")
			if err != nil || binding.State != "UNKNOWN" || binding.PendingOperation != "replace" {
				t.Fatalf("binding = %+v, %v; want retained UNKNOWN replace", binding, err)
			}
			if runtime.workspaceVolumeID == "" || runtime.workspaceOwner == 0 {
				t.Fatalf("workspace lost after lost %s (was %q)", step, workspace)
			}
		})
	}
}

func TestReplaceNeverAdvancesWithoutProof(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		inject func(*fakeRuntime)
	}{
		{name: "observation failure", inject: func(r *fakeRuntime) { r.observeErr = errors.New("PVE API unavailable") }},
		{name: "volume listing failure", inject: func(r *fakeRuntime) { r.referencesErr = errors.New("PVE API unavailable") }},
		{name: "clone not isolated", inject: func(r *fakeRuntime) { r.isolatedErr = errors.New("net0 link up") }},
		{name: "identity mismatch", inject: func(r *fakeRuntime) { r.verifyErr = errors.New("foreign owner") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			runtime := &fakeRuntime{available: true}
			db, manager := setupManager(t, runtime)
			original := createReadyRuntime(t, manager)
			if err := manager.Stop(ctx, "session-a", "epoch-a"); err != nil {
				t.Fatal(err)
			}
			// The clone's acknowledgement is lost so every later step depends
			// on observation.
			runtime.cloneErr, runtime.cloneTakesEffect = ErrOutcomeUnknown, true
			if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, ErrOutcomeUnknown) {
				t.Fatalf("Replace() error = %v, want unknown outcome", err)
			}
			runtime.cloneErr = nil
			tc.inject(runtime)
			if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); err == nil {
				t.Fatal("Replace(retry) succeeded without proof")
			}
			if runtime.moveCalls != 0 || runtime.deleteCalls != 0 || runtime.workspaceOwner != original.VMID {
				t.Fatalf("move/delete = %d/%d workspace owner %d; want untouched source workspace", runtime.moveCalls, runtime.deleteCalls, runtime.workspaceOwner)
			}
			if binding, err := db.GetSessionRuntimeBinding(ctx, "session-a", "epoch-a"); err != nil || binding.PendingOperation != "replace" || binding.Generation != "gen-1" {
				t.Fatalf("binding = %+v, %v; want pending replace of gen-1", binding, err)
			}
		})
	}
}

func TestReplaceTargetPreflightFailureChangesNothingAndRetryContinues(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runtime := &fakeRuntime{available: true}
	db, manager := setupManager(t, runtime)
	createReadyRuntime(t, manager)
	if err := manager.Stop(ctx, "session-a", "epoch-a"); err != nil {
		t.Fatal(err)
	}
	runtime.availableErr = errors.New("Proxmox nextid unavailable")
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); err == nil || errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("Replace() error = %v, want plain preflight failure", err)
	}
	binding, err := db.GetSessionRuntimeBinding(ctx, "session-a", "epoch-a")
	if err != nil || binding.State != "UNKNOWN" {
		t.Fatalf("binding = %+v, %v; want UNKNOWN reserved with nothing issued", binding, err)
	}
	if intent, err := db.GetPendingSessionRuntimeReplacement(ctx, binding.ID); err != nil || intent.Phase != store.ReplacementReserved || intent.TargetVMID != 0 {
		t.Fatalf("intent = %+v, %v; want reserved with no target", intent, err)
	}
	runtime.availableErr = nil
	if replaced, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); err != nil || replaced.State != "READY" || runtime.cloneCalls != 2 {
		t.Fatalf("Replace(retry) = %+v, %v clones=%d; want READY with one replacement clone", replaced, err, runtime.cloneCalls)
	}
}

func TestReplaceRetryAfterReadyIsIdempotentAndArchivedGenerationsAreNotReused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runtime := &fakeRuntime{available: true}
	db, manager := setupManager(t, runtime)
	createReadyRuntime(t, manager)
	if replaced, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); err != nil || replaced.State != "READY" {
		t.Fatalf("Replace() = %+v, %v; want READY", replaced, err)
	}
	first, err := db.GetSessionRuntimeBinding(ctx, "session-a", "epoch-a")
	if err != nil {
		t.Fatal(err)
	}
	before, observes := runtime.calls(), runtime.observeCalls
	again, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2")
	if err != nil || again != first {
		t.Fatalf("Replace(retry) = %+v, %v; want exact binding %+v", again, err, first)
	}
	if after := runtime.calls(); after != before || runtime.observeCalls != observes {
		t.Fatalf("terminal retry issued runtime calls %+v -> %+v", before, after)
	}
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-1"); !errors.Is(err, store.ErrSessionRuntimeBindingConflict) {
		t.Fatalf("Replace(archived gen-1) error = %v, want conflict", err)
	}
	if after := runtime.calls(); after != before {
		t.Fatalf("rejected archived-generation replace issued runtime calls %+v -> %+v", before, after)
	}
}

func TestReplaceRejectsDifferentTargetWhileIntentIsPending(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runtime := &fakeRuntime{available: true}
	db, manager := setupManager(t, runtime)
	createReadyRuntime(t, manager)
	runtime.moveErr = ErrOutcomeUnknown
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("Replace() error = %v, want unknown outcome", err)
	}
	before, observes := runtime.calls(), runtime.observeCalls
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-3"); !errors.Is(err, store.ErrSessionRuntimeBindingConflict) {
		t.Fatalf("Replace(gen-3) error = %v, want conflict", err)
	}
	if after := runtime.calls(); after != before || runtime.observeCalls != observes {
		t.Fatalf("conflicting target issued runtime calls %+v -> %+v", before, after)
	}
	if intent, err := db.GetPendingSessionRuntimeReplacement(ctx, "binding-a"); err != nil || intent.TargetGeneration != "gen-2" {
		t.Fatalf("pending intent = %+v, %v; want unchanged gen-2", intent, err)
	}
}

func TestReplaceInterruptedDuringStoreCompletionResumesWithoutSideEffectReplay(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "sessions.sqlite")
	runtime := &fakeRuntime{available: true}
	db, manager := setupManagerAt(t, path, runtime)
	createReadyRuntime(t, manager)
	// The Controller loses its database while observing the destroyed source,
	// just before the completion transaction.
	runtime.onWorkspaceExists = func() { _ = db.Close() }
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); err == nil {
		t.Fatal("Replace() succeeded with a closed Store")
	}
	runtime.onWorkspaceExists = nil
	db, manager = reopenManager(t, path, runtime)
	if _, err := manager.Reconcile(ctx, "session-a", "epoch-a"); err != nil {
		t.Fatalf("recover persisted task: %v", err)
	}
	replaced, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2")
	if err != nil || replaced.State != "READY" || replaced.Generation != "gen-2" || replaced.VMID != 4001 {
		t.Fatalf("Replace(after restart) = %+v, %v; want READY gen-2 on 4001", replaced, err)
	}
	if runtime.cloneCalls != 2 || runtime.moveCalls != 1 || runtime.deleteCalls != 1 {
		t.Fatalf("clone/move/delete = %d/%d/%d, want 2/1/1", runtime.cloneCalls, runtime.moveCalls, runtime.deleteCalls)
	}
	if history, err := db.ListSessionRuntimeBindingHistory(ctx, "session-a", "epoch-a"); err != nil || len(history) != 1 {
		t.Fatalf("history = %+v, %v; want one archived generation", history, err)
	}
}

func TestConcurrentReconcileDuringInFlightReplaceCompletesOnce(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	runtime := &fakeRuntime{available: true}
	db, manager := setupManager(t, runtime)
	createReadyRuntime(t, manager)
	other, err := NewManager(db, runtime, manager.config)
	if err != nil {
		t.Fatal(err)
	}
	injected := false
	runtime.onWorkspaceExists = func() {
		if !injected {
			injected = true
			before := len(runtime.mutationCalls)
			_, err := other.Reconcile(ctx, "session-a", "epoch-a")
			if err != nil {
				t.Errorf("correlated task recovery failed: %v", err)
			}
			if len(runtime.mutationCalls) != before {
				t.Error("recovery issued mutation")
			}
		}
	}
	got, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2")
	if !errors.Is(err, store.ErrIssuanceConflict) {
		t.Fatalf("lost CAS must refuse stale continuation: %+v %v", got, err)
	}
	runtime.onWorkspaceExists = nil
	got, err = manager.Replace(ctx, "session-a", "epoch-a", "gen-2")
	if err != nil || got.State != "READY" {
		t.Fatalf("replace=%+v %v", got, err)
	}
	if !injected || runtime.cloneCalls != 2 || runtime.moveCalls != 1 || runtime.deleteCalls != 1 {
		t.Fatal("incorrect concurrent mutation counts")
	}
	history, err := db.ListSessionRuntimeBindingHistory(ctx, "session-a", "epoch-a")
	if err != nil || len(history) != 1 {
		t.Fatalf("history=%+v %v", history, err)
	}
}

func TestDeleteRequiresExplicitWorkspaceDiscard(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runtime := &fakeRuntime{available: true}
	db, manager := setupManager(t, runtime)
	createReadyRuntime(t, manager)
	if err := manager.Stop(ctx, "session-a", "epoch-a"); err != nil {
		t.Fatal(err)
	}
	before := runtime.calls()
	if err := manager.Delete(ctx, "session-a", "epoch-a", false); !errors.Is(err, ErrWorkspaceRetained) {
		t.Fatalf("Delete(keep workspace) error = %v, want ErrWorkspaceRetained", err)
	}
	if after := runtime.calls(); after != before {
		t.Fatalf("refused delete issued runtime calls %+v -> %+v", before, after)
	}
	if binding, err := db.GetSessionRuntimeBinding(ctx, "session-a", "epoch-a"); err != nil || binding.State != "STOPPED" {
		t.Fatalf("binding = %+v, %v; want unchanged STOPPED", binding, err)
	}
	if err := manager.Delete(ctx, "session-a", "epoch-a", true); err != nil {
		t.Fatalf("Delete(discard) error = %v", err)
	}
	binding, err := db.GetSessionRuntimeBinding(ctx, "session-a", "epoch-a")
	if err != nil || binding.State != "DELETED" || binding.Generation != "gen-1" {
		t.Fatalf("binding = %+v, %v; want DELETED gen-1", binding, err)
	}
	if session, err := db.GetSession(ctx, "session-a"); err != nil || session.WorkspaceVolumeID != "" {
		t.Fatalf("Session workspace = %q, %v; want discarded record", session.WorkspaceVolumeID, err)
	}
	if _, err := db.GetPendingSessionRuntimeReplacement(ctx, binding.ID); !errors.Is(err, store.ErrSessionRuntimeReplacementNotFound) {
		t.Fatalf("Delete synthesized a replacement intent: %v", err)
	}
}

func TestAmbiguousDiscardDeleteWithoutUPIDKeepsWorkspaceRecord(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	runtime := &fakeRuntime{available: true}
	db, manager := setupManager(t, runtime)
	createReadyRuntime(t, manager)
	if err := manager.Stop(ctx, "session-a", "epoch-a"); err != nil {
		t.Fatal(err)
	}
	workspace := runtime.workspaceVolumeID
	runtime.deleteErr, runtime.deleteTakesEffect = ErrOutcomeUnknown, true
	if err := manager.Delete(ctx, "session-a", "epoch-a", true); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatal(err)
	}
	before, _ := db.ReadBindingTuple(ctx, "binding-a")
	if _, err := manager.Reconcile(ctx, "session-a", "epoch-a"); !errors.Is(err, ErrReconciliationNeeded) {
		t.Fatal(err)
	}
	after, _ := db.ReadBindingTuple(ctx, "binding-a")
	session, _ := db.GetSession(ctx, "session-a")
	if before != after || runtime.deleteCalls != 1 || session.WorkspaceVolumeID != workspace {
		t.Fatalf("guest absence fabricated destroy settlement: %+v -> %+v", before, after)
	}
}

func TestReconcileUnknownCreateAfterCloneRequestStillRefusesCloneRetry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runtime := &fakeRuntime{available: true, cloneErr: ErrOutcomeUnknown}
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
	t.Parallel()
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
	t.Parallel()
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
		{name: "delete", stopFirst: true, run: func(m *Manager) error { return m.Delete(expired, "session-a", "epoch-a", true) }, want: "STOPPED"},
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
	t.Parallel()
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

func TestDeleteRefusesBeforeAnyStateChangeWhenGuestHoldsAnotherVolume(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runtime := &fakeRuntime{available: true}
	db, manager := setupManager(t, runtime)
	created := createReadyRuntime(t, manager)
	if err := manager.Stop(ctx, "session-a", "epoch-a"); err != nil {
		t.Fatal(err)
	}
	runtime.extraReferences = map[int]map[string]string{created.VMID: {"unused0": "pool:subvol-4000-disk-9"}}
	if err := manager.Delete(ctx, "session-a", "epoch-a", true); !errors.Is(err, ErrWorkspaceStillReferenced) || errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("Delete() error = %v, want plain ErrWorkspaceStillReferenced", err)
	}
	if binding, err := db.GetSessionRuntimeBinding(ctx, "session-a", "epoch-a"); err != nil || binding.State != "STOPPED" || runtime.deleteCalls != 0 {
		t.Fatalf("binding = %+v, %v deletes=%d; want unchanged STOPPED and no delete", binding, err, runtime.deleteCalls)
	}
}

func TestProvisionRefusesToStartAGuestThatIsNotIsolated(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runtime := &fakeRuntime{available: true, isolatedErr: errors.New("net0 link up")}
	db, manager := setupManager(t, runtime)
	if _, err := manager.Create(ctx, CreateRequest{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"}); !errors.Is(err, ErrReconciliationNeeded) {
		t.Fatalf("Create() error = %v, want reconciliation needed", err)
	}
	if binding, err := db.GetSessionRuntimeBinding(ctx, "session-a", "epoch-a"); err != nil || binding.State != "UNKNOWN" || runtime.startCalls != 0 {
		t.Fatalf("binding = %+v, %v starts=%d; want UNKNOWN with open config and never started", binding, err, runtime.startCalls)
	}
}

func TestReplaceRefusesToMoveFromASourceThatIsNotStopped(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runtime := &fakeRuntime{available: true}
	db, manager := setupManager(t, runtime)
	created := createReadyRuntime(t, manager)
	runtime.onCall = func(call string) {
		if call == "clone" {
			runtime.guests[created.VMID].state = RuntimeRunning
		}
	}
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, ErrReconciliationNeeded) {
		t.Fatalf("Replace() error = %v, want reconciliation needed", err)
	}
	if runtime.moveCalls != 0 || runtime.deleteCalls != 0 || runtime.workspaceOwner != created.VMID {
		t.Fatalf("move/delete = %d/%d owner %d; want workspace untouched", runtime.moveCalls, runtime.deleteCalls, runtime.workspaceOwner)
	}
	if binding, _ := db.GetSessionRuntimeBinding(ctx, "session-a", "epoch-a"); binding.PendingOperation != "replace" {
		t.Fatalf("binding = %+v; want pending replace held", binding)
	}
}

func TestReplaceReservedPhaseProvesSourceAndWorkspaceBeforeCloning(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runtime := &fakeRuntime{available: true}
	db, manager := setupManager(t, runtime)
	created := createReadyRuntime(t, manager)
	if err := manager.Stop(ctx, "session-a", "epoch-a"); err != nil {
		t.Fatal(err)
	}
	session, err := db.GetSession(ctx, "session-a")
	if err != nil {
		t.Fatal(err)
	}
	// A legacy intent whose source guest and workspace are already gone.
	if err := db.BeginSessionRuntimeReplacement(ctx, store.SessionRuntimeReplacement{RuntimeBindingID: created.ID, SessionID: "session-a", EpochID: "epoch-a", VMID: created.VMID, SourceGeneration: "gen-1", TargetGeneration: "gen-2", WorkspaceVolumeID: session.WorkspaceVolumeID, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	delete(runtime.guests, created.VMID)
	runtime.workspaceVolumeID, runtime.workspaceOwner = "", 0
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, ErrReconciliationNeeded) {
		t.Fatalf("Replace() error = %v, want reconciliation needed", err)
	}
	if runtime.cloneCalls != 1 {
		t.Fatalf("clone calls = %d, want no replacement clone", runtime.cloneCalls)
	}
	if intent, err := db.GetPendingSessionRuntimeReplacement(ctx, created.ID); err != nil || intent.TargetVMID != 0 {
		t.Fatalf("intent = %+v, %v; want no target reserved", intent, err)
	}
}

// Guest state, retained source volumes and absence of locks cannot prove that
// an ambiguous move was never submitted. The open issuance prohibits replay.
func TestReplaceNeverRetriesAmbiguousMoveFromGuestObservation(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	runtime := &fakeRuntime{available: true}
	db, manager := setupManager(t, runtime)
	created := createReadyRuntime(t, manager)
	runtime.moveErr = ErrOutcomeUnknown
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatal(err)
	}
	runtime.moveErr = nil
	for _, locked := range []bool{true, false} {
		runtime.lockedVMIDs = map[int]bool{created.VMID: locked}
		if _, err := manager.Reconcile(ctx, "session-a", "epoch-a"); !errors.Is(err, ErrReconciliationNeeded) {
			t.Fatal(err)
		}
		if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, ErrReconciliationNeeded) {
			t.Fatal(err)
		}
	}
	got, _ := db.GetSessionRuntimeBinding(ctx, "session-a", "epoch-a")
	if got.State != "UNKNOWN" || runtime.moveCalls != 1 || runtime.deleteCalls != 0 || runtime.workspaceOwner != created.VMID {
		t.Fatalf("unlocked config authorized replay: %+v moves=%d", got, runtime.moveCalls)
	}
}

func TestReplaceHoldsWhenWorkspaceVanishedFromSourceWithoutArriving(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runtime := &fakeRuntime{available: true}
	db, manager := setupManager(t, runtime)
	createReadyRuntime(t, manager)
	runtime.moveErr = ErrOutcomeUnknown
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("Replace() error = %v, want unknown outcome", err)
	}
	runtime.moveErr = nil
	runtime.workspaceMissing = true // the referenced source volume no longer exists
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, ErrReconciliationNeeded) {
		t.Fatalf("Replace(retry) error = %v, want hold", err)
	}
	if runtime.moveCalls != 1 {
		t.Fatalf("move calls = %d, want no re-issue without proof", runtime.moveCalls)
	}
	if binding, _ := db.GetSessionRuntimeBinding(ctx, "session-a", "epoch-a"); binding.State != "UNKNOWN" {
		t.Fatalf("binding = %+v; want UNKNOWN held", binding)
	}
}

// Legacy v14 intents detached the workspace to unusedN. PVE only reassigns an
// unused volume to an unused key, so the move lands as unused and is then
// attached as mp0; an interrupted attach is completed from observation.
func TestReplaceMovesLegacyUnusedWorkspaceAndAttachesIt(t *testing.T) {
	t.Parallel()
	for _, interrupted := range []bool{false, true} {
		t.Run(fmt.Sprintf("attach interrupted=%t", interrupted), func(t *testing.T) {
			ctx := context.Background()
			runtime := &fakeRuntime{available: true}
			db, manager := setupManager(t, runtime)
			createReadyRuntime(t, manager)
			if err := manager.Stop(ctx, "session-a", "epoch-a"); err != nil {
				t.Fatal(err)
			}
			runtime.workspaceKey = "unused0"
			if interrupted {
				runtime.attachErr = errors.New("connection reset")
			}
			replaced, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2")
			if interrupted {
				if !errors.Is(err, ErrOutcomeUnknown) || runtime.workspaceKey != "unused0" || runtime.workspaceOwner != 4001 {
					t.Fatalf("Replace() = %v key %s owner %d; want moved but unattached", err, runtime.workspaceKey, runtime.workspaceOwner)
				}
				runtime.attachErr = nil
				replaced, err = manager.Replace(ctx, "session-a", "epoch-a", "gen-2")
				if !errors.Is(err, ErrReconciliationNeeded) || runtime.attachCalls != 1 || runtime.deleteCalls != 0 {
					t.Fatalf("ambiguous attach replayed: %+v %v", replaced, err)
				}
				return
			}
			if err != nil || replaced.State != "READY" || replaced.VMID != 4001 {
				t.Fatalf("Replace() = %+v, %v; want READY on 4001", replaced, err)
			}
			if runtime.workspaceKey != "mp0" || runtime.workspaceOwner != 4001 || runtime.moveCalls != 1 || runtime.deleteCalls != 1 {
				t.Fatalf("workspace %s on %d, move/delete=%d/%d; want mp0 on 4001 after one move", runtime.workspaceKey, runtime.workspaceOwner, runtime.moveCalls, runtime.deleteCalls)
			}
			if session, err := db.GetSession(ctx, "session-a"); err != nil || session.WorkspaceVolumeID != "pool:subvol-4001-disk-0" {
				t.Fatalf("Session workspace = %q, %v", session.WorkspaceVolumeID, err)
			}
		})
	}
}

func TestReplaceNeverReissuesMoveWhileAProxmoxTaskIsActive(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runtime := &fakeRuntime{available: true}
	db, manager := setupManager(t, runtime)
	created := createReadyRuntime(t, manager)
	runtime.moveErr = ErrOutcomeUnknown
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("Replace() error = %v, want unknown outcome", err)
	}
	runtime.moveErr = nil
	runtime.activeTaskVMIDs = map[int]bool{created.VMID: true}
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, ErrReconciliationNeeded) {
		t.Fatalf("Replace(retry) with an active task error = %v, want hold", err)
	}
	if runtime.moveCalls != 1 {
		t.Fatalf("move calls = %d, want no re-issue while a task runs", runtime.moveCalls)
	}
	if binding, _ := db.GetSessionRuntimeBinding(ctx, "session-a", "epoch-a"); binding.State != "UNKNOWN" {
		t.Fatalf("binding = %+v; want UNKNOWN held", binding)
	}
	runtime.activeTaskVMIDs = nil
	if replaced, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, ErrReconciliationNeeded) || replaced.State != "UNKNOWN" || runtime.moveCalls != 1 {
		t.Fatalf("Replace(retry) = %+v, %v moves=%d; want UNKNOWN with no re-issue", replaced, err, runtime.moveCalls)
	}
}

func TestReplaceAttachRequiresTheMovedVolumeOnAStoppedTarget(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runtime := &fakeRuntime{available: true}
	_, manager := setupManager(t, runtime)
	createReadyRuntime(t, manager)
	if err := manager.Stop(ctx, "session-a", "epoch-a"); err != nil {
		t.Fatal(err)
	}
	runtime.workspaceKey = "unused0"
	runtime.attachErr = errors.New("connection reset")
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("Replace() error = %v, want unknown outcome", err)
	}
	runtime.attachErr = nil
	runtime.guests[4001].state = RuntimeRunning
	attaches := runtime.attachCalls
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, ErrReconciliationNeeded) || runtime.attachCalls != attaches {
		t.Fatalf("attach on a running target error = %v attaches %d -> %d; want hold", err, attaches, runtime.attachCalls)
	}
	runtime.guests[4001].state = RuntimeStopped
	runtime.workspaceVolumeID = "pool:subvol-4999-disk-0" // not named for the target VMID
	if _, err := manager.Replace(ctx, "session-a", "epoch-a", "gen-2"); !errors.Is(err, ErrReconciliationNeeded) || runtime.attachCalls != attaches {
		t.Fatalf("attach of a foreign volume error = %v attaches %d -> %d; want hold", err, attaches, runtime.attachCalls)
	}
}

// Models an explicit task record in this in-memory test adapter only.
func completeTestTaskObservation(upid string) MutationTaskObservation {
	parts := strings.Split(upid, ":")
	if len(parts) != 9 {
		return MutationTaskObservation{}
	}
	return MutationTaskObservation{UPID: upid, Node: parts[1], TaskType: parts[5], TaskID: parts[6], TaskPrincipal: parts[7], Status: "stopped", ExitStatus: "OK", Complete: true}
}
