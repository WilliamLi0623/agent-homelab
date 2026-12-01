package orchestrator

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"github.com/WilliamLi0623/agent-homelab/internal/capacity"
	"github.com/WilliamLi0623/agent-homelab/internal/controllercustody"
	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/agent-homelab/internal/modelrouter"
	"github.com/WilliamLi0623/agent-homelab/internal/repositorysource"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
	"github.com/WilliamLi0623/agent-homelab/internal/workercontrol"
	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type reviewerRealCustodyCancelGate struct {
	coordinator *k3s.WorkerCoordinator
	db          *store.Store
}

func (g reviewerRealCustodyCancelGate) MayRelease(ctx context.Context, task, attempt string) error {
	if err := g.coordinator.MayRelease(ctx, task, attempt); err != nil {
		return err
	}
	_, err := g.db.RequestTaskCancellation(ctx, task, store.CancellationRequest{ExpectedAttemptID: attempt, IdempotencyKey: "reviewer-real-gate-race"})
	return err
}

// The setup below is copied unchanged from the exact candidate composed fixture.
func TestReviewerRealCustodyReleaseMustRecheckCancellationAtAcquire(t *testing.T) {
	const dropCreate = false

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
	defer db.Close()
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
	api := httptest.NewServer(f)
	defer api.Close()
	runtime := k3s.NewProductionKubernetesRuntime(k3s.KubernetesConfig{BaseURL: api.URL, Namespace: "test", Token: "synthetic-api-token", WorkerImage: "worker:test", ServiceAccount: "worker", WorkerControlRoot: "/var/lib/control", WorkerPolicyPath: "/etc/worker/policy.json", WorkerPolicySecretName: "worker-policy", WorkerPolicySecretKey: "policy.json", LegacyAgentdUnfreeze: true})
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
	f.mu.Lock()
	f.dropCreate = dropCreate
	f.mu.Unlock()
	_, err = executor.CreateJob(ctx, request)
	if dropCreate {
		if !errors.Is(err, k3s.ErrUnknown) {
			t.Fatalf("lost create ack: %v", err)
		}
		freshControl, e := k3s.NewWorkerCoordinator(runtime, db, resolver, objects, signer, "key-1")
		if e != nil {
			t.Fatal(e)
		}
		executor, e = k3s.NewControlled(runtime, db, freshControl)
		if e != nil {
			t.Fatal(e)
		}
		control = freshControl
		f.mu.Lock()
		labels := f.job["metadata"].(map[string]any)["labels"].(map[string]any)
		operation := labels["codex-create-operation"]
		delete(labels, "codex-create-operation")
		f.mu.Unlock()
		if _, e = executor.Reconcile(ctx, attempt.ID); e == nil {
			t.Fatal("missing create operation label adopted")
		}
		f.mu.Lock()
		labels["codex-create-operation"] = "foreign-operation"
		f.mu.Unlock()
		if _, e = executor.Reconcile(ctx, attempt.ID); e == nil {
			t.Fatal("foreign create operation label adopted")
		}
		f.mu.Lock()
		labels["codex-create-operation"] = operation
		f.mu.Unlock()
		if _, err = executor.Reconcile(ctx, attempt.ID); err != nil {
			t.Fatalf("original CREATE could not reconcile: %v", err)
		}
	} else if err != nil {
		t.Fatal(err)
	}
	if _, err = executor.Observe(ctx, attempt.ID); !errors.Is(err, k3s.ErrWorkerNotReady) {
		t.Fatalf("unready endpoint: %v", err)
	}
	in, err := db.GetExecutionInput(ctx, task.ID, attempt.ID)
	if err != nil || in.Revision != 0 || f.starts != 0 {
		t.Fatal("start admitted before health", err)
	}
	f.mu.Lock()
	f.ready = true
	f.dropStart = true
	f.mu.Unlock()
	if _, err = executor.Observe(ctx, attempt.ID); !errors.Is(err, k3s.ErrUnknown) {
		t.Fatalf("lost start ack=%v", err)
	}
	f.mu.Lock()
	f.podUID = "replacement"
	f.mu.Unlock()
	if _, err = executor.Observe(ctx, attempt.ID); err == nil {
		t.Fatal("replacement Pod trusted")
	}
	f.mu.Lock()
	if f.starts != 1 {
		t.Error("start replayed")
	}
	f.podUID = "pod-uid"
	f.mu.Unlock()
	if _, err = executor.Observe(ctx, attempt.ID); err != nil {
		t.Fatal("readback", err)
	}
	h, err := db.GetExecutionHandle(ctx, attempt.ID)
	if err != nil {
		t.Fatal(err)
	}
	result, err := executor.CollectResult(ctx, h.ExternalID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = executor.RecordCustodiedCompletion(ctx, task.ID, attempt.ID, branch, []string{"true"}, result.CommitSHA); err != nil {
		t.Fatal(err)
	}
	if err = control.MayRelease(ctx, task.ID, attempt.ID); err != nil {
		t.Fatal("real pre-cancel custody release gate must pass", err)
	}
	ops := &adapterReleaseOps{}
	adapter, err := NewControlledCapacityAdapter(db, capacity.NewManager(&adapterRuntime{}, capacity.VMIDRange{Min: 3000, Max: 3899}), CapacityAdapterConfig{TemplateVMID: 3900, Priority: 1, ReleaseOperations: ops}, reviewerRealCustodyCancelGate{control, db})
	if err != nil {
		t.Fatal(err)
	}
	node, err := capacity.DynamicHostname(claim.VMID, claim.Generation)
	if err != nil {
		t.Fatal(err)
	}
	releaseErr := adapter.Release(ctx, Claim{ID: claim.ID, TaskID: task.ID, AttemptID: attempt.ID, VMID: claim.VMID, Generation: claim.Generation, KubeNode: node})
	m, err := db.GetExecutionMaintenance(ctx, task.ID, attempt.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(ops.order) > 0 {
		t.Fatalf("real custody gate allowed stale snapshot: effects=%v release=%v cancellation=%s terminal=%v", ops.order, releaseErr, m.State, m.TerminalRecorded)
	}
}
