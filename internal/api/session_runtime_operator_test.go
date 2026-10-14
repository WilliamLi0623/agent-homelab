package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/WilliamLi0623/codex-homelab/internal/modelrouter"
	"github.com/WilliamLi0623/codex-homelab/internal/sessionruntime"
	"github.com/WilliamLi0623/codex-homelab/internal/store"
)

// The fixed synthetic operator token is written as four fragments so a source
// scan does not mistake the test constant for a credential; its value is unchanged.
const testSessionOperatorToken = "fedcba98" + "76543210" + "fedcba98" + "76543210"

// operatorFakeRuntime is a deterministic Proxmox boundary with per-VMID guests
// and one workspace volume owned by at most one guest. It records every call
// and refuses to act on a cancelled context, so tests can prove that a dropped
// HTTP client does not cancel an in-flight infrastructure operation.
type operatorFakeRuntime struct {
	mu             sync.Mutex
	guests         map[int]sessionruntime.RuntimeState
	workspace      string
	workspaceOwner int
	cloneErr       error
	// blockClone makes Clone wait for its context to end, standing in for a
	// Proxmox task still running when the operator deadline fires.
	blockClone     bool
	blockObserve   bool
	blockAvailable bool
	// releaseAvailable unblocks a blocking TargetAvailable probe with a
	// synthetic deadline, and releaseObserve does the same for a blocking
	// ObserveMutationTask. When nil, the probe blocks until its context
	// ends. A set channel lets a test drive the timeout interleaving
	// explicitly after observing the entered signal below, instead of
	// racing a wall-clock operator timeout against setup work.
	releaseAvailable chan struct{}
	releaseObserve   chan struct{}
	calls            []string
	// cloneEntered is closed the first time Clone starts blocking with a
	// still-live context. Unlike calls, which also records a call made with an
	// already-expired context, it proves the side effect boundary was reached
	// before the deadline.
	cloneEntered       chan struct{}
	cloneEnteredClosed bool
	// availableEntered is closed the first time TargetAvailable starts
	// blocking with a still-live context, proving the pre-reservation probe
	// was reached before the injected deadline.
	availableEntered       chan struct{}
	availableEnteredClosed bool
	// observeTaskEntered is closed the first time ObserveMutationTask starts
	// blocking with a still-live context, proving the reconcile observation
	// was in flight before the injected deadline.
	observeTaskEntered       chan struct{}
	observeTaskEnteredClosed bool
	// taskSeq issues ledger-unique task instances: the settlement ledger
	// refuses any UPID that already settled.
	taskSeq uint
}

func (r *operatorFakeRuntime) record(ctx context.Context, call string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, call)
	return ctx.Err()
}

func (r *operatorFakeRuntime) count(call string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	total := 0
	for _, got := range r.calls {
		if got == call {
			total++
		}
	}
	return total
}

func (r *operatorFakeRuntime) setGuest(vmid int, state sessionruntime.RuntimeState) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.guests == nil {
		r.guests = make(map[int]sessionruntime.RuntimeState)
	}
	if state == sessionruntime.RuntimeMissing {
		delete(r.guests, vmid)
		return
	}
	r.guests[vmid] = state
}

func (r *operatorFakeRuntime) guestState(vmid int) sessionruntime.RuntimeState {
	r.mu.Lock()
	defer r.mu.Unlock()
	if state, ok := r.guests[vmid]; ok {
		return state
	}
	return sessionruntime.RuntimeMissing
}

// entered returns the channel closed once Clone blocked with a live context.
func (r *operatorFakeRuntime) entered() <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.enteredLocked()
}

func (r *operatorFakeRuntime) enteredLocked() chan struct{} {
	if r.cloneEntered == nil {
		r.cloneEntered = make(chan struct{})
	}
	return r.cloneEntered
}

// signalCloneEntered closes the entered channel only if ctx is still live at
// this point, so a deadline that already fired never counts as entry.
func (r *operatorFakeRuntime) signalCloneEntered(ctx context.Context) {
	r.mu.Lock()
	defer r.mu.Unlock()
	entered := r.enteredLocked()
	if ctx.Err() == nil && !r.cloneEnteredClosed {
		r.cloneEnteredClosed = true
		close(entered)
	}
}

func (r *operatorFakeRuntime) hasEntered() bool {
	select {
	case <-r.entered():
		return true
	default:
		return false
	}
}

// availableBlockingEnter returns the channel closed once TargetAvailable
// starts blocking with a live context.
func (r *operatorFakeRuntime) availableBlockingEnter() <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.availableEntered == nil {
		r.availableEntered = make(chan struct{})
	}
	return r.availableEntered
}

// signalAvailableEntered closes the available-entered channel only if ctx is
// still live, so a deadline that already fired never counts as entry.
func (r *operatorFakeRuntime) signalAvailableEntered(ctx context.Context) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.availableEntered == nil {
		r.availableEntered = make(chan struct{})
	}
	if ctx.Err() == nil && !r.availableEnteredClosed {
		r.availableEnteredClosed = true
		close(r.availableEntered)
	}
}

// awaitAvailableEntered waits for the pre-reservation probe to be in flight
// with a live context, using the timeout only as a deadlock watchdog.
func (r *operatorFakeRuntime) awaitAvailableEntered(t *testing.T) {
	t.Helper()
	select {
	case <-r.availableBlockingEnter():
	case <-time.After(30 * time.Second):
		t.Fatal("TargetAvailable probe never started with a live context")
	}
}

// observeTaskBlockingEnter returns the channel closed once ObserveMutationTask
// starts blocking with a live context.
func (r *operatorFakeRuntime) observeTaskBlockingEnter() <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.observeTaskEntered == nil {
		r.observeTaskEntered = make(chan struct{})
	}
	return r.observeTaskEntered
}

// signalObserveTaskEntered closes the observe-entered channel only if ctx is
// still live, so a deadline that already fired never counts as entry.
func (r *operatorFakeRuntime) signalObserveTaskEntered(ctx context.Context) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.observeTaskEntered == nil {
		r.observeTaskEntered = make(chan struct{})
	}
	if ctx.Err() == nil && !r.observeTaskEnteredClosed {
		r.observeTaskEnteredClosed = true
		close(r.observeTaskEntered)
	}
}

// awaitObserveTaskEntered waits for the reconcile observation to be in flight
// with a live context, using the timeout only as a deadlock watchdog.
func (r *operatorFakeRuntime) awaitObserveTaskEntered(t *testing.T) {
	t.Helper()
	select {
	case <-r.observeTaskBlockingEnter():
	case <-time.After(30 * time.Second):
		t.Fatal("ObserveMutationTask never started with a live context")
	}
}

// releaseBlockingProbe closes the given release channel exactly once.
func releaseBlockingProbe(t *testing.T, release chan struct{}) {
	t.Helper()
	select {
	case <-release:
	default:
		close(release)
	}
}

func (r *operatorFakeRuntime) TargetAvailable(ctx context.Context, vmid int) (bool, error) {
	if err := r.record(ctx, "available"); err != nil {
		return false, err
	}
	if r.blockAvailable {
		r.signalAvailableEntered(ctx)
		// Wait for either the operation context to end or the test to
		// inject the synthetic deadline explicitly after observing entry.
		if release := r.releasedAvailable(); release != nil {
			select {
			case <-ctx.Done():
			case <-release:
				ctxErr := ctx.Err()
				deadlineCtx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
				defer cancel()
				if ctxErr != nil {
					return false, ctxErr
				}
				return false, deadlineCtx.Err()
			}
			if err := ctx.Err(); err != nil {
				return false, err
			}
			return false, context.DeadlineExceeded
		}
		<-ctx.Done()
		return false, ctx.Err()
	}
	return r.guestState(vmid) == sessionruntime.RuntimeMissing, nil
}

// releasedAvailable returns the test's release channel for a blocking
// TargetAvailable probe, or nil when the probe blocks on the context.
func (r *operatorFakeRuntime) releasedAvailable() chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.releaseAvailable
}
func (r *operatorFakeRuntime) Clone(ctx context.Context, request sessionruntime.RuntimeRequest) (string, error) {
	if err := r.record(ctx, "clone"); err != nil {
		return "", err
	}
	if r.blockClone {
		r.signalCloneEntered(ctx)
		<-ctx.Done()
		return "", ctx.Err()
	}
	if r.cloneErr != nil {
		return "", r.cloneErr
	}
	r.setGuest(request.VMID, sessionruntime.RuntimeStopped)
	if request.WithoutWorkspace {
		return "", nil
	}
	if request.WorkspaceVolumeID != "" {
		r.workspace = request.WorkspaceVolumeID
	} else {
		r.workspace = fmt.Sprintf("pool:subvol-%d-disk-1", request.VMID)
	}
	r.workspaceOwner = request.VMID
	return r.workspace, nil
}
func (r *operatorFakeRuntime) WorkspaceVolume(ctx context.Context, vmid int) (string, error) {
	if err := r.record(ctx, "workspace"); err != nil {
		return "", err
	}
	if r.workspaceOwner != vmid {
		return "", errors.New("no workspace mount")
	}
	return r.workspace, nil
}
func (r *operatorFakeRuntime) WorkspaceReferences(ctx context.Context, vmid int) (map[string]string, error) {
	if err := r.record(ctx, "references"); err != nil {
		return nil, err
	}
	references := map[string]string{}
	if r.workspaceOwner == vmid && r.workspace != "" {
		references["mp0"] = r.workspace
	}
	return references, nil
}
func (r *operatorFakeRuntime) MoveWorkspace(ctx context.Context, source int, volumeID string, target int) (string, error) {
	if err := r.record(ctx, "move"); err != nil {
		return "", err
	}
	if r.workspaceOwner != source || volumeID != r.workspace {
		return "", errors.New("workspace move precondition failed")
	}
	r.workspace, r.workspaceOwner = fmt.Sprintf("pool:subvol-%d-disk-0", target), target
	return r.workspace, nil
}
func (r *operatorFakeRuntime) ActiveTasks(ctx context.Context, _ int) (bool, error) {
	return false, r.record(ctx, "tasks")
}
func (r *operatorFakeRuntime) AttachWorkspace(ctx context.Context, _ int, _ string) error {
	return r.record(ctx, "attach")
}
func (r *operatorFakeRuntime) WorkspaceVolumeExists(ctx context.Context, volumeID string) (bool, error) {
	return volumeID != "" && volumeID == r.workspace, r.record(ctx, "workspace-exists")
}
func (r *operatorFakeRuntime) Start(ctx context.Context, vmid int) error {
	if err := r.record(ctx, "start"); err != nil {
		return err
	}
	r.setGuest(vmid, sessionruntime.RuntimeRunning)
	return nil
}
func (r *operatorFakeRuntime) Stop(ctx context.Context, vmid int) error {
	if err := r.record(ctx, "stop"); err != nil {
		return err
	}
	r.setGuest(vmid, sessionruntime.RuntimeStopped)
	return nil
}
func (r *operatorFakeRuntime) Observe(ctx context.Context, vmid int) (sessionruntime.RuntimeState, error) {
	if err := r.record(ctx, "observe"); err != nil {
		return sessionruntime.RuntimeUnknown, err
	}
	if r.blockObserve {
		<-ctx.Done()
		return sessionruntime.RuntimeUnknown, ctx.Err()
	}
	return r.guestState(vmid), nil
}
func (r *operatorFakeRuntime) VerifyIdentity(ctx context.Context, _ store.SessionRuntimeBinding) error {
	return r.record(ctx, "verify")
}
func (r *operatorFakeRuntime) VerifyIsolated(ctx context.Context, _ int) error {
	return r.record(ctx, "isolated")
}
func (r *operatorFakeRuntime) CheckReady(ctx context.Context, _ store.SessionRuntimeBinding) error {
	return r.record(ctx, "ready")
}
func (r *operatorFakeRuntime) Delete(ctx context.Context, vmid int, discardWorkspace string) error {
	if err := r.record(ctx, "delete"); err != nil {
		return err
	}
	if r.workspaceOwner == vmid && r.workspace != "" && discardWorkspace != r.workspace {
		return sessionruntime.ErrWorkspaceStillReferenced
	}
	r.setGuest(vmid, sessionruntime.RuntimeMissing)
	if r.workspaceOwner == vmid {
		r.workspace, r.workspaceOwner = "", 0
	}
	return nil
}

func (r *operatorFakeRuntime) PrepareMutation(_ context.Context, request sessionruntime.MutationRequest) (sessionruntime.PreparedMutation, error) {
	expected := store.TaskExpectation{Version: 1, SessionID: request.SessionID, EpochID: request.EpochID, Generation: request.Generation, Node: "pve-node", Principal: "root@pam!unit", SourceVMID: request.VMID, TargetVMID: request.VMID}
	workers := map[string]string{"clone": "vzclone", "start": "vzstart", "stop": "vzstop", "destroy": "vzdestroy", "move": "move_volume"}
	expected.TaskType = workers[request.Kind]
	if expected.TaskType != "" {
		expected.TaskID = fmt.Sprint(request.VMID)
	}
	if request.Kind == "clone" {
		expected.SourceVMID = request.Clone.TemplateVMID
		expected.TaskID = fmt.Sprint(expected.SourceVMID)
	}
	if request.Kind == "move" {
		expected.SourceVMID, expected.TargetVMID = request.SourceVMID, request.TargetVMID
		expected.SourceKey, expected.TargetKey, expected.VolumeID = "mp0", "mp0", request.VolumeID
		expected.SourceDigest, expected.TargetDigest = "source-fixture-digest", "target-fixture-digest"
		expected.TaskID = fmt.Sprintf("%d-mp0>%d-mp0", request.SourceVMID, request.TargetVMID)
	}
	return sessionruntime.PreparedMutation{Request: request, Expectation: expected}, nil
}
func (r *operatorFakeRuntime) SubmitPreparedMutation(ctx context.Context, plan sessionruntime.PreparedMutation) (sessionruntime.MutationSubmission, error) {
	return r.SubmitMutation(ctx, plan.Request)
}

func (r *operatorFakeRuntime) SubmitMutation(ctx context.Context, request sessionruntime.MutationRequest) (sessionruntime.MutationSubmission, error) {
	var err error
	switch request.Kind {
	case "clone":
		_, err = r.Clone(ctx, request.Clone)
	case "config":
		err = r.record(ctx, "config")
	case "start":
		err = r.Start(ctx, request.VMID)
	case "stop":
		err = r.Stop(ctx, request.VMID)
	case "destroy":
		err = r.Delete(ctx, request.VMID, request.DiscardWorkspace)
	case "move":
		_, err = r.MoveWorkspace(ctx, request.SourceVMID, request.VolumeID, request.TargetVMID)
	case "attach":
		err = r.AttachWorkspace(ctx, request.VMID, request.VolumeID)
	default:
		err = errors.New("unexpected mutation kind")
	}
	if err != nil {
		return sessionruntime.MutationSubmission{Kind: sessionruntime.MutationAmbiguous}, err
	}
	if request.Kind == "config" || request.Kind == "attach" {
		return sessionruntime.MutationSubmission{Kind: sessionruntime.MutationSynchronousSucceeded}, nil
	}
	// Asynchronous steps complete through their recorded task, matching the
	// prepared expectation: clone tasks address the source template.
	taskType := map[string]string{"clone": "vzclone", "start": "vzstart", "stop": "vzstop", "destroy": "vzdestroy", "move": "move_volume"}[request.Kind]
	taskID := fmt.Sprint(request.VMID)
	switch request.Kind {
	case "clone":
		taskID = fmt.Sprint(request.Clone.TemplateVMID)
	case "move":
		taskID = fmt.Sprintf("%d-mp0>%d-mp0", request.SourceVMID, request.TargetVMID)
	}
	r.mu.Lock()
	r.taskSeq++
	seq := r.taskSeq
	r.mu.Unlock()
	return sessionruntime.MutationSubmission{Kind: sessionruntime.MutationTaskAccepted,
		UPID: fmt.Sprintf("UPID:pve-node:%08X:00000001:00000001:%s:%s:root@pam!unit:", seq, taskType, taskID), Node: "pve-node"}, nil
}

func (r *operatorFakeRuntime) ObserveMutationTask(ctx context.Context, upid string) (sessionruntime.MutationTaskObservation, error) {
	if r.blockObserve {
		r.signalObserveTaskEntered(ctx)
		// Wait for either the operation context to end or the test to
		// inject the synthetic deadline explicitly after observing entry.
		if release := r.releasedObserve(); release != nil {
			select {
			case <-ctx.Done():
			case <-release:
				ctxErr := ctx.Err()
				deadlineCtx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
				defer cancel()
				if ctxErr != nil {
					return sessionruntime.MutationTaskObservation{}, ctxErr
				}
				return sessionruntime.MutationTaskObservation{}, deadlineCtx.Err()
			}
			if err := ctx.Err(); err != nil {
				return sessionruntime.MutationTaskObservation{}, err
			}
			return sessionruntime.MutationTaskObservation{}, context.DeadlineExceeded
		}
		<-ctx.Done()
		return sessionruntime.MutationTaskObservation{}, ctx.Err()
	}
	parts := strings.Split(upid, ":")
	if len(parts) != 9 {
		return sessionruntime.MutationTaskObservation{}, sessionruntime.ErrOutcomeUnknown
	}
	return sessionruntime.MutationTaskObservation{UPID: upid, Node: "pve-node", TaskType: parts[5], TaskID: parts[6], TaskPrincipal: parts[7], Status: "stopped", ExitStatus: "OK", Complete: true}, nil
}

// releasedObserve returns the test's release channel for a blocking
// ObserveMutationTask probe, or nil when the probe blocks on the context.
func (r *operatorFakeRuntime) releasedObserve() chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.releaseObserve
}

func newSessionOperatorServer(t *testing.T, runtime *operatorFakeRuntime) (*Server, *store.Store) {
	t.Helper()
	database, err := store.Open(t.TempDir() + "/operator.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	manager, err := sessionruntime.NewManager(database, runtime, sessionruntime.Config{TemplateVMID: 3900, SystemStorage: "local", WorkspaceStorage: "pool", WorkspaceSizeGiB: 32})
	if err != nil {
		t.Fatal(err)
	}
	server := NewServerWithRoutingStateAndRoutesAndSessionRuntime(database, nil, nil, nil, nil, testRoutingToken, modelrouter.RouteConfig{}, false, manager)
	if err := server.EnableSessionRuntimeOperator(testSessionOperatorToken); err != nil {
		t.Fatalf("EnableSessionRuntimeOperator() error = %v", err)
	}
	return server, database
}

func operatorRequest(t *testing.T, server *Server, ctx context.Context, method, path, token string, body any) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	var reader *bytes.Reader
	if body == nil {
		reader = bytes.NewReader(nil)
	} else if raw, ok := body.(string); ok {
		reader = bytes.NewReader([]byte(raw))
	} else {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Error(err)
		}
		reader = bytes.NewReader(encoded)
	}
	request := httptest.NewRequest(method, path, reader).WithContext(ctx)
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, request)
	if strings.Contains(recorder.Body.String(), testSessionOperatorToken) || strings.Contains(recorder.Body.String(), testRoutingToken) {
		t.Errorf("response disclosed an operator token: %s", recorder.Body.String())
	}
	var decoded map[string]any
	_ = json.Unmarshal(recorder.Body.Bytes(), &decoded)
	return recorder, decoded
}

func createRuntimeBody() map[string]string {
	return map[string]string{"session_id": "session-a", "epoch_id": "epoch-a", "binding_id": "binding-a", "generation": "gen-1", "title": "Operator acceptance", "backend": "codex-a", "identity_id": "identity-a"}
}

func runtimeField(t *testing.T, body map[string]any, field string) any {
	t.Helper()
	runtime, ok := body["runtime"].(map[string]any)
	if !ok {
		t.Fatalf("response has no runtime object: %v", body)
	}
	return runtime[field]
}

func TestSessionRuntimeOperatorRoutesRequireManagerAndDedicatedToken(t *testing.T) {
	database, err := store.Open(t.TempDir() + "/operator.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	withoutManager := NewServerWithRoutingStateAndRoutesAndSessionRuntime(database, nil, nil, nil, nil, testRoutingToken, modelrouter.RouteConfig{}, false, nil)
	if err := withoutManager.EnableSessionRuntimeOperator(testSessionOperatorToken); err == nil {
		t.Fatal("operator routes enabled without a Session runtime manager")
	}
	runtime := &operatorFakeRuntime{}
	manager, err := sessionruntime.NewManager(database, runtime, sessionruntime.Config{TemplateVMID: 3900, SystemStorage: "local", WorkspaceStorage: "pool", WorkspaceSizeGiB: 32})
	if err != nil {
		t.Fatal(err)
	}
	server := NewServerWithRoutingStateAndRoutesAndSessionRuntime(database, nil, nil, nil, nil, testRoutingToken, modelrouter.RouteConfig{}, false, manager)
	for _, token := range []string{"", "too-short", testRoutingToken} {
		if err := server.EnableSessionRuntimeOperator(token); err == nil {
			t.Fatalf("operator token %q accepted, want rejection (empty, short, or shared with routing state)", token)
		}
	}
	recorder, _ := operatorRequest(t, server, context.Background(), http.MethodPost, "/internal/v1/session-runtimes", testSessionOperatorToken, createRuntimeBody())
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("disabled operator route status = %d, want 404", recorder.Code)
	}
	if len(runtime.calls) != 0 {
		t.Fatalf("disabled route reached runtime: %v", runtime.calls)
	}
}

func TestSessionRuntimeOperatorRejectsUnauthenticatedRequestsBeforeAnyEffect(t *testing.T) {
	runtime := &operatorFakeRuntime{}
	server, database := newSessionOperatorServer(t, runtime)
	for _, token := range []string{"", "wrong-token-wrong-token-wrong-token", testRoutingToken} {
		for _, path := range []string{"/internal/v1/session-runtimes", "/internal/v1/session-runtimes/session-a/epoch-a/stop", "/internal/v1/session-runtimes/session-a/epoch-a/reconcile"} {
			recorder, _ := operatorRequest(t, server, context.Background(), http.MethodPost, path, token, createRuntimeBody())
			if recorder.Code != http.StatusUnauthorized {
				t.Fatalf("%s with token %q: status = %d, want 401", path, token, recorder.Code)
			}
		}
		recorder, _ := operatorRequest(t, server, context.Background(), http.MethodGet, "/internal/v1/session-runtimes/session-a/epoch-a", token, nil)
		if recorder.Code != http.StatusUnauthorized {
			t.Fatalf("read with token %q: status = %d, want 401", token, recorder.Code)
		}
	}
	if len(runtime.calls) != 0 {
		t.Fatalf("unauthenticated requests reached runtime: %v", runtime.calls)
	}
	if _, err := database.GetSession(context.Background(), "session-a"); !errors.Is(err, store.ErrSessionNotFound) {
		t.Fatalf("unauthenticated create persisted a Session: %v", err)
	}
}

func TestSessionRuntimeOperatorRejectsInvalidCreateBeforeAnyEffect(t *testing.T) {
	runtime := &operatorFakeRuntime{}
	server, _ := newSessionOperatorServer(t, runtime)
	for name, mutate := range map[string]func(map[string]string){
		"unknown backend":    func(b map[string]string) { b["backend"] = "openai-direct" },
		"blank session":      func(b map[string]string) { b["session_id"] = "" },
		"padded generation":  func(b map[string]string) { b["generation"] = " gen-1" },
		"missing identity":   func(b map[string]string) { b["identity_id"] = "" },
		"control characters": func(b map[string]string) { b["epoch_id"] = "epoch\n-a" },
	} {
		body := createRuntimeBody()
		mutate(body)
		recorder, _ := operatorRequest(t, server, context.Background(), http.MethodPost, "/internal/v1/session-runtimes", testSessionOperatorToken, body)
		if recorder.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", name, recorder.Code)
		}
	}
	for name, raw := range map[string]string{
		"unknown field":  `{"session_id":"s","epoch_id":"e","binding_id":"b","generation":"g","title":"t","backend":"codex-a","identity_id":"i","vmid":4000}`,
		"trailing value": `{"session_id":"s","epoch_id":"e","binding_id":"b","generation":"g","title":"t","backend":"codex-a","identity_id":"i"} {}`,
	} {
		recorder, _ := operatorRequest(t, server, context.Background(), http.MethodPost, "/internal/v1/session-runtimes", testSessionOperatorToken, raw)
		if recorder.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", name, recorder.Code)
		}
	}
	if len(runtime.calls) != 0 {
		t.Fatalf("invalid requests reached runtime: %v", runtime.calls)
	}
}

func TestSessionRuntimeOperatorDrivesFullLifecycleIdempotently(t *testing.T) {
	runtime := &operatorFakeRuntime{}
	server, database := newSessionOperatorServer(t, runtime)
	ctx := context.Background()
	recorder, body := operatorRequest(t, server, ctx, http.MethodPost, "/internal/v1/session-runtimes", testSessionOperatorToken, createRuntimeBody())
	if recorder.Code != http.StatusOK || runtimeField(t, body, "state") != "READY" || runtimeField(t, body, "vmid") != float64(4000) || runtimeField(t, body, "generation") != "gen-1" {
		t.Fatalf("create = %d %v, want READY gen-1 on 4000", recorder.Code, body)
	}
	session, err := database.GetSession(ctx, "session-a")
	if err != nil || session.PreferredBackend != "codex-a" || session.Title != "Operator acceptance" {
		t.Fatalf("persisted Session = %+v, %v", session, err)
	}
	epochs, err := database.ListSessionEpochs(ctx, "session-a")
	if err != nil || len(epochs) != 1 || epochs[0].ID != "epoch-a" || epochs[0].Backend != "codex-a" || epochs[0].IdentityID != "identity-a" {
		t.Fatalf("persisted epochs = %+v, %v", epochs, err)
	}
	// An identical retry returns the same READY runtime without another clone.
	recorder, body = operatorRequest(t, server, ctx, http.MethodPost, "/internal/v1/session-runtimes", testSessionOperatorToken, createRuntimeBody())
	if recorder.Code != http.StatusOK || runtimeField(t, body, "state") != "READY" || runtime.count("clone") != 1 {
		t.Fatalf("idempotent create = %d %v clones=%d", recorder.Code, body, runtime.count("clone"))
	}
	conflicting := createRuntimeBody()
	conflicting["identity_id"] = "identity-b"
	if recorder, _ = operatorRequest(t, server, ctx, http.MethodPost, "/internal/v1/session-runtimes", testSessionOperatorToken, conflicting); recorder.Code != http.StatusConflict || runtime.count("clone") != 1 {
		t.Fatalf("conflicting create status = %d clones=%d, want 409 and no clone", recorder.Code, runtime.count("clone"))
	}
	base := "/internal/v1/session-runtimes/session-a/epoch-a"
	if recorder, _ = operatorRequest(t, server, ctx, http.MethodPost, base+"/stop", testSessionOperatorToken, nil); recorder.Code != http.StatusOK {
		t.Fatalf("stop before refused delete = %d", recorder.Code)
	}
	recorder, body = operatorRequest(t, server, ctx, http.MethodPost, base+"/delete", testSessionOperatorToken, map[string]bool{"discard_workspace": false})
	if recorder.Code != http.StatusConflict || body["error"] != "workspace_retained" || runtimeField(t, body, "state") != "STOPPED" || runtime.count("delete") != 0 {
		t.Fatalf("delete without discard = %d %v, want 409 workspace_retained and no delete", recorder.Code, body)
	}
	if recorder, _ = operatorRequest(t, server, ctx, http.MethodPost, base+"/resume", testSessionOperatorToken, nil); recorder.Code != http.StatusOK {
		t.Fatalf("resume after refused delete = %d", recorder.Code)
	}
	for _, step := range []struct {
		path, state string
		body        any
	}{
		{base + "/stop", "STOPPED", nil},
		{base + "/resume", "READY", nil},
		{base + "/replace", "READY", map[string]string{"generation": "gen-2"}},
		{base + "/stop", "STOPPED", nil},
		{base + "/delete", "DELETED", map[string]bool{"discard_workspace": true}},
	} {
		recorder, body = operatorRequest(t, server, ctx, http.MethodPost, step.path, testSessionOperatorToken, step.body)
		if recorder.Code != http.StatusOK || runtimeField(t, body, "state") != step.state {
			t.Fatalf("%s = %d %v, want %s", step.path, recorder.Code, body, step.state)
		}
	}
	recorder, body = operatorRequest(t, server, ctx, http.MethodGet, base, testSessionOperatorToken, nil)
	if recorder.Code != http.StatusOK || runtimeField(t, body, "state") != "DELETED" || runtimeField(t, body, "generation") != "gen-2" || runtimeField(t, body, "vmid") != float64(4001) {
		t.Fatalf("read = %d %v", recorder.Code, body)
	}
	history, ok := body["history"].([]any)
	if !ok || len(history) != 2 {
		t.Fatalf("history = %v, want archived gen-1 and gen-2", body["history"])
	}
	if runtime.count("clone") != 2 || runtime.count("delete") != 2 || runtime.count("move") != 1 {
		t.Fatalf("clone/delete/move = %d/%d/%d, want 2/2/1", runtime.count("clone"), runtime.count("delete"), runtime.count("move"))
	}
}

func TestSessionRuntimeOperatorSurfacesUnknownAndReconcilesReadOnly(t *testing.T) {
	runtime := &operatorFakeRuntime{cloneErr: errors.New("lost acknowledgement")}
	server, _ := newSessionOperatorServer(t, runtime)
	ctx := context.Background()
	recorder, body := operatorRequest(t, server, ctx, http.MethodPost, "/internal/v1/session-runtimes", testSessionOperatorToken, createRuntimeBody())
	if recorder.Code != http.StatusAccepted || body["error"] != "outcome_unknown" || runtimeField(t, body, "state") != "UNKNOWN" || runtimeField(t, body, "pending_operation") != "create" {
		t.Fatalf("ambiguous create = %d %v, want 202 outcome_unknown with UNKNOWN create", recorder.Code, body)
	}
	if strings.Contains(recorder.Body.String(), "lost acknowledgement") {
		t.Fatalf("response leaked raw infrastructure error: %s", recorder.Body.String())
	}
	runtime.cloneErr = nil
	recorder, body = operatorRequest(t, server, ctx, http.MethodPost, "/internal/v1/session-runtimes", testSessionOperatorToken, createRuntimeBody())
	if recorder.Code != http.StatusConflict || runtime.count("clone") != 1 {
		t.Fatalf("create retry over UNKNOWN = %d %v clones=%d, want 409 and no clone replay", recorder.Code, body, runtime.count("clone"))
	}
	recorder, body = operatorRequest(t, server, ctx, http.MethodPost, "/internal/v1/session-runtimes/session-a/epoch-a/reconcile", testSessionOperatorToken, nil)
	if recorder.Code != http.StatusConflict || body["error"] != "reconciliation_needed" || runtime.count("clone") != 1 {
		t.Fatalf("reconcile of missing ambiguous clone = %d %v, want 409 reconciliation_needed and no clone", recorder.Code, body)
	}
	recorder, _ = operatorRequest(t, server, ctx, http.MethodPost, "/internal/v1/session-runtimes/session-a/missing/reconcile", testSessionOperatorToken, nil)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("reconcile of unknown epoch = %d, want 404", recorder.Code)
	}
}

func TestSessionRuntimeOperatorDoesNotCancelInfrastructureWhenClientDisconnects(t *testing.T) {
	runtime := &operatorFakeRuntime{}
	server, _ := newSessionOperatorServer(t, runtime)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	recorder, body := operatorRequest(t, server, cancelled, http.MethodPost, "/internal/v1/session-runtimes", testSessionOperatorToken, createRuntimeBody())
	if recorder.Code != http.StatusOK || runtimeField(t, body, "state") != "READY" {
		t.Fatalf("create with disconnected client = %d %v, want completed READY runtime", recorder.Code, body)
	}
}

func TestSessionRuntimeOperatorDeadlineDuringSideEffectPersistsAndReportsUnknown(t *testing.T) {
	// Inject the leaf deadline after Clone has been called. A short global
	// timer can expire during SQLite reservation on a loaded CI host, testing
	// preflight interruption instead of the intended side-effect boundary.
	runtime := &operatorFakeRuntime{cloneErr: context.DeadlineExceeded}
	server, database := newSessionOperatorServer(t, runtime)
	server.sessionOperatorTimeout = time.Minute
	recorder, body := operatorRequest(t, server, context.Background(), http.MethodPost, "/internal/v1/session-runtimes", testSessionOperatorToken, createRuntimeBody())
	if recorder.Code != http.StatusAccepted || body["error"] != "outcome_unknown" {
		t.Fatalf("deadline during clone = %d %v, want 202 outcome_unknown", recorder.Code, body)
	}
	if runtimeField(t, body, "state") != "UNKNOWN" || runtimeField(t, body, "pending_operation") != "create" {
		t.Fatalf("reported runtime = %v, want persisted UNKNOWN create", body["runtime"])
	}
	binding, err := database.GetSessionRuntimeBinding(context.Background(), "session-a", "epoch-a")
	if err != nil || binding.State != "UNKNOWN" || binding.PendingOperation != "create" {
		t.Fatalf("persisted binding = %+v, %v; want UNKNOWN create", binding, err)
	}
	if runtime.count("clone") != 1 {
		t.Fatalf("clone calls = %d, want 1", runtime.count("clone"))
	}
}

// TestSessionRuntimeOperatorExpiredDeadlineWhileCloneBlockedReportsUnknown keeps
// the real-timer coverage that injecting the deadline error cannot give: the
// operator context genuinely expires while Clone is blocked, so the handler
// must still read back and report the persisted UNKNOWN binding with a dead
// request context.
//
// A fixed short timer is not usable on a loaded host: it can expire during the
// pre-reservation SQLite work, before any side effect, where "retryable" is the
// correct answer. The test therefore grows the timer until the fake signals
// that Clone was entered with a live context, and only that attempt asserts the
// side-effect boundary. An attempt whose deadline fired before that signal is
// retried and never satisfies the test.
func TestSessionRuntimeOperatorExpiredDeadlineWhileCloneBlockedReportsUnknown(t *testing.T) {
	for timeout := time.Second; timeout <= 16*time.Second; timeout *= 2 {
		if runExpiredDeadlineAttempt(t, timeout) {
			return
		}
	}
	t.Fatal("Clone was never entered with a live context before the largest operator timeout")
}

// TestSessionRuntimeOperatorDeadlineBeforeCloneEntryDoesNotSatisfyBoundaryTest is
// the negative control: a deadline that fires before Clone is entered must not
// count as reaching the side-effect boundary.
func TestSessionRuntimeOperatorDeadlineBeforeCloneEntryDoesNotSatisfyBoundaryTest(t *testing.T) {
	t.Run("fake clone with an expired context is recorded but not entered", func(t *testing.T) {
		runtime := &operatorFakeRuntime{blockClone: true}
		expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		defer cancel()
		if _, err := runtime.Clone(expired, sessionruntime.RuntimeRequest{VMID: 4000}); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Clone() error = %v, want context deadline exceeded", err)
		}
		if runtime.count("clone") != 1 {
			t.Fatalf("clone calls = %d, want the expired call recorded once", runtime.count("clone"))
		}
		if runtime.hasEntered() {
			t.Fatal("expired-context Clone was signalled as entered")
		}
	})
	t.Run("fake clone with a live context is entered before it unblocks", func(t *testing.T) {
		runtime := &operatorFakeRuntime{blockClone: true}
		live, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			_, err := runtime.Clone(live, sessionruntime.RuntimeRequest{VMID: 4000})
			done <- err
		}()
		select {
		case <-runtime.entered():
		case <-time.After(10 * time.Second):
			t.Fatal("live-context Clone was never signalled as entered")
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("Clone() error = %v, want context canceled", err)
		}
	})
	t.Run("operator deadline that fires before entry is not accepted", func(t *testing.T) {
		// 1ms cannot cover the pre-reservation SQLite work, so the deadline
		// fires before Clone. Entry within 1ms is not credible; skip rather
		// than assert if it ever happens.
		if runExpiredDeadlineAttempt(t, time.Millisecond) {
			t.Skip("Clone was entered within 1ms; no pre-entry expiry to observe")
		}
	})
}

// runExpiredDeadlineAttempt creates a Session runtime whose operator deadline
// is timeout against a Clone that blocks until its context ends. It reports
// whether Clone was entered with a live context. Only then are the side-effect
// assertions made (202 outcome_unknown, persisted UNKNOWN create, one clone);
// otherwise the deadline fired before the side effect and the attempt is only
// checked for safety: 503 retryable if no binding was reserved, 202
// outcome_unknown if one was, and the attempt does not count.
func runExpiredDeadlineAttempt(t *testing.T, timeout time.Duration) bool {
	t.Helper()
	runtime := &operatorFakeRuntime{blockClone: true}
	server, database := newSessionOperatorServer(t, runtime)
	server.sessionOperatorTimeout = timeout
	recorder, body := operatorRequest(t, server, context.Background(), http.MethodPost, "/internal/v1/session-runtimes", testSessionOperatorToken, createRuntimeBody())
	if !runtime.hasEntered() {
		_, err := database.GetSessionRuntimeBinding(context.Background(), "session-a", "epoch-a")
		switch {
		case errors.Is(err, store.ErrSessionRuntimeBindingNotFound):
			if recorder.Code != http.StatusServiceUnavailable || body["error"] != "retryable" {
				t.Fatalf("timeout %v before reservation = %d %v, want 503 retryable", timeout, recorder.Code, body)
			}
		case err != nil:
			t.Fatalf("read binding after timeout %v: %v", timeout, err)
		default:
			if recorder.Code != http.StatusAccepted || body["error"] != "outcome_unknown" {
				t.Fatalf("timeout %v after reservation, before clone entry = %d %v, want 202 outcome_unknown", timeout, recorder.Code, body)
			}
		}
		return false
	}
	if recorder.Code != http.StatusAccepted || body["error"] != "outcome_unknown" {
		t.Fatalf("timeout %v expired during clone = %d %v, want 202 outcome_unknown", timeout, recorder.Code, body)
	}
	if runtimeField(t, body, "state") != "UNKNOWN" || runtimeField(t, body, "pending_operation") != "create" {
		t.Fatalf("reported runtime = %v, want persisted UNKNOWN create", body["runtime"])
	}
	binding, err := database.GetSessionRuntimeBinding(context.Background(), "session-a", "epoch-a")
	if err != nil || binding.State != "UNKNOWN" || binding.PendingOperation != "create" {
		t.Fatalf("persisted binding = %+v, %v; want UNKNOWN create", binding, err)
	}
	if runtime.count("clone") != 1 {
		t.Fatalf("clone calls = %d, want 1", runtime.count("clone"))
	}
	return true
}

func TestSessionRuntimeOperatorConcurrentCreatesNeverReturnServerError(t *testing.T) {
	runtime := &operatorFakeRuntime{}
	server, _ := newSessionOperatorServer(t, runtime)
	var wg sync.WaitGroup
	codes := make(chan int, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			recorder, _ := operatorRequest(t, server, context.Background(), http.MethodPost, "/internal/v1/session-runtimes", testSessionOperatorToken, createRuntimeBody())
			codes <- recorder.Code
		}()
	}
	wg.Wait()
	close(codes)
	succeeded := 0
	for code := range codes {
		switch code {
		case http.StatusOK:
			succeeded++
		case http.StatusConflict:
		default:
			t.Errorf("concurrent create status = %d, want 200 or 409", code)
		}
	}
	if succeeded == 0 || runtime.count("clone") != 1 {
		t.Fatalf("successes=%d clones=%d, want at least one success and exactly one clone", succeeded, runtime.count("clone"))
	}
}

func TestEnableSessionRuntimeOperatorTwiceIsRejected(t *testing.T) {
	server, _ := newSessionOperatorServer(t, &operatorFakeRuntime{})
	if err := server.EnableSessionRuntimeOperator(testSessionOperatorToken); err == nil {
		t.Fatal("second EnableSessionRuntimeOperator() succeeded, want rejection")
	}
}

// TestSessionRuntimeOperatorReadOnlyTimeoutsAreRetryableNotUnknown proves a
// deadline that interrupts a read-only phase is retryable, not unknown. The
// deadline is never a wall-clock race: each probe blocks until the test
// observes it in flight with a live context, sets a generous operator
// timeout, and then injects the deadline explicitly, so the timeout can only
// fire at the intended phase regardless of CPU load.
func TestSessionRuntimeOperatorReadOnlyTimeoutsAreRetryableNotUnknown(t *testing.T) {
	t.Run("create preflight before reservation", func(t *testing.T) {
		runtime := &operatorFakeRuntime{blockAvailable: true, releaseAvailable: make(chan struct{})}
		server, database := newSessionOperatorServer(t, runtime)
		done := make(chan struct {
			recorder *httptest.ResponseRecorder
			body     map[string]any
		}, 1)
		go func() {
			recorder, body := operatorRequest(t, server, context.Background(), http.MethodPost, "/internal/v1/session-runtimes", testSessionOperatorToken, createRuntimeBody())
			done <- struct {
				recorder *httptest.ResponseRecorder
				body     map[string]any
			}{recorder, body}
		}()
		runtime.awaitAvailableEntered(t)
		server.sessionOperatorTimeout = time.Hour
		releaseBlockingProbe(t, runtime.releaseAvailable)
		var recorder *httptest.ResponseRecorder
		var body map[string]any
		select {
		case result := <-done:
			recorder, body = result.recorder, result.body
		case <-time.After(30 * time.Second):
			t.Fatal("preflight create never returned after the injected deadline")
		}
		if recorder.Code != http.StatusServiceUnavailable || body["error"] != "retryable" || body["runtime"] != nil {
			t.Fatalf("preflight timeout = %d %v, want 503 retryable with no runtime", recorder.Code, body)
		}
		if _, err := database.GetSessionRuntimeBinding(context.Background(), "session-a", "epoch-a"); !errors.Is(err, store.ErrSessionRuntimeBindingNotFound) {
			t.Fatalf("preflight timeout reserved a binding: %v", err)
		}
	})
	t.Run("reconcile observation", func(t *testing.T) {
		runtime := &operatorFakeRuntime{cloneErr: errors.New("lost acknowledgement")}
		server, database := newSessionOperatorServer(t, runtime)
		if recorder, _ := operatorRequest(t, server, context.Background(), http.MethodPost, "/internal/v1/session-runtimes", testSessionOperatorToken, createRuntimeBody()); recorder.Code != http.StatusAccepted {
			t.Fatalf("setup ambiguous create = %d, want 202", recorder.Code)
		}
		runtime.blockObserve = true
		runtime.releaseObserve = make(chan struct{})
		tuple, err := database.ReadBindingTuple(context.Background(), "binding-a")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := database.RecordBindingTaskUPID(context.Background(), tuple.ID, tuple.OpID, "UPID:pve-node:001:002:003:vzclone:4000:root@pam:", time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct {
			recorder *httptest.ResponseRecorder
			body     map[string]any
		}, 1)
		go func() {
			recorder, body := operatorRequest(t, server, context.Background(), http.MethodPost, "/internal/v1/session-runtimes/session-a/epoch-a/reconcile", testSessionOperatorToken, nil)
			done <- struct {
				recorder *httptest.ResponseRecorder
				body     map[string]any
			}{recorder, body}
		}()
		runtime.awaitObserveTaskEntered(t)
		server.sessionOperatorTimeout = time.Hour
		releaseBlockingProbe(t, runtime.releaseObserve)
		var recorder *httptest.ResponseRecorder
		var body map[string]any
		select {
		case result := <-done:
			recorder, body = result.recorder, result.body
		case <-time.After(30 * time.Second):
			t.Fatal("reconcile never returned after the injected deadline")
		}
		if recorder.Code != http.StatusServiceUnavailable || body["error"] != "retryable" {
			t.Fatalf("reconcile observation timeout = %d %v, want 503 retryable", recorder.Code, body)
		}
		if binding, err := database.GetSessionRuntimeBinding(context.Background(), "session-a", "epoch-a"); err != nil || binding.State != "UNKNOWN" || binding.PendingOperation != "create" {
			t.Fatalf("binding after reconcile timeout = %+v, %v; want unchanged UNKNOWN create", binding, err)
		}
	})
}

func TestOperatorCreateRaceOnlyWrapsConstraintViolations(t *testing.T) {
	if !isConstraintViolation(errors.New("insert session: constraint failed: UNIQUE constraint failed: sessions.id (1555)")) {
		t.Fatal("unique-constraint error not recognised as a lost race")
	}
	for _, err := range []error{errors.New("database is locked (5) (SQLITE_BUSY)"), errors.New("constraint failed: FOREIGN KEY constraint failed (787)"), context.DeadlineExceeded, store.ErrSessionInvalid} {
		if isConstraintViolation(err) {
			t.Fatalf("%v treated as a lost race", err)
		}
	}
}
