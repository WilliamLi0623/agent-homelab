//go:build linux

package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/capacity"
	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// Synthetic data only: every platform reply below is produced in memory.

// neverStartedCluster serves one pinned Job, optionally with a Pod the
// Controller never pinned. A foreground DELETE of the Job removes both.
type neverStartedCluster struct {
	t       *testing.T
	job     map[string]any
	pod     bool
	deleted bool
	deletes []string
	calls   []string
	// mu serializes requests. intercept, when set, may answer one first.
	mu        sync.Mutex
	intercept func(*http.Request) (*http.Response, error)
}

func (c *neverStartedCluster) client() *http.Client {
	return &http.Client{Transport: syntheticTransport(func(r *http.Request) (*http.Response, error) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.calls = append(c.calls, r.Method+" "+r.URL.Path)
		if c.intercept != nil {
			if response, err := c.intercept(r); response != nil || err != nil {
				return response, err
			}
		}
		reply := func(v any) (*http.Response, error) {
			raw, err := json.Marshal(v)
			if err != nil {
				return nil, err
			}
			return syntheticReply(200, string(raw))
		}
		path := r.URL.Path
		if c.job == nil {
			// No Job was ever created.
			if r.Method == http.MethodGet && strings.HasSuffix(path, "/pods") {
				return reply(map[string]any{"kind": "PodList", "apiVersion": "v1", "items": []any{}})
			}
			if r.Method != http.MethodGet {
				c.t.Errorf("unexpected mutation %s %s", r.Method, path)
			}
			return kubeNotFoundReply(r)
		}
		metadata := c.job["metadata"].(map[string]any)
		name, uid := metadata["name"].(string), metadata["uid"].(string)
		switch {
		case strings.Contains(path, "/nodes/"):
			node := path[strings.LastIndex(path, "/")+1:]
			switch r.Method {
			case http.MethodPatch:
				return reply(map[string]any{"kind": "Node", "apiVersion": "v1", "metadata": map[string]any{"name": node}, "spec": map[string]any{"unschedulable": true}})
			case http.MethodDelete:
				return reply(map[string]any{"kind": "Node", "apiVersion": "v1", "metadata": map[string]any{"name": node}})
			}
			return kubeNotFoundReply(r)
		case strings.HasSuffix(path, "/jobs/"+name) && r.Method == http.MethodGet:
			if c.deleted {
				return kubeNotFoundReply(r)
			}
			return reply(c.job)
		case strings.HasSuffix(path, "/jobs/"+name) && r.Method == http.MethodDelete:
			raw, _ := io.ReadAll(r.Body)
			var options struct {
				Preconditions struct {
					UID string `json:"uid"`
				} `json:"preconditions"`
			}
			_ = json.Unmarshal(raw, &options)
			c.deletes = append(c.deletes, options.Preconditions.UID)
			c.deleted = true
			return reply(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Success", "details": map[string]any{"name": name, "uid": uid}})
		case strings.HasSuffix(path, "/pods") && r.Method == http.MethodGet:
			items := []any{}
			if c.pod && !c.deleted && r.URL.Query().Get("labelSelector") != "" {
				items = append(items, map[string]any{"kind": "Pod", "apiVersion": "v1", "metadata": map[string]any{"name": "pod-never-pinned", "uid": "pod-never-pinned-uid", "labels": metadata["labels"], "ownerReferences": []any{map[string]any{"kind": "Job", "name": name, "uid": "job-uid"}}}})
			}
			return reply(map[string]any{"kind": "PodList", "apiVersion": "v1", "items": items})
		}
		c.t.Errorf("unexpected platform call %s %s", r.Method, path)
		return syntheticReply(500, `{}`)
	})}
}

// neverStartedStack assembles one production capacity mode over the cluster.
func neverStartedStack(t *testing.T, f *createRecoveryFixture, mode string, cluster *neverStartedCluster, workerCalls *[]string) (Capacity, *k3s.KubernetesRuntime) {
	t.Helper()
	runtime := k3s.NewProductionKubernetesRuntime(k3s.KubernetesConfig{BaseURL: "https://example.invalid", HTTPClient: cluster.client(), DrainPollInterval: time.Millisecond, DrainTimeout: 5 * time.Second, Namespace: "test", Token: "synthetic-api-token", WorkerImage: "worker:test", ServiceAccount: "worker", WorkerControlRoot: "/var/lib/control", WorkerPolicyPath: "/etc/worker/policy.json", WorkerPolicySecretName: "worker-policy", WorkerPolicySecretKey: "policy.json", LegacyAgentdUnfreeze: true})
	if mode == "pod" {
		adapter, err := NewControlledPodCapacityAdapter(f.db, runtime, f.control)
		if err != nil {
			t.Fatal(err)
		}
		return adapter, runtime
	}
	var node capacity.Node
	if claim, err := f.db.GetCapacityClaim(context.Background(), f.task.ID, f.attempt.ID); err == nil {
		name, err := capacity.DynamicHostname(claim.VMID, claim.Generation)
		if err != nil {
			t.Fatal(err)
		}
		node = capacity.Node{VMID: claim.VMID, KubeNode: name}
	}
	ops := NewReleaseOperations(runtime, auditfixPlatform{calls: workerCalls, node: node}).WithRouteSource(f.db).WithExecutionSource(f.db)
	adapter, err := NewControlledCapacityAdapter(f.db, capacity.NewManager(f.platform, capacity.VMIDRange{Min: 3000, Max: 3899}), CapacityAdapterConfig{TemplateVMID: 3900, Priority: 1, ReleaseOperations: ops}, f.control)
	if err != nil {
		t.Fatal(err)
	}
	return adapter, runtime
}

// usePodBroker makes the fixture dispatch through the static-cluster adapter.
func usePodBroker(t *testing.T, f *createRecoveryFixture) {
	t.Helper()
	adapter, err := NewControlledPodCapacityAdapter(f.db, f.runtime, f.control)
	if err != nil {
		t.Fatal(err)
	}
	executor, err := k3s.NewControlled(f.runtime, f.db, f.control)
	if err != nil {
		t.Fatal(err)
	}
	if f.broker, err = NewPrepared(adapter, executor, f.control); err != nil {
		t.Fatal(err)
	}
}

// An attempt cancelled after its Job was created but before any Pod was
// pinned never received a turn. Its cleanup deletes exactly the pinned Job and
// completes the release, whether or not an unpinned Pod exists; a Job of
// another identity is never deleted.
func TestCancelWithPinnedJobAndNoPinnedPodCleansUpJob(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"pod", "lxc"} {
		for _, variant := range []string{"no-pod", "unpinned-pod", "foreign-job-uid", "foreign-spec"} {
			t.Run(mode+"/"+variant, func(t *testing.T) {
				ctx := context.Background()
				f := newCreateRecoveryFixture(t)
				if mode == "pod" {
					usePodBroker(t, f)
				}
				f.dispatch(t, false)
				in, err := f.db.GetExecutionInput(ctx, f.task.ID, f.attempt.ID)
				if err != nil || in.JobID == "" || in.Binding.JobUID != "job-uid" || in.PodName != "" || in.Revision != 0 {
					t.Fatalf("fixture boundary: %+v %v", in, err)
				}
				cluster := &neverStartedCluster{t: t, job: f.api.job, pod: variant == "unpinned-pod"}
				foreign := strings.HasPrefix(variant, "foreign-")
				metadata := cluster.job["metadata"].(map[string]any)
				switch variant {
				case "foreign-job-uid":
					metadata["uid"] = "job-uid-replacement"
				case "foreign-spec":
					metadata["labels"].(map[string]any)["codex-execution-spec"] = "foreign-spec"
				}
				m := f.cancel(t)
				var workerCalls []string
				adapter, _ := neverStartedStack(t, f, mode, cluster, &workerCalls)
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
				if err != nil || got.State != "SETTLED" || !got.TerminalRecorded {
					t.Fatalf("cancellation = %+v %v", got, err)
				}
				progress, err := f.db.GetReleaseProgress(ctx, f.task.ID, f.attempt.ID)
				if err != nil {
					t.Fatal(err)
				}
				_, claimErr := f.db.GetCapacityClaim(ctx, f.task.ID, f.attempt.ID)
				if foreign {
					if len(cluster.deletes) != 0 || progress.Step != store.ReleaseStepDrain || progress.State != store.ReleaseStateUnknown || claimErr != nil || got.CleanupState == "DONE" || auditfixCount(workerCalls, "destroy-worker") != 0 {
						t.Fatalf("unproven Job identity was cleaned up: deletes=%v progress=%s/%s claim=%v cleanup=%s", cluster.deletes, progress.Step, progress.State, claimErr, got.CleanupState)
					}
					return
				}
				if progress.Step != store.ReleaseStepDone || progress.State != store.ReleaseStateCompleted || got.CleanupState != "DONE" {
					t.Fatalf("release = %s/%s (%s) cleanup=%s calls=%v", progress.Step, progress.State, progress.ErrorSummary, got.CleanupState, cluster.calls)
				}
				if len(cluster.deletes) != 1 || cluster.deletes[0] != "job-uid" {
					t.Fatalf("Job deletes = %v, want exactly the pinned UID once", cluster.deletes)
				}
				if !errors.Is(claimErr, store.ErrCapacityClaimNotFound) {
					t.Fatalf("claim retained: %v", claimErr)
				}
				if f.starts() != 0 || f.posts.Load() != 1 {
					t.Fatalf("cleanup started or replayed work: starts=%d posts=%d", f.starts(), f.posts.Load())
				}
			})
		}
	}
}

// The never-started pin is presented only for the exact proven state; every
// other input keeps its revision and so the strict pin rules.
func TestNeverStartedCleanupPinRequiresCompleteProof(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newCreateRecoveryFixture(t)
	usePodBroker(t, f)
	f.dispatch(t, false)
	m := f.cancel(t)
	in, err := f.db.GetExecutionInput(ctx, f.task.ID, f.attempt.ID)
	if err != nil || in.Revision != 1 {
		t.Fatalf("cancelled input = %+v %v", in, err)
	}
	if got := neverStartedCleanupPinForStore(ctx, f.db, in); got.Revision != 1 {
		t.Fatal("an unsettled cancellation was taken as proof")
	}
	if err := f.control.ReconcileMaintenance(ctx, m); err != nil {
		t.Fatal(err)
	}
	got := neverStartedCleanupPinForStore(ctx, f.db, in)
	if got.Revision != 0 || got.JobID != in.JobID || got.Binding != in.Binding {
		t.Fatalf("proven never-started pin = %+v", got)
	}
	for name, change := range map[string]func(*store.ExecutionInput){
		"not cancelled":      func(in *store.ExecutionInput) { in.CancelRequested = false },
		"later revision":     func(in *store.ExecutionInput) { in.Revision = 2 },
		"pinned Pod":         func(in *store.ExecutionInput) { in.PodName, in.Binding.PodUID = "pod", "pod-uid" },
		"Pod UID only":       func(in *store.ExecutionInput) { in.Binding.PodUID = "pod-uid" },
		"Job name only":      func(in *store.ExecutionInput) { in.Binding.JobUID = "" },
		"Job UID only":       func(in *store.ExecutionInput) { in.JobID = "" },
		"seal":               func(in *store.ExecutionInput) { in.SealID = "seal" },
		"other cancellation": func(in *store.ExecutionInput) { in.CancellationID = "other" },
	} {
		changed := in
		change(&changed)
		if got := neverStartedCleanupPinForStore(ctx, f.db, changed); got.Revision != changed.Revision {
			t.Errorf("%s: pin relaxed to revision %d", name, got.Revision)
		}
	}
	// A recorded turn intent, even one whose outcome is unknown, refutes it.
	auditfixRaw(t, f.path, `INSERT INTO execution_turns(task_id,attempt_id,revision,operation_id,request_json,request_sha256,state) VALUES ('`+f.task.ID+`','`+f.attempt.ID+`',1,'turn-1','{}','synthetic','SUBMITTING')`)
	if got := neverStartedCleanupPinForStore(ctx, f.db, in); got.Revision != 1 {
		t.Fatal("an admitted turn was taken as never started")
	}
}

// A release of a refused dispatch that stopped after its admission and before
// its first step is resumed by observation, for both capacity modes.
func TestObservationResumesReleaseInterruptedBeforeFirstStep(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"pod", "lxc"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			f := newCreateRecoveryFixture(t)
			if mode == "pod" {
				usePodBroker(t, f)
			}
			f.mode.Store("forbidden")
			auditfixRaw(t, f.path, `CREATE TRIGGER interrupted BEFORE UPDATE ON release_progress BEGIN SELECT RAISE(ABORT,'synthetic interruption'); END`)
			if _, err := f.broker.Dispatch(ctx, Request{TaskID: f.task.ID, AttemptID: f.attempt.ID, ModelProfile: f.attempt.ModelProfile, Route: &f.route, Prompt: "initial", Repository: f.task.Repository, BaseRef: f.task.BaseRef, WorkspacePath: "/workspace/" + f.attempt.ID, ValidationCommand: []string{"true"}}); err == nil {
				t.Fatal("refused dispatch succeeded")
			}
			auditfixRaw(t, f.path, `DROP TRIGGER interrupted`)
			f.restart(t)
			progress, err := f.db.GetReleaseProgress(ctx, f.task.ID, f.attempt.ID)
			if err != nil || progress.Step != store.ReleaseStepNone || progress.State != store.ReleaseStatePending {
				t.Fatalf("fixture progress = %+v %v", progress, err)
			}
			handle, err := f.db.GetExecutionHandle(ctx, f.attempt.ID)
			if err != nil || !handle.Unresolved() || handle.OperationKind != store.ExecutionOperationRelease || handle.OperationID == "" {
				t.Fatalf("fixture handle = %+v %v", handle, err)
			}
			cluster := &neverStartedCluster{t: t}
			var adapter Capacity
			if mode == "pod" {
				adapter, _ = neverStartedStack(t, f, mode, cluster, nil)
			} else {
				if adapter, err = NewControlledCapacityAdapter(f.db, capacity.NewManager(f.platform, capacity.VMIDRange{Min: 3000, Max: 3899}), CapacityAdapterConfig{TemplateVMID: 3900, Priority: 1, ReleaseOperations: f.releaseOps}, f.control); err != nil {
					t.Fatal(err)
				}
			}
			executor, err := k3s.NewControlled(f.runtime, f.db, f.control)
			if err != nil {
				t.Fatal(err)
			}
			_, _, err = NewResultConsumer(f.db, executor, adapter).ObserveAndCompleteStored(ctx, f.task.ID, f.attempt.ID)
			if !errors.Is(err, ErrWorkerNeverStarted) {
				t.Fatalf("interrupted release was not resumed: %v", err)
			}
			progress, err = f.db.GetReleaseProgress(ctx, f.task.ID, f.attempt.ID)
			if err != nil || progress.Step != store.ReleaseStepDone || progress.State != store.ReleaseStateCompleted {
				t.Fatalf("progress = %+v %v", progress, err)
			}
			if _, err := f.db.GetCapacityClaim(ctx, f.task.ID, f.attempt.ID); !errors.Is(err, store.ErrCapacityClaimNotFound) {
				t.Fatalf("claim retained: %v", err)
			}
			handle, err = f.db.GetExecutionHandle(ctx, f.attempt.ID)
			if err != nil || handle.State != store.ExecutionHandleReleased || handle.OperationID != "" {
				t.Fatalf("admission not settled: %+v %v", handle, err)
			}
			attempt, err := f.db.GetAttempt(ctx, f.task.ID, f.attempt.ID)
			if err != nil || attempt.State != domain.AttemptExecutionFailed {
				t.Fatalf("attempt = %s %v", attempt.State, err)
			}
			if f.posts.Load() != 0 || (mode == "lxc" && auditfixCount(f.releaseOps.order, "destroy") != 1) {
				t.Fatalf("recovery replayed work: posts=%d release=%v", f.posts.Load(), f.releaseOps.order)
			}
		})
	}
}

// Progress NONE alone proves nothing: without the release's own admission the
// observer leaves the attempt to the ordinary path and releases nothing.
func TestObservationLeavesUnadmittedReleaseProgressAlone(t *testing.T) {
	t.Parallel()
	for _, admission := range []string{"no-handle", "create-in-flight", "legacy-unknown"} {
		t.Run(admission, func(t *testing.T) {
			ctx := context.Background()
			f := newCreateRecoveryFixture(t)
			if _, err := f.control.PrepareJob(ctx, k3s.JobRequest{TaskID: f.task.ID, AttemptID: f.attempt.ID, Repository: f.task.Repository, BaseRef: "main", Prompt: "initial", ValidationCommand: []string{"true"}, WorkspacePath: "/workspace/" + f.attempt.ID, Route: &f.route}); err != nil {
				t.Fatal(err)
			}
			usePodBroker(t, f)
			cluster := &neverStartedCluster{t: t}
			adapter, _ := neverStartedStack(t, f, "pod", cluster, nil)
			claim, err := adapter.Create(ctx, ClaimRequest{TaskID: f.task.ID, AttemptID: f.attempt.ID})
			if err != nil {
				t.Fatal(err)
			}
			node, err := capacity.DynamicHostname(claim.VMID, claim.Generation)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := f.db.EnsureReleaseProgress(ctx, store.ReleaseProgressRequest{TaskID: claim.TaskID, AttemptID: claim.AttemptID, VMID: claim.VMID, Generation: claim.Generation, KubeNode: node}); err != nil {
				t.Fatal(err)
			}
			switch admission {
			case "create-in-flight":
				auditfixRaw(t, f.path, `INSERT INTO execution_handles(id,attempt_id,executor,external_id,state,op_id,op_kind) VALUES ('handle-1','`+f.attempt.ID+`','k3s','job-1','UNKNOWN','operation-1','CREATE')`)
			case "legacy-unknown":
				auditfixRaw(t, f.path, `INSERT INTO execution_handles(id,attempt_id,executor,external_id,state,op_id,op_kind) VALUES ('handle-1','`+f.attempt.ID+`','k3s','job-1','UNKNOWN','','')`)
			}
			executor, err := k3s.NewControlled(f.runtime, f.db, f.control)
			if err != nil {
				t.Fatal(err)
			}
			handled, err := NewResultConsumer(f.db, executor, adapter).settleReleasedWithoutExecution(ctx, CompletionInput{TaskID: f.task.ID, AttemptID: f.attempt.ID})
			if handled || err != nil {
				t.Fatalf("unadmitted release handled=%v err=%v", handled, err)
			}
			if _, err := f.db.GetCapacityClaim(ctx, f.task.ID, f.attempt.ID); err != nil || len(cluster.calls) != 0 {
				t.Fatalf("unadmitted release acted: claim=%v calls=%v", err, cluster.calls)
			}
		})
	}
}
