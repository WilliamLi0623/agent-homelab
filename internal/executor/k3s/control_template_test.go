package k3s

import (
	"context"
	"encoding/json"
	"github.com/WilliamLi0623/agent-homelab/internal/modelrouter"
	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func controlLaunch(route modelrouter.ResolvedRoute) *ProtocolLaunch {
	raw, _ := json.Marshal(route)
	return &ProtocolLaunch{KeyID: "key-1", VerifierSHA256: strings.Repeat("e", 64), Spec: wp.Spec{Version: 1, TaskID: "task-control", AttemptID: "attempt-control", Repository: "example/repo", RepositoryIdentity: "sha256:" + strings.Repeat("a", 64), RequestedRef: "main", CanonicalRef: "refs/heads/main", BaseCommit: strings.Repeat("b", 40), ObjectFormat: "sha1", Branch: wp.ExpectedBranch("task-control", "attempt-control"), ValidationCommand: []string{"true"}, InitialPromptSHA256: wp.Hash([]byte("private initial prompt")), RouteSHA256: wp.Hash(raw)}}
}
func controlTemplateConfig(endpoint string) KubernetesConfig {
	return KubernetesConfig{BaseURL: endpoint, Namespace: "test", Token: "synthetic-kube", WorkerImage: "worker:test", ServiceAccount: "worker", WorkerControlRoot: "/var/lib/worker-control", WorkerPolicyPath: "/etc/worker/policy.json", WorkerPolicySecretName: "worker-policy", WorkerPolicySecretKey: "policy.json", LegacyAgentdUnfreeze: true}
}
func TestR4ProductionJobStartsOnlyAuthenticatedControlEndpoint(t *testing.T) {
	t.Parallel()
	for _, route := range []modelrouter.ResolvedRoute{
		{Mode: modelrouter.ModeNormal, Generation: 1, Role: modelrouter.RoleWorker, Provider: "openai", Model: "gpt-6.3-astra", WireAPI: modelrouter.WireAPIResponses, ReasoningEffort: "medium", BaseURL: "https://openai.example.invalid/v1", SecretName: "model", SecretKey: "api-key"},
		{Mode: modelrouter.Mode("fixed_glm"), Generation: 1, Role: modelrouter.RoleWorker, Provider: "cch", Model: "glm-5.3-flash", WireAPI: modelrouter.WireAPIChatCompletions, ReasoningEffort: "max", BaseURL: "https://cch.example.invalid/v1", SecretName: "model", SecretKey: "api-key"},
	} {
		t.Run(string(route.Mode), func(t *testing.T) {
			var manifest map[string]any
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					writeNotFound(w, r)
					return
				}
				if json.NewDecoder(r.Body).Decode(&manifest) != nil {
					t.Error("invalid Job")
				}
				m := manifest["metadata"].(map[string]any)
				_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Job", "apiVersion": "batch/v1", "metadata": map[string]any{"name": m["name"], "uid": "job-uid", "labels": m["labels"]}})
			}))
			defer upstream.Close()
			rt := NewProductionKubernetesRuntime(controlTemplateConfig(upstream.URL))
			p := controlLaunch(route)
			job, err := rt.CreateJob(context.Background(), JobRequest{TaskID: p.Spec.TaskID, AttemptID: p.Spec.AttemptID, Prompt: "private initial prompt", Repository: p.Spec.Repository, BaseRef: p.Spec.BaseCommit, WorkspacePath: "/workspace/" + p.Spec.AttemptID, ValidationCommand: p.Spec.ValidationCommand, Route: &route, Protocol: p, CreationOperationID: "fixture-create"})
			if err != nil {
				t.Fatal(err)
			}
			if job.UID != "job-uid" {
				t.Error("creation UID not exposed for pinning")
			}
			pod := manifest["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
			container := pod["containers"].([]any)[0].(map[string]any)
			if !reflect.DeepEqual(container["command"], []any{"/usr/local/bin/codex-agentd", "--listen", "0.0.0.0:8080"}) {
				t.Errorf("startup executes work before control admission: %v", container["command"])
			}
			if pod["automountServiceAccountToken"] != false {
				t.Error("worker inherits unnecessary Kubernetes credential")
			}
			env := container["env"].([]any)
			want, _ := p.Spec.Digest()
			for _, pair := range [][2]string{{"CODEX_TASK_ID", p.Spec.TaskID}, {"CODEX_SPEC_SHA256", want}, {"CODEX_AUTH_KEY_ID", p.KeyID}, {"CODEX_WORKER_VERIFIER", p.VerifierSHA256}, {"CODEX_CONTROL_ROOT", "/var/lib/worker-control"}, {"CODEX_REPOSITORY_POLICY_FILE", "/etc/worker/policy.json"}} {
				if !containsEnv(env, pair[0], pair[1]) {
					t.Errorf("missing control environment %s", pair[0])
				}
			}
			if _, ok := findEnv(env, "CODEX_AGENTD_REQUEST"); ok {
				t.Error("initial request still shipped for automatic execution")
			}
			v, ok := findEnv(env, "CODEX_POD_UID")
			if !ok || v["valueFrom"] == nil {
				t.Error("local Pod UID is not from Downward API")
			}
			raw, _ := json.Marshal(manifest)
			if strings.Contains(string(raw), "private initial prompt") {
				t.Error("prompt placed in idle Pod")
			}
			if len(pod["volumes"].([]any)) < 2 {
				t.Error("private worker policy was not mounted")
			}
		})
	}
}
func TestR4ProductionJobRefusesMissingProtocolBeforeKubernetes(t *testing.T) {
	t.Parallel()
	calls := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++; writeNotFound(w, r) }))
	defer s.Close()
	route := frozenTestRoute()
	_, err := NewProductionKubernetesRuntime(controlTemplateConfig(s.URL)).CreateJob(context.Background(), JobRequest{TaskID: "task", AttemptID: "attempt", Route: &route})
	if err == nil || calls != 0 {
		t.Fatalf("missing protocol reached API: err=%v calls=%d", err, calls)
	}
}
