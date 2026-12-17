package orchestrator

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/WilliamLi0623/agent-homelab/internal/capacity"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/controllercustody"
	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/agent-homelab/internal/modelrouter"
	"github.com/WilliamLi0623/agent-homelab/internal/repositorysource"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
	"github.com/WilliamLi0623/agent-homelab/internal/workercontrol"
	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

type reviewFixture struct {
	db                *store.Store
	path, custodyRoot string
	cluster           *reviewCluster
	runtime           *k3s.KubernetesRuntime
	control           *k3s.WorkerCoordinator
	executor          *k3s.Executor
	resolver          *repositorysource.Resolver
	objects           *controllercustody.Store
	signer            *workercontrol.Signer
	claim             Claim
}

func newReviewFixture(t *testing.T) *reviewFixture {
	t.Helper()
	ctx := context.Background()
	source := privateFixtureDir(t)
	controlFixtureGit(t, source, "", "init", "--bare", "--template=", "-b", "main")
	blob := controlFixtureGit(t, source, "base\n", "hash-object", "-w", "--stdin")
	tree := controlFixtureGit(t, source, "100644 blob "+blob+"\tfile.txt\n", "mktree")
	base := controlFixtureGit(t, source, "base", "commit-tree", tree)
	controlFixtureGit(t, source, "", "update-ref", "refs/heads/main", base)
	blob = controlFixtureGit(t, source, "result\n", "hash-object", "-w", "--stdin")
	tree = controlFixtureGit(t, source, "100644 blob "+blob+"\tfile.txt\n", "mktree")
	tip := controlFixtureGit(t, source, "result", "commit-tree", tree, "-p", base)
	dbPath := filepath.Join(privateFixtureDir(t), "controller.sqlite")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	task := domain.NewTask("task-control", "example/repo", "main", "objective", "idem-control")
	if _, _, err = db.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	route := modelrouter.ResolvedRoute{Mode: modelrouter.Mode("fixed_glm"), Generation: 1, Role: modelrouter.RoleWorker, Provider: "cch", Model: "glm-5.3-flash", WireAPI: modelrouter.WireAPIChatCompletions, ReasoningEffort: "max", BaseURL: "https://cch.example.invalid/v1", SecretName: "model", SecretKey: "api-key"}
	_, attempt, err := db.StartAttemptWithRoute(ctx, task.ID, "worker", store.AttemptRouteSnapshot{Mode: string(route.Mode), Generation: 1, Role: string(route.Role), Provider: route.Provider, Model: route.Model, WireAPI: string(route.WireAPI), ReasoningEffort: route.ReasoningEffort, BaseURL: route.BaseURL, SecretName: route.SecretName, SecretKey: route.SecretKey})
	if err != nil {
		t.Fatal(err)
	}
	branch := wp.ExpectedBranch(task.ID, attempt.ID)
	controlFixtureGit(t, source, "", "update-ref", branch, tip)
	bundlePath := filepath.Join(source, "result.bundle")
	controlFixtureGit(t, source, "", "bundle", "create", bundlePath, branch)
	data, err := os.ReadFile(bundlePath)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	signer, err := workercontrol.NewSigner("key-1", bytes.Repeat([]byte{17}, 32))
	if err != nil {
		t.Fatal(err)
	}
	f := &controlAPI{database: db, signer: signer, task: task.ID, attempt: attempt.ID, podUID: "pod-uid", results: map[string]wp.TurnReceipt{}, artifact: wp.Artifact{Base: base, Result: tip, ObjectFormat: "sha1", Ref: branch, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))}, data: data}
	cluster := &reviewCluster{controlAPI: f}
	runtime := k3s.NewProductionKubernetesRuntime(k3s.KubernetesConfig{BaseURL: "https://example.invalid", HTTPClient: &http.Client{Transport: syntheticTransport(cluster.roundTrip)}, DrainPollInterval: time.Millisecond, DrainTimeout: time.Second, Namespace: "test", Token: "synthetic-api-token", WorkerImage: "worker:test", ServiceAccount: "worker", WorkerControlRoot: "/var/lib/control", WorkerPolicyPath: "/etc/worker/policy.json", WorkerPolicySecretName: "worker-policy", WorkerPolicySecretKey: "policy.json", LegacyAgentdUnfreeze: true})
	resolver, err := repositorysource.New(repositorysource.SourcePolicy{GitBinary: "/usr/bin/git", ScratchRoot: privateFixtureDir(t), Repositories: map[string]repositorysource.Source{"example/repo": {Transport: "file", Location: source, AllowFile: true}}})
	if err != nil {
		t.Fatal(err)
	}
	custodyRoot := privateFixtureDir(t)
	objects, err := controllercustody.New(custodyRoot, "/usr/bin/git", uint32(os.Geteuid()))
	if err != nil {
		t.Fatal(err)
	}
	control, err := k3s.NewWorkerCoordinator(runtime, db, resolver, objects, signer, "key-1")
	if err != nil {
		t.Fatal(err)
	}
	request, err := control.PrepareJob(ctx, k3s.JobRequest{TaskID: task.ID, AttemptID: attempt.ID, Repository: task.Repository, BaseRef: "main", Prompt: "initial", ValidationCommand: []string{"true"}, WorkspacePath: "/workspace/" + attempt.ID, Route: &route})
	if err != nil {
		t.Fatal(err)
	}
	if request.BaseRef != base {
		t.Fatal("not pinned")
	}
	claim, _, err := db.ClaimCapacity(ctx, store.CapacityClaimRequest{TaskID: task.ID, AttemptID: attempt.ID, Generation: "sha256:" + strings.Repeat("a", 64), Priority: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err = db.UpdateCapacityClaimState(ctx, task.ID, attempt.ID, store.CapacityClaimed); err != nil {
		t.Fatal(err)
	}
	_ = claim
	executor, err := k3s.NewControlled(runtime, db, control)
	if err != nil {
		t.Fatal(err)
	}

	if _, err = executor.CreateJob(ctx, request); err != nil {
		t.Fatal(err)
	}
	f.ready = true
	node, err := capacity.DynamicHostname(claim.VMID, claim.Generation)
	if err != nil {
		t.Fatal(err)
	}
	cluster.calls = nil
	return &reviewFixture{db: db, path: dbPath, custodyRoot: custodyRoot, cluster: cluster, runtime: runtime, control: control, executor: executor, resolver: resolver, objects: objects, signer: signer, claim: Claim{ID: claim.ID, TaskID: task.ID, AttemptID: attempt.ID, VMID: claim.VMID, Generation: claim.Generation, KubeNode: node}}
}
func (f *reviewFixture) restart(t *testing.T) {
	t.Helper()
	if err := f.db.Close(); err != nil {
		t.Fatal(err)
	}
	var err error
	f.db, err = store.Open(f.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.db.Close() })
	f.objects, err = controllercustody.New(f.custodyRoot, "/usr/bin/git", uint32(os.Geteuid()))
	if err != nil {
		t.Fatal(err)
	}
	f.control, err = k3s.NewWorkerCoordinator(f.runtime, f.db, f.resolver, f.objects, f.signer, "key-1")
	if err != nil {
		t.Fatal(err)
	}
	f.executor, err = k3s.NewControlled(f.runtime, f.db, f.control)
	if err != nil {
		t.Fatal(err)
	}
	f.cluster.database = f.db
}

type reviewCluster struct {
	hidePods bool
	*controlAPI
	calls                     []string
	cleanup, jobGone, podGone bool
	podName                   string
}

func (c *reviewCluster) roundTrip(r *http.Request) (*http.Response, error) {
	c.calls = append(c.calls, r.Method+" "+r.URL.Path)
	w := httptest.NewRecorder()
	write := func(value any) { _ = json.NewEncoder(w).Encode(value) }
	path := r.URL.Path
	switch {
	case c.cleanup && c.hidePods && strings.HasSuffix(path, "/pods"):
		write(map[string]any{"kind": "PodList", "apiVersion": "v1", "items": []any{}})
	case c.cleanup && strings.Contains(path, "/nodes/"):
		name := path[strings.LastIndex(path, "/")+1:]
		if r.Method == http.MethodPatch {
			write(map[string]any{"kind": "Node", "apiVersion": "v1", "metadata": map[string]string{"name": name}, "spec": map[string]bool{"unschedulable": true}})
		} else if r.Method == http.MethodDelete {
			write(map[string]any{"kind": "Node", "apiVersion": "v1", "metadata": map[string]string{"name": name}})
		} else {
			writeKubeNotFound(w, r)
		}
	case c.cleanup && path == "/api/v1/pods":
		items := []any{}

		write(map[string]any{"kind": "PodList", "apiVersion": "v1", "items": items})
	case c.cleanup && strings.Contains(path, "/jobs/") && r.Method == http.MethodDelete:
		m := c.job["metadata"].(map[string]any)
		var options struct {
			Preconditions struct {
				UID string `json:"uid"`
			} `json:"preconditions"`
		}
		if json.NewDecoder(r.Body).Decode(&options) != nil || options.Preconditions.UID != m["uid"] {
			w.WriteHeader(409)
			break
		}
		c.jobGone = true
		write(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Success", "details": map[string]any{"name": m["name"], "uid": m["uid"]}})
	case c.cleanup && c.jobGone && strings.Contains(path, "/jobs/"):
		writeKubeNotFound(w, r)
	case c.cleanup && strings.Contains(path, "/pods/") && r.Method == http.MethodDelete:
		c.podGone = true
		write(map[string]any{"kind": "Pod", "apiVersion": "v1", "metadata": map[string]string{"name": path[strings.LastIndex(path, "/")+1:], "uid": c.podUID, "namespace": "test"}})
	case c.cleanup && c.podGone && strings.Contains(path, "/pods/"):
		writeKubeNotFound(w, r)
	case c.cleanup && c.podGone && strings.HasSuffix(path, "/pods"):
		write(map[string]any{"kind": "PodList", "apiVersion": "v1", "items": []any{}})
	default:
		c.controlAPI.ServeHTTP(w, r)
	}
	if c.podName != "" && strings.Contains(path, "/pods") && !strings.Contains(path, "/proxy/") && w.Code == 200 {
		var obj map[string]any
		if json.Unmarshal(w.Body.Bytes(), &obj) != nil {
			return nil, errors.New("invalid fixture")
		}
		rename := func(p map[string]any) {
			if m, ok := p["metadata"].(map[string]any); ok {
				m["name"] = c.podName
			}
		}
		if items, ok := obj["items"].([]any); ok {
			for _, p := range items {
				rename(p.(map[string]any))
			}
		} else {
			rename(obj)
		}
		w.Body.Reset()
		_ = json.NewEncoder(w).Encode(obj)
	}
	return w.Result(), nil
}

type reviewPlatform struct {
	calls *[]string
	node  string
}

func (p reviewPlatform) VerifyIdentity(context.Context, capacity.Node) error {
	*p.calls = append(*p.calls, "PVE verify")
	return nil
}
func (p reviewPlatform) Stop(context.Context, int) error {
	*p.calls = append(*p.calls, "PVE stop")
	return nil
}
func (p reviewPlatform) Destroy(context.Context, int) error {
	*p.calls = append(*p.calls, "PVE destroy")
	return nil
}
func (p reviewPlatform) Observe(_ context.Context, id int) (capacity.Node, error) {
	*p.calls = append(*p.calls, "PVE observe")
	return capacity.Node{VMID: id, KubeNode: p.node, State: capacity.NodeStopped}, nil
}

type interleavingReleaseGate struct {
	control *k3s.WorkerCoordinator
	after   func()
}

func (g *interleavingReleaseGate) MayRelease(ctx context.Context, task, attempt string) error {
	err := g.control.MayRelease(ctx, task, attempt)
	if err == nil && g.after != nil {
		fn := g.after
		g.after = nil
		fn()
	}
	return err
}
func TestReleaseRejectsStaleIdleProofAcrossIndependentStores(t *testing.T) {
	t.Parallel()
	for _, start := range []bool{false, true} {
		t.Run(map[bool]string{false: "idle-control", true: "concurrent-start"}[start], func(t *testing.T) {
			f := newReviewFixture(t)
			ctx := context.Background()
			otherDB, err := store.Open(f.path)
			if err != nil {
				t.Fatal(err)
			}
			defer otherDB.Close()
			other, err := k3s.NewWorkerCoordinator(f.runtime, otherDB, f.resolver, f.objects, f.signer, "key-1")
			if err != nil {
				t.Fatal(err)
			}
			gate := &interleavingReleaseGate{control: f.control}
			if start {
				gate.after = func() {
					done := make(chan error, 1)
					go func() { _, e := other.Observe(ctx, f.claim.TaskID, f.claim.AttemptID); done <- e }()
					if e := <-done; e != nil {
						t.Fatal(e)
					}
					f.cluster.calls = nil
				}
			}
			ops := &adapterReleaseOps{}
			adapter, err := NewControlledCapacityAdapter(f.db, capacity.NewManager(&adapterRuntime{}, capacity.VMIDRange{Min: 3000, Max: 3899}), CapacityAdapterConfig{ReleaseOperations: ops}, gate)
			if err != nil {
				t.Fatal(err)
			}
			err = adapter.Release(ctx, f.claim)
			_, claimErr := f.db.GetCapacityClaim(ctx, f.claim.TaskID, f.claim.AttemptID)
			if start {
				if !errors.Is(err, ErrCapacityReleaseUnsafe) || claimErr != nil || len(ops.order) != 0 || len(f.cluster.calls) != 0 {
					t.Errorf("stale proof released worker: err=%v claim=%v release=%v API=%v", err, claimErr, ops.order, f.cluster.calls)
				}
				h, e := f.db.GetExecutionHandle(ctx, f.claim.AttemptID)
				if e != nil || h.Unresolved() {
					t.Error("refusal stranded admission", e)
				}
				if _, e := other.Observe(ctx, f.claim.TaskID, f.claim.AttemptID); e != nil {
					t.Fatal("refusal stranded observation", e)
				}
			} else {
				want := []string{"cordon", "drain", "remove-node", "verify-node-removed", "verify-identity", "stop", "verify-stopped", "destroy"}
				if err != nil || !errors.Is(claimErr, store.ErrCapacityClaimNotFound) || !reflect.DeepEqual(ops.order, want) {
					t.Fatalf("idle control: err=%v claim=%v steps=%v", err, claimErr, ops.order)
				}
			}
		})
	}
}

func TestCompletionRestartDrainPreservesOriginalResourcePins(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"original", "job-uid", "pod-uid", "pod-name", "absent-job-original", "absent-job-replacement", "hidden-pod-uid"} {
		t.Run(change, func(t *testing.T) {
			f := newReviewFixture(t)
			ctx := context.Background()
			task, attempt := f.claim.TaskID, f.claim.AttemptID
			if _, err := f.executor.Observe(ctx, attempt); err != nil {
				t.Fatal(err)
			}
			h, err := f.db.GetExecutionHandle(ctx, attempt)
			if err != nil {
				t.Fatal(err)
			}
			result, err := f.executor.CollectResult(ctx, h.ExternalID)
			if err != nil {
				t.Fatal(err)
			}
			in, err := f.db.GetExecutionInput(ctx, task, attempt)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = f.executor.RecordCustodiedCompletion(ctx, task, attempt, in.Spec.Branch, in.Spec.ValidationCommand, result.CommitSHA); err != nil {
				t.Fatal(err)
			}
			f.restart(t)
			f.cluster.cleanup = true
			f.cluster.calls = nil
			switch change {
			case "job-uid":
				f.cluster.job["metadata"].(map[string]any)["uid"] = "replacement-job"
			case "pod-uid":
				f.cluster.podUID = "replacement-pod"
			case "hidden-pod-uid":
				f.cluster.podUID = "replacement-pod"
				f.cluster.hidePods = true
			case "pod-name":
				f.cluster.podName = "replacement-name"
			case "absent-job-original":
				f.cluster.jobGone = true
			case "absent-job-replacement":
				f.cluster.jobGone = true
				f.cluster.podUID = "replacement-pod"
			}
			ops := NewReleaseOperations(f.runtime, reviewPlatform{calls: &f.cluster.calls, node: f.claim.KubeNode}).WithRouteSource(f.db).WithExecutionSource(f.db)
			adapter, err := NewControlledCapacityAdapter(f.db, capacity.NewManager(&adapterRuntime{}, capacity.VMIDRange{Min: 3000, Max: 3899}), CapacityAdapterConfig{ReleaseOperations: ops}, f.control)
			if err != nil {
				t.Fatal(err)
			}
			consumer := NewResultConsumer(f.db, f.executor, adapter)
			_, _, err = consumer.ObserveAndCompleteStored(ctx, task, attempt)
			_, claimErr := f.db.GetCapacityClaim(ctx, task, attempt)
			if change != "original" && change != "absent-job-original" {
				if !errors.Is(err, ErrCompletionReleasePending) || claimErr != nil {
					t.Errorf("replacement release result: %v claim=%v", err, claimErr)
				}
				for _, call := range f.cluster.calls {
					if strings.HasPrefix(call, "DELETE ") || strings.HasPrefix(call, "PVE ") {
						t.Errorf("replacement triggered destruction: %s", call)
					}
				}
				want := []string{"PATCH /api/v1/nodes/" + f.claim.KubeNode, "GET /apis/batch/v1/namespaces/test/jobs/" + h.ExternalID}
				if change != "job-uid" {
					want = append(want, "GET /api/v1/namespaces/test/pods/pod-original")
				}
				if !reflect.DeepEqual(f.cluster.calls, want) {
					t.Errorf("calls=%v want=%v", f.cluster.calls, want)
				}
				before := append([]string(nil), f.cluster.calls...)
				_, _, _ = consumer.ObserveAndCompleteStored(ctx, task, attempt)
				if !reflect.DeepEqual(before, f.cluster.calls) {
					t.Errorf("UNKNOWN cleanup replayed: %v", f.cluster.calls)
				}
			} else if err != nil || !errors.Is(claimErr, store.ErrCapacityClaimNotFound) {
				t.Errorf("original release failed: %v claim=%v calls=%v", err, claimErr, f.cluster.calls)
			}
			if change == "original" || change == "absent-job-original" {
				jobPath := "/apis/batch/v1/namespaces/test/jobs/" + h.ExternalID
				nodePath := "/api/v1/nodes/" + f.claim.KubeNode
				want := []string{"PATCH " + nodePath, "GET " + jobPath, "GET /api/v1/namespaces/test/pods/pod-original", "GET /api/v1/namespaces/test/pods"}
				if change == "original" {
					want = append(want, "DELETE "+jobPath)
				}
				want = append(want, "GET "+jobPath, "GET /api/v1/namespaces/test/pods/pod-original", "GET /api/v1/namespaces/test/pods", "DELETE /api/v1/namespaces/test/pods/pod-original", "GET "+jobPath, "GET /api/v1/namespaces/test/pods/pod-original", "GET /api/v1/namespaces/test/pods", "PATCH "+nodePath, "GET /api/v1/pods", "PVE verify", "PVE stop", "DELETE "+nodePath, "GET "+nodePath, "PVE verify", "PVE stop", "PVE observe", "PVE destroy")
				if !reflect.DeepEqual(f.cluster.calls, want) {
					t.Errorf("calls=%v want=%v", f.cluster.calls, want)
				}
			}
		})
	}
}
