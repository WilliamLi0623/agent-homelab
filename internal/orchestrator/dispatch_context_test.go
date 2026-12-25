package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/capacity"
	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// dispatchContextProxmox is a fake Proxmox API that provisions workers. The
// hooks run inside the matching request, after it was counted.
type dispatchContextProxmox struct {
	mu          sync.Mutex
	clones      int
	starts      int
	onInventory func(*http.Request)
	// cloneDone reports whether the clone task has stopped; nil means yes.
	cloneDone func() bool
}

func (p *dispatchContextProxmox) counts() (clones, starts int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.clones, p.starts
}

func (p *dispatchContextProxmox) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	const upid = "UPID:pve-node:00000001:00000002:00000003:%s:%s:root@pam:"
	switch {
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/cluster/resources"):
		if p.onInventory != nil {
			p.onInventory(r)
		}
		fmt.Fprint(w, `{"data":[]}`)
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/clone"):
		p.mu.Lock()
		p.clones++
		p.mu.Unlock()
		fmt.Fprintf(w, `{"data":"`+upid+`"}`, "vzclone", "3900")
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/status/start"):
		p.mu.Lock()
		p.starts++
		p.mu.Unlock()
		parts := strings.Split(r.URL.Path, "/")
		fmt.Fprintf(w, `{"data":"`+upid+`"}`, "vzstart", parts[len(parts)-3])
	case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/tasks/"):
		if strings.Contains(r.URL.Path, ":vzclone:") && p.cloneDone != nil && !p.cloneDone() {
			fmt.Fprint(w, `{"data":{"status":"running"}}`)
			return
		}
		fmt.Fprint(w, `{"data":{"status":"stopped","exitstatus":"OK"}}`)
	default:
		w.WriteHeader(http.StatusInternalServerError)
	}
}

func dispatchContextAdapter(t *testing.T, db *store.Store, api *dispatchContextProxmox) *CapacityAdapter {
	t.Helper()
	server := httptest.NewServer(api)
	t.Cleanup(server.Close)
	workers := capacity.VMIDRange{Min: capacity.WorkerVMIDMin, Max: capacity.WorkerVMIDMax}
	runtime := capacity.NewProxmoxRuntime(capacity.ProxmoxConfig{BaseURL: server.URL, Node: "pve-node", Range: workers, Client: server.Client()})
	return NewCapacityAdapterWithConfig(db, capacity.NewManager(runtime, workers), CapacityAdapterConfig{TemplateVMID: 3900, Priority: 1})
}

func requireNoClaim(t *testing.T, db *store.Store, taskID, attemptID string) {
	t.Helper()
	claim, err := db.GetCapacityClaim(context.Background(), taskID, attemptID)
	if !errors.Is(err, store.ErrCapacityClaimNotFound) {
		phase, _ := db.CapacityAdmissionPhase(context.Background(), taskID, attemptID)
		t.Fatalf("withdrawn reservation is still recorded: claim=%+v phase=%s err=%v", claim, phase, err)
	}
	if phase, err := db.CapacityAdmissionPhase(context.Background(), taskID, attemptID); err == nil {
		t.Fatalf("withdrawn reservation kept admission phase %s", phase)
	}
}

func requireReadyClaim(t *testing.T, db *store.Store, taskID, attemptID string) {
	t.Helper()
	claim, err := db.GetCapacityClaim(context.Background(), taskID, attemptID)
	if err != nil {
		t.Fatal(err)
	}
	phase, err := db.CapacityAdmissionPhase(context.Background(), taskID, attemptID)
	if err != nil || claim.State != store.CapacityClaimed || phase != "READY" {
		t.Fatalf("claim=%s phase=%s err=%v, want CLAIMED/READY", claim.State, phase, err)
	}
}

// A caller that goes away during the read-only preflight has submitted
// nothing, so its reservation is withdrawn and the attempt stays dispatchable.
func TestCallerCancelledDuringPreflightWithdrawsReservation(t *testing.T) {
	t.Parallel()
	db, _, task, attempt := p18Fixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	api := &dispatchContextProxmox{onInventory: func(r *http.Request) {
		if ctx.Err() == nil {
			cancel()
			<-r.Context().Done()
		}
	}}
	adapter := dispatchContextAdapter(t, db, api)
	request := ClaimRequest{TaskID: task.ID, AttemptID: attempt.ID}
	if _, err := adapter.Create(ctx, request); !errors.Is(err, ErrCapacityPreflightUnavailable) || errors.Is(err, ErrCapacityLedgerReconciliation) {
		t.Fatalf("cancelled preflight error = %v, want a clean ErrCapacityPreflightUnavailable", err)
	}
	requireNoClaim(t, db, task.ID, attempt.ID)
	if clones, _ := api.counts(); clones != 0 {
		t.Fatalf("clones = %d, want none", clones)
	}
	if _, err := adapter.Create(context.Background(), request); err != nil {
		t.Fatalf("dispatch after the withdrawn one: %v", err)
	}
	requireReadyClaim(t, db, task.ID, attempt.ID)
}

// Clones run one at a time. A caller that goes away while another clone holds
// the slot has submitted nothing either: its claim must not be stranded.
func TestCallerCancelledWhileWaitingForCloneWithdrawsReservation(t *testing.T) {
	t.Parallel()
	db, _, firstTask, firstAttempt := p18Fixture(t)
	secondTask, _, err := db.CreateTask(context.Background(), domain.NewTask("queued-task", "owner/repo", "main", "change", "queued-request"))
	if err != nil {
		t.Fatal(err)
	}
	_, secondAttempt, err := db.StartAttempt(context.Background(), secondTask.ID, "worker")
	if err != nil {
		t.Fatal(err)
	}
	release, polled, queued := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	inventories := 0
	var api *dispatchContextProxmox
	api = &dispatchContextProxmox{
		onInventory: func(*http.Request) {
			api.mu.Lock()
			defer api.mu.Unlock()
			if inventories++; inventories == 2 {
				close(queued)
			}
		},
		cloneDone: func() bool {
			once.Do(func() { close(polled) })
			select {
			case <-release:
				return true
			default:
				return false
			}
		},
	}
	adapter := dispatchContextAdapter(t, db, api)
	first := make(chan error, 1)
	go func() {
		_, err := adapter.Create(context.Background(), ClaimRequest{TaskID: firstTask.ID, AttemptID: firstAttempt.ID})
		first <- err
	}()
	<-polled

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	request := ClaimRequest{TaskID: secondTask.ID, AttemptID: secondAttempt.ID}
	second := make(chan error, 1)
	go func() {
		_, err := adapter.Create(ctx, request)
		second <- err
	}()
	<-queued
	// Let the second dispatch get past its preflight and into the queue.
	time.Sleep(200 * time.Millisecond)
	cancel()
	if err := <-second; err == nil || errors.Is(err, ErrCapacityLedgerReconciliation) || errors.Is(err, capacity.ErrUnknown) {
		t.Fatalf("queued dispatch error = %v, want a clean refusal", err)
	}
	requireNoClaim(t, db, secondTask.ID, secondAttempt.ID)
	if clones, _ := api.counts(); clones != 1 {
		t.Fatalf("clones = %d, want only the running one", clones)
	}

	close(release)
	if err := <-first; err != nil {
		t.Fatalf("running dispatch: %v", err)
	}
	if _, err := adapter.Create(context.Background(), request); err != nil {
		t.Fatalf("dispatch after the withdrawn one: %v", err)
	}
	requireReadyClaim(t, db, secondTask.ID, secondAttempt.ID)
	if clones, starts := api.counts(); clones != 2 || starts != 2 {
		t.Fatalf("clones=%d starts=%d, want one of each per attempt", clones, starts)
	}
}

// Once the clone was submitted, a caller that goes away no longer stops the
// provisioning: the clone is observed to its end and the worker is recorded
// READY, by one clone and one start.
func TestCallerCancelledDuringCloneStillRecordsReadyWorker(t *testing.T) {
	t.Parallel()
	db, _, task, attempt := p18Fixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	polls := 0
	api := &dispatchContextProxmox{cloneDone: func() bool {
		cancel()
		polls++
		return polls > 1
	}}
	adapter := dispatchContextAdapter(t, db, api)
	if _, err := adapter.Create(ctx, ClaimRequest{TaskID: task.ID, AttemptID: attempt.ID}); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	requireReadyClaim(t, db, task.ID, attempt.ID)
	if clones, starts := api.counts(); clones != 1 || starts != 1 {
		t.Fatalf("clones=%d starts=%d, want 1 and 1", clones, starts)
	}
}

// cancellingRuntime cancels the caller inside one external operation and then
// returns that operation's scripted outcome.
type cancellingRuntime struct {
	startSettlementRuntime
	cancel   context.CancelFunc
	cancelIn string
}

func (r *cancellingRuntime) Create(ctx context.Context, request capacity.CreateRequest) (capacity.Node, error) {
	if r.cancelIn == "clone" {
		r.cancel()
	}
	return r.startSettlementRuntime.Create(ctx, request)
}

func (r *cancellingRuntime) Start(ctx context.Context, vmid int) error {
	if r.cancelIn == "start" {
		r.cancel()
	}
	return r.startSettlementRuntime.Start(ctx, vmid)
}

// Every provisioning outcome is recorded even though the caller is gone by the
// time the operation returns.
func TestProvisioningOutcomesAreRecordedForCancelledCaller(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		cancelIn            string
		cloneErr, startErr  error
		wantErr             error
		wantState, wantStep string
	}{
		"clone unknown":  {cancelIn: "clone", cloneErr: capacity.ErrUnknown, wantErr: capacity.ErrUnknown, wantState: store.CapacityUnknown, wantStep: "CLONE"},
		"clone rejected": {cancelIn: "clone", cloneErr: capacity.ErrRejected, wantErr: capacity.ErrRejected},
		"clone accepted": {cancelIn: "clone", wantState: store.CapacityClaimed, wantStep: "READY"},
		"start unknown":  {cancelIn: "start", startErr: capacity.ErrUnknown, wantErr: capacity.ErrUnknown, wantState: store.CapacityUnknown, wantStep: "START"},
		"start rejected": {cancelIn: "start", startErr: capacity.ErrRejected, wantErr: capacity.ErrRejected, wantState: store.CapacityClaimed, wantStep: "START_FAILED"},
		"start accepted": {cancelIn: "start", wantState: store.CapacityClaimed, wantStep: "READY"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db, _, task, attempt := p18Fixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			runtime := &cancellingRuntime{cancel: cancel, cancelIn: test.cancelIn}
			runtime.createErr, runtime.startErr = test.cloneErr, test.startErr
			workers := capacity.VMIDRange{Min: capacity.WorkerVMIDMin, Max: capacity.WorkerVMIDMax}
			adapter := NewCapacityAdapterWithConfig(db, capacity.NewManager(runtime, workers), CapacityAdapterConfig{TemplateVMID: 3900, Priority: 1})
			_, err := adapter.Create(ctx, ClaimRequest{TaskID: task.ID, AttemptID: attempt.ID})
			if !errors.Is(err, test.wantErr) || errors.Is(err, ErrCapacityLedgerReconciliation) {
				t.Fatalf("Create() error = %v, want %v with its outcome recorded", err, test.wantErr)
			}
			if test.wantState == "" {
				requireNoClaim(t, db, task.ID, attempt.ID)
				return
			}
			claim, err := db.GetCapacityClaim(context.Background(), task.ID, attempt.ID)
			if err != nil {
				t.Fatal(err)
			}
			phase, err := db.CapacityAdmissionPhase(context.Background(), task.ID, attempt.ID)
			if err != nil || claim.State != test.wantState || phase != test.wantStep {
				t.Fatalf("claim=%s phase=%s err=%v, want %s/%s", claim.State, phase, err, test.wantState, test.wantStep)
			}
			if countCalls(runtime.calls, "clone") != 1 || countCalls(runtime.calls, "start") > 1 {
				t.Fatalf("provisioning was repeated: %v", runtime.calls)
			}
		})
	}
}

type contextCapacity struct {
	fakeCapacity
	during func(context.Context)
}

func (c *contextCapacity) Create(ctx context.Context, request ClaimRequest) (Claim, error) {
	c.during(ctx)
	return c.fakeCapacity.Create(ctx, request)
}

type contextExecutor struct {
	fakeExecutor
	ctxErr error
}

func (e *contextExecutor) CreateJob(ctx context.Context, request k3s.JobRequest) (k3s.Job, error) {
	e.ctxErr = ctx.Err()
	return e.fakeExecutor.CreateJob(ctx, request)
}

// An admitted dispatch belongs to the Controller: a client that disconnects
// or times out while the worker is provisioned does not stop it halfway.
func TestDispatchFinishesAfterClientDisconnect(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var provisioningErr error
	bounded := false
	workers := &contextCapacity{during: func(provisioning context.Context) {
		cancel()
		provisioningErr = provisioning.Err()
		_, bounded = provisioning.Deadline()
	}}
	executor := &contextExecutor{}
	dispatch, err := New(workers, executor).Dispatch(ctx, Request{TaskID: "task-1", AttemptID: "attempt-1", Route: normalWorkerRoute()})
	if err != nil || dispatch.Job.ID != "job-1" {
		t.Fatalf("Dispatch() = %+v, %v", dispatch, err)
	}
	if provisioningErr != nil || executor.ctxErr != nil {
		t.Fatalf("client disconnect reached the dispatch: provisioning=%v job=%v", provisioningErr, executor.ctxErr)
	}
	if !bounded {
		t.Fatal("detached dispatch has no deadline")
	}
}

func TestDispatchOfDepartedClientStartsNothing(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	workers, executor := &fakeCapacity{}, &fakeExecutor{}
	if _, err := New(workers, executor).Dispatch(ctx, Request{TaskID: "task-1", AttemptID: "attempt-1", Route: normalWorkerRoute()}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Dispatch() error = %v, want context.Canceled", err)
	}
	if len(workers.claims) != 0 || len(executor.jobs) != 0 {
		t.Fatalf("departed client still dispatched: claims=%v jobs=%v", workers.claims, executor.jobs)
	}
}
