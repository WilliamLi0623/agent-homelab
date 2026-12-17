package orchestrator

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/capacity"
	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

type syntheticTransport func(*http.Request) (*http.Response, error)

func (f syntheticTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func syntheticReply(code int, body string) (*http.Response, error) {
	return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
}

type proxmoxDestroyOps struct {
	adapterReleaseOps
	runtime *capacity.ProxmoxRuntime
}

func (o *proxmoxDestroyOps) Destroy(ctx context.Context, n capacity.Node) error {
	return o.runtime.Destroy(ctx, n.VMID)
}

func TestMissingDestroyReceiptCannotReleaseTheVMID(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{"empty": "", "null_data": `{"data":null}`, "invalid": "broken"} {
		t.Run(name, func(t *testing.T) {
			db, manager, config, claim := overlapFixture(t, store.ReleaseStepVerifyStopped, &overlapOps{})
			deletes := 0
			runtime := capacity.NewProxmoxRuntime(capacity.ProxmoxConfig{BaseURL: "https://example.invalid", Node: "pve-node", Range: capacity.VMIDRange{Min: 3000, Max: 3899}, Client: &http.Client{Transport: syntheticTransport(func(r *http.Request) (*http.Response, error) {
				if r.Method != http.MethodDelete {
					t.Fatalf("unexpected call %s", r.Method)
				}
				deletes++
				return syntheticReply(200, body)
			})}})
			config.ReleaseOperations = &proxmoxDestroyOps{runtime: runtime}
			err := NewCapacityAdapterWithConfig(db, manager, config).Release(context.Background(), claim)
			progress, progressErr := db.GetReleaseProgress(context.Background(), claim.TaskID, claim.AttemptID)
			_, claimErr := db.GetCapacityClaim(context.Background(), claim.TaskID, claim.AttemptID)
			if err == nil || progressErr != nil || progress.State != store.ReleaseStateUnknown || errors.Is(claimErr, store.ErrCapacityClaimNotFound) {
				t.Fatalf("an unproven destroy released the VMID: release=%v progress=%s/%s claim=%v DELETEs=%d; want UNKNOWN with the claim kept", err, progress.Step, progress.State, claimErr, deletes)
			}
		})
	}
}

type verifyOnlyOps struct {
	adapterReleaseOps
	runtime *k3s.KubernetesRuntime
}

func (o *verifyOnlyOps) VerifyNodeRemoved(ctx context.Context, n capacity.Node) error {
	return o.runtime.VerifyNodeRemoved(ctx, n.KubeNode)
}

func TestRestartCannotReplayADeleteHiddenInNodeVerification(t *testing.T) {
	t.Parallel()
	db, manager, config, claim := overlapFixture(t, store.ReleaseStepRemoveNode, &overlapOps{})
	deletes := 0
	runtime := k3s.NewKubernetesRuntime(k3s.KubernetesConfig{BaseURL: "https://example.invalid", Namespace: "codex", WorkerImage: "worker", ServiceAccount: "worker", Token: "synthetic", HTTPClient: &http.Client{Transport: syntheticTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			return syntheticReply(200, `{"kind":"Node","apiVersion":"v1","metadata":{"name":"node"}}`)
		}
		deletes++
		if deletes == 1 {
			panic("simulated process loss after the node DELETE was submitted")
		}
		return syntheticReply(500, `{}`)
	})}})
	config.ReleaseOperations = &verifyOnlyOps{runtime: runtime}
	func() {
		defer func() {
			if recover() == nil {
				t.Log("no process loss was simulated: verification submitted nothing")
			}
		}()
		_ = NewCapacityAdapterWithConfig(db, manager, config).Release(context.Background(), claim)
	}()
	_ = NewCapacityAdapterWithConfig(db, manager, config).Release(context.Background(), claim)
	if deletes != 0 {
		t.Fatalf("node DELETE submissions from VERIFY_NODE_REMOVED across a restart = %d, want 0: verification only observes", deletes)
	}
}

type cleanupDrainOps struct {
	adapterReleaseOps
	runtime *k3s.KubernetesRuntime
}

func (o *cleanupDrainOps) Drain(ctx context.Context, n capacity.Node) error {
	return o.runtime.CleanupExecution(ctx, n.TaskID, n.AttemptID)
}

// storedCompletionFixture leaves a durable completion and a handle whose
// CANCEL outcome is unknown after its DELETE was submitted once.
func storedCompletionFixture(t *testing.T, deleteStatus func(deletes int) int, jobGone func(deletes int) bool) (*store.Store, *k3s.KubernetesRuntime, *k3s.Executor, string, string, *int) {
	t.Helper()
	db, task, attempt := resultConsumerFixture(t)
	ctx := context.Background()
	branch := "refs/heads/task-1"
	if _, _, err := db.EnsureAttemptExecutionSpec(ctx, store.AttemptExecutionSpec{TaskID: task.ID, AttemptID: attempt.ID, Branch: branch, ValidationCommand: []string{"go", "test"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RecordAttemptCompletion(ctx, store.CompletionRecord{ID: "completion-" + attempt.ID, TaskID: task.ID, AttemptID: attempt.ID, Command: "go test", ValidationState: "PASSED", Branch: branch, CommitSHA: resultTestCommitSHA}); err != nil {
		t.Fatal(err)
	}
	deletes := 0
	runtime := k3s.NewKubernetesRuntime(k3s.KubernetesConfig{BaseURL: "https://example.invalid", Namespace: "codex", WorkerImage: "worker", ServiceAccount: "worker", Token: "synthetic", HTTPClient: &http.Client{Transport: syntheticTransport(func(r *http.Request) (*http.Response, error) {
		switch {
		case r.Method == http.MethodDelete:
			deletes++
			return syntheticReply(deleteStatus(deletes), `{}`)
		case strings.Contains(r.URL.Path, "/pods"):
			return syntheticReply(200, `{"kind":"PodList","apiVersion":"v1","items":[]}`)
		case jobGone(deletes):
			return kubeNotFoundReply(r)
		}
		return syntheticReply(200, `{"kind":"Job","apiVersion":"batch/v1","metadata":{"name":"`+r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]+`","uid":"original-uid","labels":{"task_id":"`+task.ID+`","attempt_id":"`+attempt.ID+`","executor":"k3s"}},"status":{"active":1}}`)
	})}})
	jobID := runtime.JobName(task.ID, attempt.ID)
	operation, err := db.BeginExecutionOperation(ctx, "job-1", store.ExecutionOperationObserve, string(k3s.HandleRunning))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.ResolveExecutionOperation(ctx, attempt.ID, operation, jobID, string(k3s.HandleRunning)); err != nil {
		t.Fatal(err)
	}
	executor := k3s.New(runtime, db)
	if err := executor.Cancel(ctx, jobID); !errors.Is(err, k3s.ErrUnknown) {
		t.Fatalf("fixture Cancel() = %v, want ErrUnknown", err)
	}
	return db, runtime, executor, task.ID, attempt.ID, &deletes
}

func TestStoredCompletionCannotReplayAnUnknownCancelThroughDrain(t *testing.T) {
	t.Parallel()
	db, runtime, executor, task, attempt, deletes := storedCompletionFixture(t,
		func(int) int { return 500 }, func(int) bool { return false })
	ctx := context.Background()
	adapter := NewCapacityAdapterWithConfig(db, capacity.NewManager(&adapterRuntime{}, capacity.VMIDRange{Min: 3000, Max: 3899}), CapacityAdapterConfig{Priority: 1, TemplateVMID: 3900, ReleaseOperations: &cleanupDrainOps{runtime: runtime}})
	_, _, recoverErr := NewLegacyResultConsumer(db, executor, adapter).ObserveAndCompleteStored(ctx, task, attempt)
	handle, err := db.GetExecutionHandle(ctx, attempt)
	if err != nil {
		t.Fatal(err)
	}
	if *deletes != 1 || !handle.Unresolved() || recoverErr == nil {
		t.Fatalf("stored completion re-deleted through DRAIN: DELETEs=%d recovery=%v handle=%s/%s; want 1, an error and the CANCEL still unresolved", *deletes, recoverErr, handle.State, handle.OperationKind)
	}
}

func TestStoredCompletionSettlesAnAbsentCancelThenReleases(t *testing.T) {
	t.Parallel()
	db, _, executor, task, attempt, deletes := storedCompletionFixture(t,
		func(int) int { return 500 }, func(deletes int) bool { return deletes > 0 })
	ctx := context.Background()
	ops := &adapterReleaseOps{}
	adapter := NewCapacityAdapterWithConfig(db, capacity.NewManager(&adapterRuntime{}, capacity.VMIDRange{Min: 3000, Max: 3899}), CapacityAdapterConfig{Priority: 1, TemplateVMID: 3900, ReleaseOperations: ops})
	if _, _, err := NewLegacyResultConsumer(db, executor, adapter).ObserveAndCompleteStored(ctx, task, attempt); err != nil {
		t.Fatalf("ObserveAndCompleteStored() = %v, want the observed removal to settle the cancellation and release to proceed", err)
	}
	// The CANCEL was settled by observation, then the completed release took
	// and settled its own admission.
	handle, err := db.GetExecutionHandle(ctx, attempt)
	if err != nil || handle.Unresolved() || handle.State != store.ExecutionHandleReleased {
		t.Fatalf("handle = %+v, %v; want resolved and RELEASED", handle, err)
	}
	if *deletes != 1 {
		t.Fatalf("DELETE submissions = %d, want only the original one", *deletes)
	}
	progress, err := db.GetReleaseProgress(ctx, task, attempt)
	if err != nil || progress.Step != store.ReleaseStepDone {
		t.Fatalf("release progress = %+v, %v; want DONE", progress, err)
	}
}
