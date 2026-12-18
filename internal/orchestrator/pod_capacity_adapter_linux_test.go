//go:build linux

package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/controllercustody"
	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/agent-homelab/internal/modelrouter"
	"github.com/WilliamLi0623/agent-homelab/internal/repositorysource"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
	"github.com/WilliamLi0623/agent-homelab/internal/workercontrol"
)

type staticPodTestResolver struct {
	pin repositorysource.Pin
}

func (r staticPodTestResolver) Resolve(context.Context, string, string) (repositorysource.Pin, error) {
	return r.pin, nil
}

func (r staticPodTestResolver) ValidatePin(repositorysource.Pin) error {
	return nil
}

func TestPodCapacityAdapterLinuxCoordinatorNeverStartedCancellation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tmp := privateFixtureDir(t)
	db, err := store.Open(filepath.Join(tmp, "pod-adapter-linux.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	var paths []string
	var jobName string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.Path)
		if strings.Contains(r.URL.Path, "/nodes") {
			t.Fatalf("PodCapacityAdapter touched Node lifecycle: %s %s", r.Method, r.URL.Path)
		}
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/jobs/") {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404,
				"details": map[string]any{"name": jobName, "group": "batch", "kind": "jobs"},
			})
			return
		}
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/pods") {
			_ = json.NewEncoder(w).Encode(map[string]any{"kind": "PodList", "apiVersion": "v1", "items": []any{}})
			return
		}
		t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
	}))
	t.Cleanup(server.Close)

	rt := k3s.NewProductionKubernetesRuntime(k3s.KubernetesConfig{
		BaseURL:                 server.URL,
		Namespace:               "codex",
		Token:                   "k8s-test-token",
		WorkerImage:             "localhost/codex-worker:latest",
		ServiceAccount:          "codex-worker",
		WorkerControlRoot:       "/var/lib/codex-worker/control",
		WorkerPolicyPath:        "/etc/codex-worker/policy.json",
		WorkerPolicySecretName:  "worker-policy",
		WorkerPolicySecretKey:   "policy.json",
		WorkerResultAuthorName:  "Test",
		WorkerResultAuthorEmail: "test@users.noreply.github.com",
		HTTPClient:              server.Client(),
	})
	signer, err := workercontrol.NewSigner("key-1", []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	custodyRoot := filepath.Join(tmp, "custody")
	if err := os.Mkdir(custodyRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	objects, err := controllercustody.New(custodyRoot, "/usr/bin/git", uint32(os.Geteuid()), controllercustody.Limits{QuotaBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	resolver := staticPodTestResolver{pin: repositorysource.Pin{
		Repository:         "owner/repo",
		RepositoryIdentity: "sha256:" + strings.Repeat("a", 64),
		CanonicalRef:       "refs/heads/main",
		CommitSHA:          strings.Repeat("b", 40),
		ObjectFormat:       "sha1",
	}}
	coord, err := k3s.NewWorkerCoordinator(rt, db, resolver, objects, signer, "key-1")
	if err != nil {
		t.Fatal(err)
	}
	adapter, err := NewControlledPodCapacityAdapter(db, rt, coord)
	if err != nil {
		t.Fatal(err)
	}

	task := domain.NewTask("task-pod-linux", "owner/repo", "main", "do work", "idem-pod-linux")
	if _, _, err := db.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	routeSnapshot := store.AttemptRouteSnapshot{
		Mode:            string(modelrouter.ModeFixedGLM),
		Generation:      1,
		Role:            string(modelrouter.RoleWorker),
		Provider:        "cch",
		Model:           "glm-5.3-flash",
		WireAPI:         string(modelrouter.WireAPIChatCompletions),
		ReasoningEffort: "max",
		BaseURL:         "https://cch.example/v1",
		SecretName:      "codex-model-gateway",
		SecretKey:       "api-key",
	}
	_, attempt, err := db.StartAttemptWithRoute(ctx, task.ID, "worker", routeSnapshot)
	if err != nil {
		t.Fatal(err)
	}
	jobName = rt.JobName(task.ID, attempt.ID)

	route := &modelrouter.ResolvedRoute{
		Mode: modelrouter.ModeFixedGLM, Generation: 1, Role: modelrouter.RoleWorker,
		Provider: "cch", Model: "glm-5.3-flash", WireAPI: modelrouter.WireAPIChatCompletions,
		ReasoningEffort: "max", BaseURL: "https://cch.example/v1", SecretName: "codex-model-gateway", SecretKey: "api-key",
	}
	if _, err := coord.PrepareJob(ctx, k3s.JobRequest{
		TaskID: task.ID, AttemptID: attempt.ID, Route: route, Prompt: "hello",
		Repository: "owner/repo", BaseRef: "main", WorkspacePath: "/workspace/" + attempt.ID,
		ValidationCommand: []string{"true"},
	}); err != nil {
		t.Fatal(err)
	}
	claim, err := adapter.Create(ctx, ClaimRequest{TaskID: task.ID, AttemptID: attempt.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.RequestTaskCancellation(ctx, task.ID, store.CancellationRequest{ExpectedAttemptID: attempt.ID, IdempotencyKey: "cancel-1"}); err != nil {
		t.Fatal(err)
	}
	m, err := db.ListPendingExecutionMaintenance(ctx)
	if err != nil || len(m) != 1 {
		t.Fatalf("ListPendingExecutionMaintenance() = (%d, %v)", len(m), err)
	}
	if err := coord.ReconcileMaintenance(ctx, m[0]); err != nil {
		t.Fatalf("ReconcileMaintenance() error = %v", err)
	}
	if err := adapter.Release(ctx, claim); err != nil {
		t.Fatalf("Release() error = %v", err)
	}
	if _, err := db.GetCapacityClaim(ctx, task.ID, attempt.ID); !errors.Is(err, store.ErrCapacityClaimNotFound) {
		t.Fatalf("claim still exists after Release(): %v", err)
	}
	if len(paths) == 0 {
		t.Fatal("expected Kubernetes cleanup reads")
	}
}
