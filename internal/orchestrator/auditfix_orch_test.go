package orchestrator

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/capacity"
	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// Synthetic data only: every platform reply below is produced in memory.

func auditfixRaw(t *testing.T, path string, statements ...string) {
	t.Helper()
	raw, err := sql.Open("sqlite", path+"?_pragma=busy_timeout%3d5000")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	for _, statement := range statements {
		if _, err := raw.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
}

func auditfixCount(order []string, step string) int {
	n := 0
	for _, s := range order {
		if s == step {
			n++
		}
	}
	return n
}

// AUDIT finding 1 (P1) and FU-relliveness: a definitely refused Job create
// whose worker was released must leave a terminal, retryable attempt, across
// a failure injected at each local write after the teardown, without any
// second teardown or Job submission.
func TestDefiniteCreateRefusalLeavesATerminalRetryableAttempt(t *testing.T) {
	t.Parallel()
	for _, inject := range []struct{ name, trigger string }{
		{"uninterrupted", ""},
		{"lost-final-released-write", `CREATE TRIGGER auditfix_fail BEFORE UPDATE ON execution_handles WHEN NEW.state='RELEASED' BEGIN SELECT RAISE(ABORT,'synthetic settlement failure'); END`},
		{"lost-claim-delete", `CREATE TRIGGER auditfix_fail BEFORE DELETE ON capacity_nodes BEGIN SELECT RAISE(ABORT,'synthetic claim failure'); END`},
		{"lost-terminal-record", `CREATE TRIGGER auditfix_fail BEFORE UPDATE OF state ON task_attempts WHEN NEW.state='EXECUTION_FAILED' BEGIN SELECT RAISE(ABORT,'synthetic terminal failure'); END`},
	} {
		t.Run(inject.name, func(t *testing.T) {
			ctx := context.Background()
			f := newCreateRecoveryFixture(t)
			f.mode.Store("forbidden")
			if inject.trigger != "" {
				auditfixRaw(t, f.path, inject.trigger)
			}
			_, err := f.broker.Dispatch(ctx, Request{TaskID: f.task.ID, AttemptID: f.attempt.ID, ModelProfile: f.attempt.ModelProfile, Route: &f.route, Prompt: "initial", Repository: f.task.Repository, BaseRef: f.task.BaseRef, WorkspacePath: "/workspace/" + f.attempt.ID, ValidationCommand: []string{"true"}})
			if err == nil || errors.Is(err, k3s.ErrUnknown) || errors.Is(err, k3s.ErrUnknownUnresolved) {
				t.Fatalf("definite refusal dispatch error = %v", err)
			}
			if f.posts.Load() != 0 || f.jobReads.Load() == 0 {
				t.Fatalf("refusal was not a pre-POST definite refusal: posts=%d reads=%d", f.posts.Load(), f.jobReads.Load())
			}
			if inject.trigger != "" {
				auditfixRaw(t, f.path, `DROP TRIGGER auditfix_fail`)
			}
			f.restart(t)
			for i := 0; i < 3; i++ {
				f.pass(t)
			}
			attempt, err := f.db.GetAttempt(ctx, f.task.ID, f.attempt.ID)
			if err != nil || attempt.State != domain.AttemptExecutionFailed {
				t.Fatalf("released, refused attempt = %s (%v), want EXECUTION_FAILED", attempt.State, err)
			}
			task, err := f.db.GetTask(ctx, f.task.ID)
			if err != nil || task.State != domain.TaskFailed {
				t.Fatalf("task = %s (%v), want FAILED", task.State, err)
			}
			if _, err := f.db.GetCapacityClaim(ctx, f.task.ID, f.attempt.ID); !errors.Is(err, store.ErrCapacityClaimNotFound) {
				t.Fatalf("claim after recovery: %v", err)
			}
			handle, err := f.db.GetExecutionHandle(ctx, f.attempt.ID)
			if err != nil || handle.State != store.ExecutionHandleReleased || handle.OperationID != "" {
				t.Fatalf("release admission not settled: %+v %v", handle, err)
			}
			if got := auditfixCount(f.releaseOps.order, "destroy"); got != 1 || auditfixCount(f.releaseOps.order, "cordon") != 1 {
				t.Fatalf("teardown steps = %v, want exactly one teardown", f.releaseOps.order)
			}
			if f.posts.Load() != 0 || f.platform.createCalls != 1 || f.platform.startCalls != 1 {
				t.Fatalf("recovery replayed a mutation: posts=%d clone=%d start=%d", f.posts.Load(), f.platform.createCalls, f.platform.startCalls)
			}
			specs, err := f.db.ListPendingAttemptExecutionSpecs(ctx)
			if err != nil || len(specs) != 0 {
				t.Fatalf("terminal attempt still observed: %v %v", specs, err)
			}
			_, retry, err := f.db.RetryTask(ctx, f.task.ID)
			if err != nil || retry.ID == f.attempt.ID {
				t.Fatalf("fresh attempt refused after a definite refusal: %v", err)
			}
		})
	}
}

// The terminal record requires proof that no Job ever ran: a pinned Job or a
// release that has not completed is never turned into a refusal.
func TestReleasedUnstartedFailureRefusesWithoutProof(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newCreateRecoveryFixture(t)
	f.dispatch(t, false)
	if err := f.db.FailReleasedUnstartedAttempt(ctx, f.task.ID, f.attempt.ID); err == nil {
		t.Fatal("an admitted Job without a completed release was terminalized as never started")
	}
	attempt, err := f.db.GetAttempt(ctx, f.task.ID, f.attempt.ID)
	if err != nil || attempt.State != domain.AttemptCreated {
		t.Fatalf("attempt = %s %v", attempt.State, err)
	}
}

// raceRuntime pauses the owner at its preflight and the duplicate at its
// readiness observation, so both read the same reservation.
type raceRuntime struct {
	*adapterRuntime
	ownerAt, ownerGo, dupAt, dupGo chan struct{}
	blockObserve                   atomic.Bool
}

func (r *raceRuntime) TargetAvailable(context.Context, int) (bool, error) {
	close(r.ownerAt)
	<-r.ownerGo
	return true, nil
}
func (r *raceRuntime) Observe(ctx context.Context, vmid int) (capacity.Node, error) {
	if r.blockObserve.CompareAndSwap(true, false) {
		close(r.dupAt)
		<-r.dupGo
	}
	return r.adapterRuntime.Observe(ctx, vmid)
}

// AUDIT finding 2 (P2): a duplicate capacity request that read the reservation
// must not report readiness unless the claim is durably READY.
func TestDuplicateCapacityRequestRevalidatesDurableReadiness(t *testing.T) {
	t.Parallel()
	for _, lostReady := range []bool{true, false} {
		t.Run(map[bool]string{true: "lost-ready", false: "ready-control"}[lostReady], func(t *testing.T) {
			ctx := context.Background()
			db, path, task, attempt := p18Fixture(t)
			runtime := &raceRuntime{adapterRuntime: &adapterRuntime{}, ownerAt: make(chan struct{}), ownerGo: make(chan struct{}), dupAt: make(chan struct{}), dupGo: make(chan struct{})}
			manager := capacity.NewManager(runtime, capacity.VMIDRange{Min: 3000, Max: 3899})
			config := CapacityAdapterConfig{TemplateVMID: 3900, Priority: 1, ReleaseOperations: &adapterReleaseOps{}}
			request := ClaimRequest{TaskID: task.ID, AttemptID: attempt.ID}
			ownerDone := make(chan error, 1)
			go func() {
				_, err := NewCapacityAdapterWithConfig(db, manager, config).Create(ctx, request)
				ownerDone <- err
			}()
			<-runtime.ownerAt
			runtime.blockObserve.Store(true)
			dupDone := make(chan error, 1)
			go func() {
				_, err := NewCapacityAdapterWithConfig(db, manager, config).Create(ctx, request)
				dupDone <- err
			}()
			<-runtime.dupAt
			if lostReady {
				auditfixRaw(t, path, `CREATE TRIGGER auditfix_fail BEFORE UPDATE OF phase ON execution_capacity_admissions WHEN NEW.phase='READY' BEGIN SELECT RAISE(ABORT,'synthetic lost READY'); END`)
			}
			close(runtime.ownerGo)
			ownerErr := <-ownerDone
			if lostReady {
				auditfixRaw(t, path, `DROP TRIGGER auditfix_fail`)
				if ownerErr == nil {
					t.Fatal("owner reported success without READY")
				}
			} else if ownerErr != nil {
				t.Fatal(ownerErr)
			}
			close(runtime.dupGo)
			dupErr := <-dupDone
			phase, err := db.CapacityAdmissionPhase(ctx, task.ID, attempt.ID)
			if err != nil {
				t.Fatal(err)
			}
			stored, err := db.GetCapacityClaim(ctx, task.ID, attempt.ID)
			if err != nil {
				t.Fatal(err)
			}
			if dupErr == nil && (phase != "READY" || stored.State != store.CapacityClaimed) {
				t.Fatalf("duplicate reported readiness while the durable claim is %s/%s", stored.State, phase)
			}
			if !lostReady && dupErr != nil {
				t.Fatalf("duplicate of a durably READY claim refused: %v", dupErr)
			}
			if runtime.createCalls != 1 || runtime.startCalls != 1 {
				t.Fatalf("clone/start replayed: %d/%d", runtime.createCalls, runtime.startCalls)
			}
		})
	}
}

// auditfixCleanupTransport serves a complete, empty Kubernetes namespace and a
// Node that disappears after deletion, in the shapes a real API server sends:
// typed v1 Node replies and NotFound Status bodies for absent objects.
func auditfixCleanupTransport(t *testing.T, node string, calls *[]string) *http.Client {
	const complete = `{"kind":"PodList","apiVersion":"v1","items":[]}`
	return &http.Client{Transport: syntheticTransport(func(r *http.Request) (*http.Response, error) {
		switch {
		case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/nodes/"+node:
			*calls = append(*calls, "cordon")
			return syntheticReply(200, `{"kind":"Node","apiVersion":"v1","metadata":{"name":"`+node+`"},"spec":{"unschedulable":true}}`)
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/jobs/"):
			*calls = append(*calls, "read-job")
			return kubeNotFoundReply(r)
		case r.Method == http.MethodGet && (r.URL.Path == "/api/v1/namespaces/codex/pods" || r.URL.Path == "/api/v1/pods"):
			*calls = append(*calls, "list-pods")
			return syntheticReply(200, complete)
		case r.URL.Path == "/api/v1/nodes/"+node:
			*calls = append(*calls, r.Method+"-node")
			if r.Method == http.MethodDelete {
				return syntheticReply(200, `{"kind":"Node","apiVersion":"v1","metadata":{"name":"`+node+`"}}`)
			}
			return kubeNotFoundReply(r)
		default:
			t.Errorf("unexpected platform call %s %s", r.Method, r.URL.Path)
			return syntheticReply(500, `{}`)
		}
	})}
}

type auditfixPlatform struct {
	calls *[]string
	node  capacity.Node
}

func (p auditfixPlatform) VerifyIdentity(context.Context, capacity.Node) error {
	*p.calls = append(*p.calls, "verify-worker")
	return nil
}
func (p auditfixPlatform) Stop(context.Context, int) error {
	*p.calls = append(*p.calls, "stop-worker")
	return nil
}
func (p auditfixPlatform) Destroy(context.Context, int) error {
	*p.calls = append(*p.calls, "destroy-worker")
	return nil
}
func (p auditfixPlatform) Observe(context.Context, int) (capacity.Node, error) {
	*p.calls = append(*p.calls, "observe-worker")
	return capacity.Node{VMID: p.node.VMID, KubeNode: p.node.KubeNode, State: capacity.NodeStopped}, nil
}

// AUDIT finding 3 (P2): a cancellation before any Job was admitted completes
// through the production pinned cleanup.
func TestNeverStartedCancellationCompletesPinnedCleanup(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newCreateRecoveryFixture(t)
	request, err := f.control.PrepareJob(ctx, k3s.JobRequest{TaskID: f.task.ID, AttemptID: f.attempt.ID, Repository: f.task.Repository, BaseRef: "main", Prompt: "initial", ValidationCommand: []string{"true"}, WorkspacePath: "/workspace/" + f.attempt.ID, Route: &f.route})
	if err != nil || request.TaskID == "" {
		t.Fatal(err)
	}
	manager := capacity.NewManager(f.platform, capacity.VMIDRange{Min: 3000, Max: 3899})
	reserve, err := NewControlledCapacityAdapter(f.db, manager, CapacityAdapterConfig{TemplateVMID: 3900, Priority: 1, ReleaseOperations: &adapterReleaseOps{}}, f.control)
	if err != nil {
		t.Fatal(err)
	}
	claim, err := reserve.Create(ctx, ClaimRequest{TaskID: f.task.ID, AttemptID: f.attempt.ID})
	if err != nil {
		t.Fatal(err)
	}
	m := f.cancel(t)
	f.restart(t)
	var calls []string
	runtime := k3s.NewProductionKubernetesRuntime(k3s.KubernetesConfig{BaseURL: "https://example.invalid", HTTPClient: auditfixCleanupTransport(t, claim.KubeNode, &calls), DrainPollInterval: time.Millisecond, DrainTimeout: time.Second, Namespace: "codex", Token: "synthetic-api-token", WorkerImage: "worker:test", ServiceAccount: "worker", WorkerControlRoot: "/var/lib/control", WorkerPolicyPath: "/etc/worker/policy.json", WorkerPolicySecretName: "worker-policy", WorkerPolicySecretKey: "policy.json", LegacyAgentdUnfreeze: true})
	ops := NewReleaseOperations(runtime, auditfixPlatform{calls: &calls, node: capacity.Node{VMID: claim.VMID, KubeNode: claim.KubeNode}}).WithRouteSource(f.db).WithExecutionSource(f.db)
	adapter, err := NewControlledCapacityAdapter(f.db, manager, CapacityAdapterConfig{TemplateVMID: 3900, Priority: 1, ReleaseOperations: ops}, f.control)
	if err != nil {
		t.Fatal(err)
	}
	maintenance, err := NewExecutionMaintenance(f.db, f.control, adapter)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if err := maintenance.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	got, err := f.db.GetCancellation(ctx, m.ID)
	if err != nil || got.State != "SETTLED" || got.CleanupState != "DONE" {
		t.Fatalf("never-started cancellation cleanup = %+v %v (calls %v)", got, err, calls)
	}
	if _, err := f.db.GetCapacityClaim(ctx, f.task.ID, f.attempt.ID); !errors.Is(err, store.ErrCapacityClaimNotFound) {
		t.Fatalf("claim retained: %v", err)
	}
	if auditfixCount(calls, "destroy-worker") != 1 || f.posts.Load() != 0 {
		t.Fatalf("calls = %v posts=%d, want one destroy and no Job", calls, f.posts.Load())
	}
	task, err := f.db.GetTask(ctx, f.task.ID)
	if err != nil || task.State != domain.TaskCancelled {
		t.Fatalf("task = %s %v", task.State, err)
	}
}

// AUDIT finding 4 (P2): a failed read-only identity check before a resumed
// destructive step is not an UNKNOWN destroy; once the check succeeds the
// first destroy is submitted exactly once.
func TestReadOnlyIdentityFailureDoesNotInventUnknownDestroy(t *testing.T) {
	t.Parallel()
	ops, db, _, manager, config, claim := resumeAfterBoundary(t, store.ReleaseStepVerifyStopped)
	ops.identityErr = capacity.ErrUnknown
	if err := NewCapacityAdapterWithConfig(db, manager, config).Release(context.Background(), claim); !errors.Is(err, ErrCapacityReleaseUnsafe) {
		t.Fatalf("Release() = %v", err)
	}
	progress, err := db.GetReleaseProgress(context.Background(), "task", "attempt")
	if err != nil || progress.Step != store.ReleaseStepVerifyStopped || progress.State != store.ReleaseStateCompleted {
		t.Fatalf("progress = %s/%s (%v), want the completed VERIFY_STOPPED kept", progress.Step, progress.State, err)
	}
	if ops.calls["destroy"] != 0 {
		t.Fatal("destroy submitted without a fresh identity check")
	}
	ops.identityErr = nil
	if err := NewCapacityAdapterWithConfig(db, manager, config).Release(context.Background(), claim); err != nil {
		t.Fatalf("Release() after the identity check recovered = %v", err)
	}
	if ops.calls["destroy"] != 1 {
		t.Fatalf("destroy calls = %d, want 1", ops.calls["destroy"])
	}
}

type auditfixFailingWorker struct{}

func (auditfixFailingWorker) ReconcileMaintenance(context.Context, store.ExecutionMaintenance) error {
	return errors.New("synthetic worker unavailable")
}

// AUDIT finding 5 (P2): one failed pass does not end the background loop.
func TestObservationLoopSurvivesTransientPassFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, path, task, attempt := p18Fixture(t)
	if _, _, err := db.ClaimCapacity(ctx, store.CapacityClaimRequest{TaskID: task.ID, AttemptID: attempt.ID, Generation: deterministicGeneration(task.ID, attempt.ID), Priority: 1}); err != nil {
		t.Fatal(err)
	}
	auditfixRaw(t, path,
		`UPDATE task_attempts SET state='CANCELLED' WHERE id='`+attempt.ID+`'`,
		`CREATE TRIGGER auditfix_fail BEFORE INSERT ON execution_maintenance BEGIN SELECT RAISE(ABORT,'synthetic transient failure'); END`)
	maintenance, err := NewExecutionMaintenance(db, auditfixFailingWorker{}, &fakeCapacity{})
	if err != nil {
		t.Fatal(err)
	}
	loop := NewObservationLoop(db, NewLegacyResultConsumer(db, k3s.New(&p18Runtime{}, db), &fakeCapacity{})).WithMaintenance(maintenance)
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- loop.Run(runCtx, 5*time.Millisecond) }()
	select {
	case err := <-done:
		t.Fatalf("observation loop ended after a transient failure: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	auditfixRaw(t, path, `DROP TRIGGER auditfix_fail`)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := db.GetExecutionMaintenance(ctx, task.ID, attempt.ID); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("recovered database was never maintained again")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("Run() after cancellation = %v", err)
	}
}

// AUDIT finding 6 (P2): STOPPED evidence must name the expected worker.
func TestStoppedEvidenceMustNameTheExpectedWorker(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, observed string
		ok             bool
	}{
		{"matching-control", "codex-node", true},
		{"foreign-generation", "codex-other-node", false},
		{"missing-name", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proxmox := &releaseProxmoxFake{state: capacity.NodeStopped, name: tc.observed}
			operations := NewReleaseOperations(&releaseK3sFake{}, proxmox)
			node := capacity.Node{VMID: 3010, Generation: "gen-1", TaskID: "task-1", AttemptID: "attempt-1", KubeNode: "codex-node", State: capacity.NodeStopped}
			err := capacity.ReleaseWorker(context.Background(), node, operations)
			destroyed := auditfixCount(proxmox.calls, "destroy")
			if tc.ok && (err != nil || destroyed != 1) {
				t.Fatalf("matching worker: err=%v destroys=%d", err, destroyed)
			}
			if !tc.ok && (err == nil || destroyed != 0) {
				t.Fatalf("contradictory STOPPED evidence reached Destroy: err=%v calls=%v", err, proxmox.calls)
			}
		})
	}
}
