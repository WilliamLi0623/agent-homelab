package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/capacity"
	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

func jobStatusSuccess(name, uid string) string {
	return `{"kind":"Status","apiVersion":"v1","status":"Success","details":{"name":"` + name + `","uid":"` + uid + `"}}`
}

// admissionFixture is a resolved execution handle on the production runtime's
// deterministic Job identity, a capacity claim and a synthetic cluster that
// counts every Job DELETE and message POST.
type admissionFixture struct {
	db      *store.Store
	runtime *k3s.KubernetesRuntime
	task    string
	attempt string
	claim   Claim
	deletes *atomic.Int32
	posts   *atomic.Int32
}

func newAdmissionFixture(t *testing.T, deleteReply func(deletes int, jobID string) (int, string), jobGone func(deletes int) bool) admissionFixture {
	t.Helper()
	db, task, attempt := resultConsumerFixture(t)
	var deletes, posts atomic.Int32
	var podDeleted atomic.Bool
	jobID := (&k3s.KubernetesRuntime{}).JobName(task.ID, attempt.ID)
	runtime := k3s.NewKubernetesRuntime(k3s.KubernetesConfig{BaseURL: "https://example.invalid", Namespace: "codex", WorkerImage: "worker", ServiceAccount: "worker", Token: "synthetic", DrainTimeout: 200_000_000, DrainPollInterval: 1_000_000, HTTPClient: &http.Client{Transport: syntheticTransport(func(r *http.Request) (*http.Response, error) {
		name := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		switch {
		case r.Method == http.MethodDelete:
			if name == "pod" {
				podDeleted.Store(true)
			}
			n := int(deletes.Add(1))
			code, body := deleteReply(n, name)
			return syntheticReply(code, body)
		case r.Method == http.MethodPost:
			posts.Add(1)
			return syntheticReply(200, `{"thread_id":"t","events":[]}`)
		case strings.Contains(r.URL.Path, "/pods"):
			if podDeleted.Load() {
				return syntheticReply(200, `{"kind":"PodList","apiVersion":"v1","items":[]}`)
			}
			return syntheticReply(200, `{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"name":"pod","uid":"pod-uid","labels":{"task_id":"`+task.ID+`","attempt_id":"`+attempt.ID+`","executor":"k3s"},"ownerReferences":[{"kind":"Job","name":"`+jobID+`","uid":"original-uid"}]}}]}`)
		case jobGone(int(deletes.Load())):
			return kubeNotFoundReply(r)
		}
		return syntheticReply(200, `{"kind":"Job","apiVersion":"batch/v1","metadata":{"name":"`+name+`","uid":"original-uid","labels":{"task_id":"`+task.ID+`","attempt_id":"`+attempt.ID+`","executor":"k3s"}},"status":{"active":1}}`)
	})}})
	ctx := context.Background()
	operation, err := db.BeginExecutionOperation(ctx, "job-1", store.ExecutionOperationObserve, string(k3s.HandleRunning))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.ResolveExecutionOperation(ctx, attempt.ID, operation, jobID, string(k3s.HandleRunning)); err != nil {
		t.Fatal(err)
	}
	stored, err := db.GetCapacityClaim(ctx, task.ID, attempt.ID)
	if err != nil {
		t.Fatal(err)
	}
	node, err := capacity.DynamicHostname(stored.VMID, stored.Generation)
	if err != nil {
		t.Fatal(err)
	}
	return admissionFixture{db: db, runtime: runtime, task: task.ID, attempt: attempt.ID, deletes: &deletes, posts: &posts,
		claim: Claim{ID: stored.ID, TaskID: task.ID, AttemptID: attempt.ID, VMID: stored.VMID, Generation: stored.Generation, KubeNode: node}}
}

func (f admissionFixture) adapter(ops capacity.WorkerReleaseOperations) *CapacityAdapter {
	return NewCapacityAdapterWithConfig(f.db, capacity.NewManager(&adapterRuntime{}, capacity.VMIDRange{Min: 3000, Max: 3899}), CapacityAdapterConfig{Priority: 1, TemplateVMID: 3900, ReleaseOperations: ops})
}

// An executor CANCEL that is admitted after Release's entry check must not be
// able to leave an unresolved DELETE for DRAIN to repeat.
func TestReleaseAdmissionExcludesAnExecutorCancelAfterTheEntryCheck(t *testing.T) {
	t.Parallel()
	f := newAdmissionFixture(t, func(int, string) (int, string) { return 500, `{}` }, func(int) bool { return false })
	ctx := context.Background()
	jobID := f.runtime.JobName(f.task, f.attempt)
	adapter := f.adapter(&cleanupDrainOps{runtime: f.runtime})
	var cancelErr error
	adapter.beforeReleaseIntent = func() { cancelErr = k3s.New(f.runtime, f.db).Cancel(ctx, jobID) }
	releaseErr := adapter.Release(ctx, f.claim)
	if !errors.Is(cancelErr, k3s.ErrUnknownUnresolved) {
		t.Fatalf("a Cancel admitted after the release took its admission = %v, want ErrUnknownUnresolved", cancelErr)
	}
	if got := f.deletes.Load(); got != 1 {
		t.Fatalf("Job DELETE submissions = %d (release=%v), want only DRAIN's own", got, releaseErr)
	}
}

func TestExecutorOperationsAreRefusedForTheLifetimeOfARelease(t *testing.T) {
	t.Parallel()
	f := newAdmissionFixture(t, func(int, string) (int, string) { return 500, `{}` }, func(int) bool { return false })
	ctx := context.Background()
	jobID := f.runtime.JobName(f.task, f.attempt)
	if err := f.adapter(&cleanupDrainOps{runtime: f.runtime}).Release(ctx, f.claim); err == nil {
		t.Fatal("Release() succeeded although DRAIN's DELETE outcome is unknown")
	}
	executor := k3s.New(f.runtime, f.db)
	before := f.deletes.Load()
	if err := executor.Cancel(ctx, jobID); !errors.Is(err, k3s.ErrUnknownUnresolved) {
		t.Fatalf("Cancel() during an unresolved release = %v, want ErrUnknownUnresolved", err)
	}
	if err := executor.SendMessageForAttempt(ctx, f.attempt, "continue"); err == nil {
		t.Fatal("a message was admitted during an unresolved release")
	}
	if f.deletes.Load() != before || f.posts.Load() != 0 {
		t.Fatalf("submissions during an unresolved release: DELETEs %d -> %d, POSTs %d", before, f.deletes.Load(), f.posts.Load())
	}
	handle, err := f.db.GetExecutionHandle(ctx, f.attempt)
	if err != nil || !handle.Unresolved() || handle.OperationKind != store.ExecutionOperationRelease {
		t.Fatalf("handle = %+v (%v), want the release's admission held", handle, err)
	}
}

func TestReleaseAdmissionIsReleasedOnlyByTheCompletedRelease(t *testing.T) {
	t.Parallel()
	f := newAdmissionFixture(t,
		func(_ int, name string) (int, string) {
			if name == "pod" {
				return 200, jobStatusSuccess(name, "pod-uid")
			}
			return 200, jobStatusSuccess(name, "original-uid")
		},
		func(deletes int) bool { return deletes > 0 })
	ctx := context.Background()
	if err := f.adapter(&cleanupDrainOps{runtime: f.runtime}).Release(ctx, f.claim); err != nil {
		t.Fatalf("Release() = %v", err)
	}
	handle, err := f.db.GetExecutionHandle(ctx, f.attempt)
	if err != nil || handle.Unresolved() || handle.State != store.ExecutionHandleReleased {
		t.Fatalf("handle after a completed release = %+v (%v), want resolved RELEASED", handle, err)
	}
	progress, err := f.db.GetReleaseProgress(ctx, f.task, f.attempt)
	if err != nil || progress.Step != store.ReleaseStepDone {
		t.Fatalf("progress = %+v (%v), want DONE", progress, err)
	}
}

func TestUnprovenTaskStatusCannotReleaseTheVMID(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		receipt string
		status  string
	}{
		"stopped_without_exitstatus": {"UPID:pve-node:00000001:00000002:00000003:vzdestroy:3000:root@pam:", `{"data":{"status":"stopped"}}`},
		"foreign_guest_receipt":      {"UPID:pve-node:00000001:00000002:00000003:vzstart:3011:root@pam:", `{"data":{"status":"stopped","exitstatus":"OK"}}`},
		"duplicate_data_keys":        {"", `{"data":{"status":"stopped","exitstatus":"OK"}}`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			db, manager, config, claim := overlapFixture(t, store.ReleaseStepVerifyStopped, &overlapOps{})
			receipt := `{"data":"` + tc.receipt + `"}`
			if tc.receipt == "" {
				receipt = `{"data":"UPID:pve-node:00000001:00000002:00000003:vzdestroy:3000:root@pam:","data":"UPID:pve-node:00000001:00000002:00000003:vzstart:3011:root@pam:"}`
			}
			runtime := capacity.NewProxmoxRuntime(capacity.ProxmoxConfig{BaseURL: "https://example.invalid", Node: "pve-node", Range: capacity.VMIDRange{Min: 3000, Max: 3899}, Client: &http.Client{Transport: syntheticTransport(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodDelete {
					return syntheticReply(200, receipt)
				}
				return syntheticReply(200, tc.status)
			})}})
			config.ReleaseOperations = &proxmoxDestroyOps{runtime: runtime}
			err := NewCapacityAdapterWithConfig(db, manager, config).Release(context.Background(), claim)
			progress, progressErr := db.GetReleaseProgress(context.Background(), claim.TaskID, claim.AttemptID)
			_, claimErr := db.GetCapacityClaim(context.Background(), claim.TaskID, claim.AttemptID)
			if err == nil || progressErr != nil || progress.State != store.ReleaseStateUnknown || errors.Is(claimErr, store.ErrCapacityClaimNotFound) {
				t.Fatalf("an unproven destroy freed the VMID: release=%v progress=%s/%s claim=%v", err, progress.Step, progress.State, claimErr)
			}
		})
	}
}

type stubProxmoxLifecycle struct{}

func (stubProxmoxLifecycle) VerifyIdentity(context.Context, capacity.Node) error { return nil }
func (stubProxmoxLifecycle) Observe(context.Context, int) (capacity.Node, error) {
	return capacity.Node{State: capacity.NodeStopped}, nil
}
func (stubProxmoxLifecycle) Stop(context.Context, int) error    { return nil }
func (stubProxmoxLifecycle) Destroy(context.Context, int) error { return nil }

// A DRAIN cleanup deletes a Job: it must be bound to the attempt's complete
// frozen route like every other mutation of it.
func TestDrainCleanupIsBoundToTheFrozenRoute(t *testing.T) {
	t.Parallel()
	db, err := store.Open(t.TempDir() + "/route.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	task, _, err := db.CreateTask(ctx, domain.NewTask("route", "example.invalid/repo", "main", "route", "route"))
	if err != nil {
		t.Fatal(err)
	}
	snapshot := store.AttemptRouteSnapshot{Mode: "normal", Generation: 4, Role: "worker", Provider: "openai", Model: "gpt-6.3-astra", WireAPI: "responses", ReasoningEffort: "medium", BaseURL: "https://example.invalid/v1", SecretName: "gateway", SecretKey: "api-key"}
	_, attempt, err := db.StartAttemptWithRoute(ctx, task.ID, "worker", snapshot)
	if err != nil {
		t.Fatal(err)
	}
	jobID := (&k3s.KubernetesRuntime{}).JobName(task.ID, attempt.ID)
	expected, err := k3s.ExpectedRouteLabels(ctx, db, task.ID, attempt.ID)
	if err != nil || len(expected) == 0 {
		t.Fatalf("expected route labels = %v, %v", expected, err)
	}
	for name, labelsFor := range map[string]func() map[string]string{
		"foreign_route": func() map[string]string {
			labels := map[string]string{"task_id": task.ID, "attempt_id": attempt.ID, "executor": "k3s"}
			for key, value := range expected {
				labels[key] = value
			}
			labels["codex-route-fingerprint"] = "foreign"
			return labels
		},
		"stripped_route": func() map[string]string {
			return map[string]string{"task_id": task.ID, "attempt_id": attempt.ID, "executor": "k3s"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			var deletes atomic.Int32
			labels, _ := json.Marshal(labelsFor())
			runtime := k3s.NewKubernetesRuntime(k3s.KubernetesConfig{BaseURL: "https://example.invalid", Namespace: "codex", WorkerImage: "worker", ServiceAccount: "worker", Token: "synthetic", HTTPClient: &http.Client{Transport: syntheticTransport(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodDelete {
					deletes.Add(1)
					return syntheticReply(200, jobStatusSuccess(jobID, "original-uid"))
				}
				return syntheticReply(200, `{"kind":"Job","apiVersion":"batch/v1","metadata":{"name":"`+jobID+`","uid":"original-uid","labels":`+string(labels)+`},"status":{"active":1}}`)
			})}})
			ops := NewReleaseOperations(runtime, stubProxmoxLifecycle{}).WithRouteSource(db)
			node := capacity.Node{VMID: 3010, Generation: "gen", TaskID: task.ID, AttemptID: attempt.ID, KubeNode: "node", State: capacity.NodeStopped}
			if err := ops.Drain(ctx, node); err == nil || deletes.Load() != 0 {
				t.Fatalf("Drain() = %v with %d DELETEs, want a refusal before any submission", err, deletes.Load())
			}
			// Without the route source the bound cleanup submits nothing either.
			unbound := NewReleaseOperations(runtime, stubProxmoxLifecycle{})
			if err := unbound.Drain(ctx, node); !errors.Is(err, ErrReleaseOperationsUnavailable) || deletes.Load() != 0 {
				t.Fatalf("Drain() without a route source = %v with %d DELETEs", err, deletes.Load())
			}
		})
	}
}

type podDrainOps struct {
	adapterReleaseOps
	runtime *k3s.KubernetesRuntime
}

func (o *podDrainOps) Drain(ctx context.Context, n capacity.Node) error {
	return o.runtime.Drain(ctx, n.KubeNode)
}

// One durable DRAIN intent submits each Pod DELETE once, however long the Pod
// takes to terminate.
func TestNativeReleaseDeletesAPodOncePerDrainIntent(t *testing.T) {
	t.Parallel()
	f := newAdmissionFixture(t, func(int, string) (int, string) { return 500, `{}` }, func(int) bool { return false })
	var deletes, lists atomic.Int32
	runtime := k3s.NewKubernetesRuntime(k3s.KubernetesConfig{BaseURL: "https://example.invalid", Namespace: "codex", WorkerImage: "worker", ServiceAccount: "worker", Token: "synthetic", DrainTimeout: 500_000_000, DrainPollInterval: 1_000_000, HTTPClient: &http.Client{Transport: syntheticTransport(func(r *http.Request) (*http.Response, error) {
		switch r.Method {
		case http.MethodPatch:
			return syntheticReply(200, `{"kind":"Node","apiVersion":"v1","metadata":{"name":"`+f.claim.KubeNode+`"},"spec":{"unschedulable":true}}`)
		case http.MethodDelete:
			if deletes.Add(1) > 1 {
				return syntheticReply(500, `{}`)
			}
			return syntheticReply(200, jobStatusSuccess("pod", "uid"))
		}
		if lists.Add(1) > 3 {
			return syntheticReply(200, `{"kind":"PodList","apiVersion":"v1","items":[]}`)
		}
		return syntheticReply(200, `{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"name":"pod","namespace":"default","uid":"uid"},"spec":{"nodeName":"`+f.claim.KubeNode+`"},"status":{"phase":"Running"}}]}`)
	})}})
	err := f.adapter(&podDrainOps{runtime: runtime}).Release(context.Background(), f.claim)
	if deletes.Load() != 1 || err != nil {
		progress, _ := f.db.GetReleaseProgress(context.Background(), f.task, f.attempt)
		t.Fatalf("Pod DELETE submissions = %d, release = %v, progress %s/%s; want one DELETE and a completed release", deletes.Load(), err, progress.Step, progress.State)
	}
}

func TestCompletedReleaseKeepsTheExecutionClosed(t *testing.T) {
	t.Parallel()
	f := newAdmissionFixture(t, func(int, string) (int, string) { return 500, `{}` }, func(int) bool { return false })
	ctx := context.Background()
	if err := f.adapter(&adapterReleaseOps{}).Release(ctx, f.claim); err != nil {
		t.Fatal(err)
	}
	executor := k3s.New(f.runtime, f.db)
	sendErr := executor.SendMessageForAttempt(ctx, f.attempt, "continue")
	_, observeErr := executor.Observe(ctx, f.attempt)
	handle, err := f.db.GetExecutionHandle(ctx, f.attempt)
	if err != nil || handle.State != store.ExecutionHandleReleased || f.posts.Load() != 0 || sendErr == nil || observeErr == nil {
		t.Fatalf("a completed release admits execution: send=%v observe=%v POSTs=%d handle=%+v (%v)", sendErr, observeErr, f.posts.Load(), handle, err)
	}
}

func TestCompletedReleaseWithoutAJobKeepsCreationClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, err := store.Open(t.TempDir() + "/nojob.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	task, _, err := db.CreateTask(ctx, domain.NewTask("nojob", "example.invalid/repo", "main", "nojob", "nojob"))
	if err != nil {
		t.Fatal(err)
	}
	_, attempt, err := db.StartAttempt(ctx, task.ID, "worker")
	if err != nil {
		t.Fatal(err)
	}
	adapter := NewCapacityAdapterWithConfig(db, capacity.NewManager(&adapterRuntime{}, capacity.VMIDRange{Min: 3000, Max: 3899}), CapacityAdapterConfig{Priority: 1, TemplateVMID: 3900, ReleaseOperations: &adapterReleaseOps{}})
	claim, err := adapter.Create(ctx, ClaimRequest{TaskID: task.ID, AttemptID: attempt.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := adapter.Release(ctx, claim); err != nil {
		t.Fatal(err)
	}
	var posts atomic.Int32
	runtime := k3s.NewKubernetesRuntime(k3s.KubernetesConfig{BaseURL: "https://example.invalid", Namespace: "codex", WorkerImage: "worker", ServiceAccount: "worker", Token: "synthetic", HTTPClient: &http.Client{Transport: syntheticTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			return kubeNotFoundReply(r)
		}
		posts.Add(1)
		return syntheticReply(201, `{}`)
	})}})
	job, err := k3s.New(runtime, db).CreateJob(ctx, k3s.JobRequest{TaskID: task.ID, AttemptID: attempt.ID})
	if err == nil || posts.Load() != 0 {
		t.Fatalf("CreateJob after a completed release = (%+v, %v) with %d POSTs, want a refusal", job, err, posts.Load())
	}
}
