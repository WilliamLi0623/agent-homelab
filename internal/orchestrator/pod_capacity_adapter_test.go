package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/agent-homelab/internal/modelrouter"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
	"github.com/WilliamLi0623/agent-homelab/internal/workercontrol"
	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

type allowReleaseGate struct{}

func (allowReleaseGate) MayRelease(context.Context, string, string) error { return nil }

func setupPodAdapterUnitFixture(t *testing.T, kubeHandler http.HandlerFunc) (*store.Store, *k3s.KubernetesRuntime, *PodCapacityAdapter, string, string) {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "pod-adapter.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	server := httptest.NewServer(kubeHandler)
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

	adapter, err := NewControlledPodCapacityAdapter(db, rt, allowReleaseGate{})
	if err != nil {
		t.Fatal(err)
	}

	task := domain.NewTask("task-pod-1", "owner/repo", "main", "do work", "idem-pod-1")
	if _, _, err := db.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	route := store.AttemptRouteSnapshot{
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
	_, attempt, err := db.StartAttemptWithRoute(ctx, task.ID, "worker", route)
	if err != nil {
		t.Fatal(err)
	}
	spec := wp.Spec{
		Version:             wp.Version,
		TaskID:              task.ID,
		AttemptID:           attempt.ID,
		Repository:          "owner/repo",
		RepositoryIdentity:  "sha256:" + strings.Repeat("a", 64),
		RequestedRef:        "main",
		CanonicalRef:        "refs/heads/main",
		BaseCommit:          strings.Repeat("b", 40),
		ObjectFormat:        "sha1",
		Branch:              wp.ExpectedBranch(task.ID, attempt.ID),
		ValidationCommand:   []string{"true"},
		InitialPromptSHA256: wp.Hash([]byte("hello")),
		RouteSHA256:         wp.Hash([]byte(`{"mode":"fixed_glm"}`)),
	}
	digest, err := spec.Digest()
	if err != nil {
		t.Fatal(err)
	}
	signer, err := workercontrol.NewSigner("key-1", []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	verifier, err := signer.Verifier(workercontrol.Identity{TaskID: task.ID, AttemptID: attempt.ID, SpecSHA256: digest, KeyID: "key-1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.EnsureAttemptExecutionSpec(ctx, store.AttemptExecutionSpec{TaskID: task.ID, AttemptID: attempt.ID, Branch: spec.Branch, ValidationCommand: spec.ValidationCommand}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.PinExecutionInput(ctx, spec, "hello", "key-1", verifier); err != nil {
		t.Fatal(err)
	}
	return db, rt, adapter, task.ID, attempt.ID
}

func TestNewControlledPodCapacityAdapterRejectsNilDependencies(t *testing.T) {
	t.Parallel()
	if _, err := NewControlledPodCapacityAdapter(nil, nil, nil); !errors.Is(err, ErrCapacityReleaseUnsafe) {
		t.Fatalf("err = %v, want ErrCapacityReleaseUnsafe", err)
	}
}

func TestPodCapacityAdapterCreateLeavesKubeNodeEmptyAndRecordsReady(t *testing.T) {
	t.Parallel()
	db, _, adapter, taskID, attemptID := setupPodAdapterUnitFixture(t, func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("unexpected Kubernetes call during Create: %s %s", r.Method, r.URL.Path)
	})
	claim, err := adapter.Create(context.Background(), ClaimRequest{TaskID: taskID, AttemptID: attemptID})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if claim.KubeNode != "" {
		t.Fatalf("Create() KubeNode = %q, want empty so scheduler places Pod", claim.KubeNode)
	}
	if claim.ID == "" || claim.VMID < 3000 || claim.Generation == "" {
		t.Fatalf("invalid claim = %+v", claim)
	}
	phase, err := db.CapacityAdmissionPhase(context.Background(), taskID, attemptID)
	if err != nil || phase != "READY" {
		t.Fatalf("CapacityAdmissionPhase() = (%q, %v), want READY", phase, err)
	}
}

func TestPodCapacityAdapterSettleRefusedDispatchAndFailedCleanupUnknown(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("refused dispatch settles cleanly without node calls", func(t *testing.T) {
		t.Parallel()
		var sawJobGet, sawPodsGet bool
		var rt *k3s.KubernetesRuntime
		var taskID, attemptID string
		var db *store.Store
		var adapter *PodCapacityAdapter
		db, rt, adapter, taskID, attemptID = setupPodAdapterUnitFixture(t, func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "/nodes") {
				t.Fatalf("touched Node lifecycle: %s %s", r.Method, r.URL.Path)
			}
			if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/jobs/") {
				sawJobGet = true
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404,
					"details": map[string]any{"name": rt.JobName(taskID, attemptID), "group": "batch", "kind": "jobs"},
				})
				return
			}
			if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/pods") {
				sawPodsGet = true
				_ = json.NewEncoder(w).Encode(map[string]any{"kind": "PodList", "apiVersion": "v1", "items": []any{}})
				return
			}
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		})
		claim, err := adapter.Create(ctx, ClaimRequest{TaskID: taskID, AttemptID: attemptID})
		if err != nil {
			t.Fatal(err)
		}
		if err := adapter.SettleRefusedDispatch(ctx, claim); err != nil {
			t.Fatalf("SettleRefusedDispatch() error = %v", err)
		}
		if !sawJobGet || !sawPodsGet {
			t.Fatalf("expected Job and Pod absence reads, got sawJobGet=%v sawPodsGet=%v", sawJobGet, sawPodsGet)
		}
		attempt, err := db.GetAttempt(ctx, taskID, attemptID)
		if err != nil || attempt.State != domain.AttemptExecutionFailed {
			t.Fatalf("attempt = (%+v, %v), want EXECUTION_FAILED", attempt, err)
		}
		if _, err := db.GetCapacityClaim(ctx, taskID, attemptID); !errors.Is(err, store.ErrCapacityClaimNotFound) {
			t.Fatalf("claim still exists after SettleRefusedDispatch(): %v", err)
		}
		progress, err := db.GetReleaseProgress(ctx, taskID, attemptID)
		if err != nil || progress.Step != store.ReleaseStepDone || progress.State != store.ReleaseStateCompleted {
			t.Fatalf("progress = (%+v, %v), want DONE/COMPLETED", progress, err)
		}
	})

	t.Run("failed cleanup records DRAIN/UNKNOWN and blocks replay", func(t *testing.T) {
		t.Parallel()
		var calls int
		db, _, adapter, taskID, attemptID := setupPodAdapterUnitFixture(t, func(w http.ResponseWriter, r *http.Request) {
			calls++
			w.WriteHeader(http.StatusInternalServerError)
		})
		claim, err := adapter.Create(ctx, ClaimRequest{TaskID: taskID, AttemptID: attemptID})
		if err != nil {
			t.Fatal(err)
		}
		if err := adapter.SettleRefusedDispatch(ctx, claim); err == nil {
			t.Fatal("expected SettleRefusedDispatch() error on 500")
		}
		progress, err := db.GetReleaseProgress(ctx, taskID, attemptID)
		if err != nil || progress.Step != store.ReleaseStepDrain || progress.State != store.ReleaseStateUnknown {
			t.Fatalf("progress = (%+v, %v), want DRAIN/UNKNOWN", progress, err)
		}
		callsBeforeReplay := calls
		if err := adapter.Release(ctx, claim); !errors.Is(err, ErrCapacityReleaseUnsafe) {
			t.Fatalf("second Release() = %v, want ErrCapacityReleaseUnsafe", err)
		}
		if calls != callsBeforeReplay {
			t.Fatalf("Release() replayed cleanup against UNKNOWN progress (calls %d -> %d)", callsBeforeReplay, calls)
		}
	})
}
