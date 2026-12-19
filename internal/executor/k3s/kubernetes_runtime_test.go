package k3s

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/modelrouter"
)

func TestKubernetesRuntimeCreateJobIsDeterministicAndIdempotent(t *testing.T) {
	t.Parallel()
	var calls int
	var created bool
	var manifest map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			if !created {
				writeNotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"kind":"Job","apiVersion":"batch/v1","metadata":{"name":"` + jobName("task-1", "attempt-1") + `","uid":"created-uid","labels":{"task_id":"task-1","attempt_id":"attempt-1","executor":"k3s","kueue.x-k8s.io/queue-name":"default"}}}`))
			return
		}
		calls++
		created = true
		if err := json.NewDecoder(r.Body).Decode(&manifest); err != nil {
			t.Fatal(err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		writeCreatedJob(w, manifest)
	}))
	defer server.Close()
	r := NewKubernetesRuntime(KubernetesConfig{BaseURL: server.URL, Namespace: "default", Token: "secret", WorkerImage: "worker:latest", ServiceAccount: "sa", Model: "openai-primary", WireAPI: "responses", OpenAIBaseURL: "https://cch.example/v1", ModelSecretName: "codex-model-gateway", ModelSecretKey: "api-key", QueueName: "default", CPURequest: "500m", MemoryRequest: "512Mi", CPULimit: "1", MemoryLimit: "1Gi", HTTPClient: server.Client()})
	first, err := r.CreateJob(context.Background(), JobRequest{TaskID: "task-1", AttemptID: "attempt-1", ModelProfile: "openai-primary", NodeName: "codex-node", Prompt: "hello", Repository: "owner/repo", BaseRef: "main", WorkspacePath: "/workspace/attempt-1", ValidationCommand: []string{"go", "test", "./..."}})
	if err != nil {
		t.Fatal(err)
	}
	second, err := r.CreateJob(context.Background(), JobRequest{TaskID: "task-1", AttemptID: "attempt-1", Prompt: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	if first.ID != second.ID || calls != 1 || strings.Contains(first.ID, "/") {
		t.Fatalf("job=%+v second=%+v calls=%d", first, second, calls)
	}
	spec := manifest["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
	container := spec["containers"].([]any)[0].(map[string]any)
	jobLabels := manifest["metadata"].(map[string]any)["labels"].(map[string]any)
	if jobLabels["kueue.x-k8s.io/queue-name"] != "default" {
		t.Fatalf("job labels=%v", jobLabels)
	}
	resources := container["resources"].(map[string]any)
	if resources["requests"].(map[string]any)["cpu"] != "500m" || resources["requests"].(map[string]any)["memory"] != "512Mi" || resources["limits"].(map[string]any)["cpu"] != "1" || resources["limits"].(map[string]any)["memory"] != "1Gi" {
		t.Fatalf("resources=%v", resources)
	}
	volumes := spec["volumes"].([]any)
	if len(volumes) != 1 || volumes[0].(map[string]any)["name"] != "attempt-workspace" {
		t.Fatalf("volumes=%v", volumes)
	}
	if spec["nodeName"] != "codex-node" {
		t.Fatalf("nodeName=%v, want codex-node", spec["nodeName"])
	}
	mounts := container["volumeMounts"].([]any)
	if len(mounts) != 1 || mounts[0].(map[string]any)["name"] != "attempt-workspace" || mounts[0].(map[string]any)["mountPath"] != "/workspace" {
		t.Fatalf("volumeMounts=%v", mounts)
	}
	if got := container["command"].([]any); len(got) != 3 || got[0] != "/bin/sh" || got[1] != "-c" {
		t.Fatalf("command=%v", got)
	}
	if strings.Contains(strings.Join([]string{fmt.Sprint(container["args"])}, " "), "--task-id") {
		t.Fatal("legacy CLI args present")
	}
	envs := container["env"].([]any)
	if !containsEnv(envs, "CODEX_AGENTD_REQUEST", `{"prompt":"hello"}`) || !containsEnv(envs, "CODEX_ATTEMPT_ID", "attempt-1") || !containsEnv(envs, "CODEX_HOME", "/work/attempt-1") || !containsEnv(envs, "CODEX_REPOSITORY", "owner/repo") || !containsEnv(envs, "CODEX_BASE_REF", "main") || !containsEnv(envs, "CODEX_WORKSPACE", "/workspace/attempt-1") || !containsEnv(envs, "CODEX_VALIDATION_COMMAND", `["go","test","./..."]`) {
		t.Fatalf("env=%v", envs)
	}
	if !containsEnv(envs, "CODEX_MODEL_PROFILE", "openai-primary") || !containsEnv(envs, "CODEX_MODEL", "openai-primary") || !containsEnv(envs, "CODEX_WIRE_API", "responses") || !containsEnv(envs, "CODEX_OPENAI_BASE_URL", "https://cch.example/v1") {
		t.Fatalf("provider env=%v", envs)
	}
	secretEnv, ok := findEnv(envs, "CODEX_API_KEY")
	if !ok || secretEnv["valueFrom"].(map[string]any)["secretKeyRef"].(map[string]any)["name"] != "codex-model-gateway" {
		t.Fatalf("secret env=%v", envs)
	}
	command := container["command"].([]any)[2].(string)
	if command != "exec /usr/local/bin/codex-agentd --listen 0.0.0.0:8080" {
		t.Fatalf("command=%q", command)
	}
}

func TestKubernetesRuntimePropagatesReasoningEffort(t *testing.T) {
	t.Parallel()
	var manifest map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			writeNotFound(w, r)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&manifest); err != nil {
			t.Fatal(err)
		}
		w.WriteHeader(http.StatusCreated)
		writeCreatedJob(w, manifest)
	}))
	defer server.Close()
	r := NewKubernetesRuntime(KubernetesConfig{BaseURL: server.URL, Namespace: "default", Token: "secret", WorkerImage: "worker:latest", ServiceAccount: "sa", Model: "glm-5.3-flash", ModelProfile: "glm-5.3-flash", WireAPI: "chat-completions", ReasoningEffort: "max", HTTPClient: server.Client()})
	if _, err := r.CreateJob(context.Background(), JobRequest{TaskID: "task-reasoning", AttemptID: "attempt-reasoning", ModelProfile: "glm-5.3-flash"}); err != nil {
		t.Fatal(err)
	}
	spec := manifest["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
	container := spec["containers"].([]any)[0].(map[string]any)
	if !containsEnv(container["env"].([]any), "CODEX_MODEL_REASONING_EFFORT", "max") {
		t.Fatalf("env = %v", container["env"])
	}
}

func TestKubernetesRuntimeAppliesResolvedRouteToJob(t *testing.T) {
	t.Parallel()
	var manifest map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			writeNotFound(w, r)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&manifest); err != nil {
			t.Fatal(err)
		}
		w.WriteHeader(http.StatusCreated)
		writeCreatedJob(w, manifest)
	}))
	defer server.Close()
	r := NewKubernetesRuntime(KubernetesConfig{
		BaseURL: server.URL, Namespace: "default", Token: "secret", WorkerImage: "worker:latest", ServiceAccount: "sa",
		Model: "gpt-6.3-astra", ModelProfile: "gpt-6.3-astra", WireAPI: "responses", ReasoningEffort: "medium", OpenAIBaseURL: "https://old.example/v1", ModelSecretName: "old-secret", ModelSecretKey: "old-key", HTTPClient: server.Client(),
	})
	route := &modelrouter.ResolvedRoute{
		Mode: modelrouter.ModeQuotaFallback, Generation: 7, Role: modelrouter.RoleWorker,
		Provider: "cch", Model: "glm-5.3-flash", WireAPI: modelrouter.WireAPIChatCompletions,
		ReasoningEffort: "max", BaseURL: "https://cc-hub.example.invalid/v1", SecretName: "cch-model-gateway", SecretKey: "api-key",
	}
	if _, err := r.CreateJob(context.Background(), JobRequest{TaskID: "route-task", AttemptID: "route-attempt", Route: route}); err != nil {
		t.Fatal(err)
	}
	metadata := manifest["metadata"].(map[string]any)
	labels := metadata["labels"].(map[string]any)
	if labels["codex-route-mode"] != "quota_fallback" || labels["codex-route-generation"] != "7" || labels["codex-route-model"] != "glm-5.3-flash" || labels["codex-route-fingerprint"] == "" {
		t.Fatalf("route labels = %v", labels)
	}
	spec := manifest["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
	container := spec["containers"].([]any)[0].(map[string]any)
	envs := container["env"].([]any)
	if !containsEnv(envs, "CODEX_MODEL", "glm-5.3-flash") || !containsEnv(envs, "CODEX_MODEL_PROFILE", "glm-5.3-flash") || !containsEnv(envs, "CODEX_WIRE_API", "chat-completions") || !containsEnv(envs, "CODEX_MODEL_REASONING_EFFORT", "max") || !containsEnv(envs, "CODEX_OPENAI_BASE_URL", "https://cc-hub.example.invalid/v1") {
		t.Fatalf("route env = %v", envs)
	}
	secretEnv, ok := findEnv(envs, "CODEX_API_KEY")
	if !ok || secretEnv["valueFrom"].(map[string]any)["secretKeyRef"].(map[string]any)["name"] != "cch-model-gateway" || secretEnv["valueFrom"].(map[string]any)["secretKeyRef"].(map[string]any)["key"] != "api-key" {
		t.Fatalf("route secret env = %v", secretEnv)
	}
	if strings.Contains(fmt.Sprint(labels), "cch-model-gateway") || strings.Contains(fmt.Sprint(manifest), "old-secret") {
		t.Fatalf("route metadata leaked secret reference: %v", manifest)
	}
	command := container["command"].([]any)[2].(string)
	if strings.Contains(command, "codex login") || !strings.Contains(command, "/usr/local/bin/codex-agentd") {
		t.Fatalf("GLM command = %q", command)
	}
}

func TestKubernetesRuntimeDoesNotReuseJobWithDifferentRouteFingerprint(t *testing.T) {
	t.Parallel()
	var created bool
	var savedLabels map[string]string
	creates := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			if !created {
				writeNotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Job", "apiVersion": "batch/v1", "metadata": map[string]any{"name": jobName("fingerprint-task", "fingerprint-attempt"), "uid": "created-uid", "labels": savedLabels}})
			return
		}
		creates++
		var manifest map[string]any
		if err := json.NewDecoder(r.Body).Decode(&manifest); err != nil {
			t.Fatal(err)
		}
		metadata := manifest["metadata"].(map[string]any)
		labelValues := metadata["labels"].(map[string]any)
		savedLabels = make(map[string]string, len(labelValues))
		for key, value := range labelValues {
			savedLabels[key] = value.(string)
		}
		created = true
		w.WriteHeader(http.StatusCreated)
		writeCreatedJob(w, manifest)
	}))
	defer server.Close()
	r := NewKubernetesRuntime(KubernetesConfig{BaseURL: server.URL, Namespace: "default", Token: "secret", WorkerImage: "worker:latest", ServiceAccount: "sa", HTTPClient: server.Client()})
	first := modelrouter.ResolvedRoute{Mode: modelrouter.ModeQuotaFallback, Generation: 3, Role: modelrouter.RoleWorker, Provider: "cch", Model: "glm-5.3-flash", WireAPI: modelrouter.WireAPIChatCompletions, ReasoningEffort: "max", BaseURL: "https://cc-hub.example.invalid/v1", SecretName: "cch-model-gateway", SecretKey: "api-key"}
	request := JobRequest{TaskID: "fingerprint-task", AttemptID: "fingerprint-attempt", Route: &first}
	if _, err := r.CreateJob(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	second := first
	second.BaseURL = "https://other-cch.example/v1"
	request.Route = &second
	if _, err := r.CreateJob(context.Background(), request); err == nil || !strings.Contains(err.Error(), "mismatched labels") {
		t.Fatalf("CreateJob with a changed route returned %v; want fingerprint mismatch", err)
	}
	if creates != 1 {
		t.Fatalf("Kubernetes Job create calls = %d; want 1", creates)
	}
	if strings.Contains(savedLabels["codex-route-fingerprint"], first.SecretName) {
		t.Fatalf("route fingerprint label exposed secret reference: %q", savedLabels["codex-route-fingerprint"])
	}
}

func TestKubernetesRuntimeRouteCommandsDeferProviderInitialization(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		route modelrouter.ResolvedRoute
		login bool
	}{
		{name: "spark responses", route: modelrouter.ResolvedRoute{Mode: modelrouter.ModeQuotaFallback, Generation: 1, Role: modelrouter.RoleOrchestrator, Provider: "cch", Model: "muse-spark-1.3-contributor", WireAPI: modelrouter.WireAPIResponses, ReasoningEffort: "xhigh"}},
		{name: "glm chat", route: modelrouter.ResolvedRoute{Mode: modelrouter.ModeQuotaFallback, Generation: 1, Role: modelrouter.RoleWorker, Provider: "cch", Model: "glm-5.3-flash", WireAPI: modelrouter.WireAPIChatCompletions, ReasoningEffort: "max"}},
		{name: "openai responses", route: modelrouter.ResolvedRoute{Mode: modelrouter.ModeNormal, Generation: 1, Role: modelrouter.RoleWorker, Provider: "openai", Model: "gpt-6.3-astra", WireAPI: modelrouter.WireAPIResponses, ReasoningEffort: "medium"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			command := workerCommandForRoute(KubernetesConfig{}, &tt.route)
			if got := strings.Contains(command, "codex login"); got != tt.login {
				t.Fatalf("command login=%t, want %t: %q", got, tt.login, command)
			}
		})
	}
}

func TestKubernetesRuntimeValidatesResolvedRouteBeforeKubernetesAPI(t *testing.T) {
	t.Parallel()
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		writeNotFound(w, r)
	}))
	defer server.Close()
	r := NewKubernetesRuntime(KubernetesConfig{BaseURL: server.URL, Namespace: "default", Token: "secret", WorkerImage: "worker:latest", ServiceAccount: "sa", HTTPClient: server.Client()})
	route := &modelrouter.ResolvedRoute{Mode: modelrouter.ModeQuotaFallback, Generation: 0, Role: modelrouter.RoleWorker, Provider: "cch", Model: "glm-5.3-flash", WireAPI: modelrouter.WireAPIChatCompletions, ReasoningEffort: "max", BaseURL: "https://cc-hub.example.invalid/v1", SecretName: "cch-model-gateway", SecretKey: "api-key"}
	if _, err := r.CreateJob(context.Background(), JobRequest{TaskID: "invalid-route-task", AttemptID: "invalid-route-attempt", Route: route}); err == nil || !strings.Contains(err.Error(), "generation") {
		t.Fatalf("CreateJob() error = %v, want route validation error", err)
	}
	wrongRole := &modelrouter.ResolvedRoute{Mode: modelrouter.ModeQuotaFallback, Generation: 1, Role: modelrouter.RoleOrchestrator, Provider: "cch", Model: "muse-spark-1.3-contributor", WireAPI: modelrouter.WireAPIResponses, ReasoningEffort: "xhigh", BaseURL: "https://cc-hub.example.invalid/v1", SecretName: "cch-model-gateway", SecretKey: "api-key"}
	if _, err := r.CreateJob(context.Background(), JobRequest{TaskID: "wrong-role-task", AttemptID: "wrong-role-attempt", Route: wrongRole}); err == nil || !strings.Contains(err.Error(), "worker route") {
		t.Fatalf("CreateJob() error = %v, want worker-role validation error", err)
	}
	if requests != 0 {
		t.Fatalf("Kubernetes API requests = %d, want 0", requests)
	}
}

func TestProductionKubernetesRuntimeRejectsNilRouteBeforeKubernetesAPI(t *testing.T) {
	t.Parallel()
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	r := NewProductionKubernetesRuntime(KubernetesConfig{
		BaseURL: server.URL, Namespace: "default", Token: "secret",
		WorkerImage: "worker:latest", ServiceAccount: "sa", HTTPClient: server.Client(),
	})
	if _, err := r.CreateJob(context.Background(), JobRequest{TaskID: "production-nil-route-task", AttemptID: "production-nil-route-attempt"}); err == nil || !strings.Contains(err.Error(), "resolved worker route is required") {
		t.Fatalf("CreateJob() error = %v, want required route error", err)
	}
	if requests != 0 {
		t.Fatalf("Kubernetes API requests = %d, want 0", requests)
	}
}

func TestArchivedRouteRuntimeCreatesJobWithFrozenRoute(t *testing.T) {
	t.Parallel()
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Method == http.MethodGet {
			writeNotFound(w, r)
			return
		}
		var submitted map[string]any
		_ = json.NewDecoder(r.Body).Decode(&submitted)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		writeCreatedJob(w, submitted)
	}))
	defer server.Close()

	r := newArchivedRouteRuntime(KubernetesConfig{
		BaseURL: server.URL, Namespace: "default", Token: "secret",
		WorkerImage: "worker:latest", ServiceAccount: "sa", HTTPClient: server.Client(),
	})
	route := &modelrouter.ResolvedRoute{
		Mode: modelrouter.ModeNormal, Generation: 11, Role: modelrouter.RoleWorker,
		Provider: "openai", Model: "gpt-6.3-astra", WireAPI: modelrouter.WireAPIResponses,
		ReasoningEffort: "medium", BaseURL: "https://api.openai.com/v1",
		SecretName: "openai-model-gateway", SecretKey: "api-key",
	}
	job, err := r.CreateJob(context.Background(), JobRequest{
		TaskID: "production-frozen-route-task", AttemptID: "production-frozen-route-attempt", Route: route,
	})
	if err != nil {
		t.Fatal(err)
	}
	if job.ID == "" || requests != 2 {
		t.Fatalf("job=%+v Kubernetes API requests=%d, want non-empty job and GET+POST", job, requests)
	}
}

func TestKubernetesRuntimeRejectsUnconfiguredModelProfile(t *testing.T) {
	t.Parallel()
	r := NewKubernetesRuntime(KubernetesConfig{
		BaseURL: "http://127.0.0.1", Namespace: "default", Token: "secret",
		WorkerImage: "worker:latest", ServiceAccount: "sa", ModelProfile: "muse-spark-1.3-contributor",
	})
	if _, err := r.CreateJob(context.Background(), JobRequest{TaskID: "task-1", AttemptID: "attempt-1", ModelProfile: "openai-primary"}); err == nil || !strings.Contains(err.Error(), "model profile") {
		t.Fatalf("CreateJob() error = %v; want model profile mismatch", err)
	}
}

func TestKubernetesRuntimeRequiresKueueRequests(t *testing.T) {
	t.Parallel()
	config := KubernetesConfig{BaseURL: "http://127.0.0.1", Namespace: "default", Token: "secret", WorkerImage: "worker:latest", ServiceAccount: "sa", QueueName: "default"}
	if err := config.ValidateConfig(); err == nil || !strings.Contains(err.Error(), "CPU and memory requests") {
		t.Fatalf("ValidateConfig() error = %v, want required Kueue requests", err)
	}
}

func TestKubernetesRuntimeValidatesKubernetesQuantities(t *testing.T) {
	t.Parallel()
	base := KubernetesConfig{BaseURL: "http://127.0.0.1", Namespace: "default", Token: "secret", WorkerImage: "worker:latest", ServiceAccount: "sa", QueueName: "default", CPURequest: "500m", MemoryRequest: "1Gi"}
	for _, value := range []string{"1k", "1.5Gi", "1e3"} {
		config := base
		config.MemoryRequest = value
		if err := config.ValidateConfig(); err != nil {
			t.Errorf("quantity %q rejected: %v", value, err)
		}
	}
	for _, value := range []string{"1K", "-1Gi", "garbage"} {
		config := base
		config.MemoryRequest = value
		if err := config.ValidateConfig(); err == nil {
			t.Errorf("quantity %q accepted", value)
		}
	}
}

func TestKubernetesRuntimeUsesDirectMuseAgentdCommand(t *testing.T) {
	t.Parallel()
	command := workerCommand(KubernetesConfig{Model: "muse-spark-1.3-contributor", ModelProfile: "muse-spark-1.3-contributor"})
	if strings.Contains(command, "codex login") || strings.Contains(command, "/opt/codex/vendor") || !strings.Contains(command, "/usr/local/bin/codex-agentd") {
		t.Fatalf("Muse command = %q", command)
	}
}
func TestKubernetesRuntimeRejectsNonAttemptWorkspacePath(t *testing.T) {
	t.Parallel()
	r := NewKubernetesRuntime(KubernetesConfig{BaseURL: "http://127.0.0.1", Namespace: "default", Token: "secret", WorkerImage: "worker:latest", ServiceAccount: "sa"})
	if _, err := r.CreateJob(context.Background(), JobRequest{TaskID: "task-1", AttemptID: "attempt-1", WorkspacePath: "/workspace/other"}); err == nil {
		t.Fatal("CreateJob accepted a workspace outside the attempt scope")
	}
}

func TestKubernetesRuntimeNodeLifecycleCordonDrainRemoveAndVerify(t *testing.T) {
	t.Parallel()
	activePodDeleted := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/nodes/codex-node":
			if got := r.Header.Get("Content-Type"); got != "application/strategic-merge-patch+json" {
				t.Fatalf("cordon content type = %q", got)
			}
			var patch map[string]map[string]bool
			if err := json.NewDecoder(r.Body).Decode(&patch); err != nil || !patch["spec"]["unschedulable"] {
				t.Fatalf("cordon patch = %+v, err = %v", patch, err)
			}
			writeCordoned(w, "codex-node")
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/pods":
			if activePodDeleted {
				_, _ = io.WriteString(w, `{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"name":"daemon","namespace":"kube-system","uid":"daemon-uid","ownerReferences":[{"apiVersion":"apps/v1","kind":"DaemonSet","name":"agent","uid":"ds-uid","controller":true}]},"spec":{"nodeName":"codex-node"},"status":{"phase":"Running"}}]}`)
			} else {
				_, _ = io.WriteString(w, `{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"name":"work","namespace":"default","uid":"work-uid"},"spec":{"nodeName":"codex-node"},"status":{"phase":"Running"}},{"metadata":{"name":"daemon","namespace":"kube-system","uid":"daemon-uid","ownerReferences":[{"apiVersion":"apps/v1","kind":"DaemonSet","name":"agent","uid":"ds-uid","controller":true}]},"spec":{"nodeName":"codex-node"},"status":{"phase":"Running"}},{"metadata":{"name":"mirror","namespace":"kube-system","uid":"mirror-uid","annotations":{"kubernetes.io/config.mirror":"hash"}},"spec":{"nodeName":"codex-node"},"status":{"phase":"Running"}}]}`)
			}
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/namespaces/default/pods/work":
			activePodDeleted = true
			writeDeleted(w, "work", "work-uid")
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/nodes/codex-node":
			writeDeleted(w, "codex-node", "node-uid")
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/nodes/codex-node":
			writeNotFound(w, r)
		default:
			t.Fatalf("unexpected node lifecycle request: %s %s", r.Method, r.URL.String())
		}
	}))
	defer server.Close()
	r := NewKubernetesRuntime(KubernetesConfig{BaseURL: server.URL, Namespace: "default", Token: "secret", WorkerImage: "worker:latest", ServiceAccount: "sa", HTTPClient: server.Client(), DrainTimeout: time.Second, DrainPollInterval: time.Millisecond})
	if err := r.Cordon(context.Background(), "codex-node"); err != nil {
		t.Fatalf("Cordon() = %v", err)
	}
	if err := r.Drain(context.Background(), "codex-node"); err != nil {
		t.Fatalf("Drain() = %v", err)
	}
	if err := r.RemoveNode(context.Background(), "codex-node"); err != nil {
		t.Fatalf("RemoveNode() = %v", err)
	}
	if err := r.VerifyNodeRemoved(context.Background(), "codex-node"); err != nil {
		t.Fatalf("VerifyNodeRemoved() = %v", err)
	}
}

func TestKubernetesRuntimeCordonTreatsMissingNodeAsIdempotent(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch || r.URL.Path != "/api/v1/nodes/codex-node" {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.String())
		}
		writeNotFound(w, r)
	}))
	defer server.Close()
	r := NewKubernetesRuntime(KubernetesConfig{BaseURL: server.URL, Namespace: "default", Token: "secret", WorkerImage: "worker:latest", ServiceAccount: "sa", HTTPClient: server.Client()})
	if err := r.Cordon(context.Background(), "codex-node"); err != nil {
		t.Fatalf("Cordon() for missing node = %v", err)
	}
}

func TestKubernetesRuntimeVerifyNodeRemovedWaitsForDeletionPropagation(t *testing.T) {
	t.Parallel()
	gets := 0
	deleted := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/nodes/codex-node" {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.String())
		}
		if r.Method == http.MethodDelete {
			deleted = true
			writeDeleted(w, "codex-node", "node-uid")
			return
		}
		if r.Method != http.MethodGet {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.String())
		}
		gets++
		if gets < 3 {
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "{\"metadata\":{\"name\":\"codex-node\"}}")
			return
		}
		writeNotFound(w, r)
	}))
	defer server.Close()
	r := NewKubernetesRuntime(KubernetesConfig{BaseURL: server.URL, Namespace: "default", Token: "secret", WorkerImage: "worker:latest", ServiceAccount: "sa", HTTPClient: server.Client(), DrainTimeout: time.Second, DrainPollInterval: time.Millisecond})
	if err := r.VerifyNodeRemoved(context.Background(), "codex-node"); err != nil {
		t.Fatalf("VerifyNodeRemoved() = %v", err)
	}
	if gets < 3 {
		t.Fatalf("GET calls = %d, want propagation retry", gets)
	}
	// Verification is read-only: the deletion is REMOVE_NODE's own intent, and
	// a mutation repeated here would be replayed by a restart.
	if deleted {
		t.Fatal("VerifyNodeRemoved submitted a node deletion")
	}
}

// writeDeleted answers a deletion as the API server does: a successful Status
// that names the deleted object.
func writeDeleted(w http.ResponseWriter, name, uid string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, statusSuccess(name, uid))
}

// writeCordoned answers a cordon patch with the patched Node.
func writeCordoned(w http.ResponseWriter, node string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"kind":"Node","apiVersion":"v1","metadata":{"name":"`+node+`"},"spec":{"unschedulable":true}}`)
}

// writeCreatedJob answers a Job creation as the API server does: with the
// created object, identified by its name, a UID and the submitted labels.
func writeCreatedJob(w http.ResponseWriter, submitted map[string]any) {
	metadata, _ := submitted["metadata"].(map[string]any)
	reply := map[string]any{"kind": "Job", "apiVersion": "batch/v1", "metadata": map[string]any{"name": metadata["name"], "uid": "created-uid", "labels": metadata["labels"]}}
	_ = json.NewEncoder(w).Encode(reply)
}

func containsEnv(envs []any, name, value string) bool {
	for _, raw := range envs {
		e := raw.(map[string]any)
		if e["name"] == name && e["value"] == value {
			return true
		}
	}
	return false
}

func findEnv(envs []any, name string) (map[string]any, bool) {
	for _, raw := range envs {
		e := raw.(map[string]any)
		if e["name"] == name {
			return e, true
		}
	}
	return nil, false
}

func serveExecutionJobFixture(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"kind":"Job","apiVersion":"batch/v1","metadata":{"name":"job","uid":"uid-1","labels":{"task_id":"task","attempt_id":"attempt","executor":"k3s"}},"status":{"active":1}}`)
}

func serveExecutionPodFixture(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"name":"pod","uid":"pod-uid","labels":{"task_id":"task","attempt_id":"attempt","executor":"k3s"},"ownerReferences":[{"kind":"Job","name":"job","uid":"uid-1"}]}}]}`)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

func TestKubernetesRuntimeConfigValidationAndFailClosed(t *testing.T) {
	t.Parallel()
	for _, config := range []KubernetesConfig{{}, {BaseURL: "ftp://host", Namespace: "ns", WorkerImage: "image", ServiceAccount: "sa", Token: "x"}, {BaseURL: "http://host", Namespace: "", WorkerImage: "image", ServiceAccount: "sa", Token: "x"}, {BaseURL: "http://host", Namespace: "ns", WorkerImage: "", ServiceAccount: "sa", Token: "x"}, {BaseURL: "http://host", Namespace: "ns", WorkerImage: "image", ServiceAccount: "sa", Token: ""}} {
		if err := config.ValidateConfig(); err == nil {
			t.Fatalf("config unexpectedly valid: %+v", config)
		}
	}
	r := NewKubernetesRuntime(KubernetesConfig{})
	if _, err := r.CreateJob(context.Background(), JobRequest{TaskID: "t", AttemptID: "a"}); err == nil {
		t.Fatal("CreateJob accepted invalid config")
	}
	if _, err := r.Observe(context.Background(), "job", "task", "attempt"); err == nil {
		t.Fatal("Observe accepted invalid config")
	}
	if err := r.SendMessage(context.Background(), "job", "task", "attempt", "message"); err == nil {
		t.Fatal("SendMessage accepted invalid config")
	}
	if _, err := r.CollectResult(context.Background(), "job", "task", "attempt"); err == nil {
		t.Fatal("CollectResult accepted invalid config")
	}
}

func TestKubernetesRuntimeLongAndEmptyIdentifiersHaveDNS1123Names(t *testing.T) {
	t.Parallel()
	for _, ids := range [][2]string{{strings.Repeat("T", 200), "attempt"}, {"", ""}} {
		name := jobName(ids[0], ids[1])
		if len(name) > 63 || name[0] == '-' || name[len(name)-1] == '-' || strings.ToLower(name) != name {
			t.Fatalf("invalid name %q", name)
		}
	}
}

func TestKubernetesRuntimeObserveNotFoundIsUnknown(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { writeNotFound(w, r) }))
	defer server.Close()
	r := NewKubernetesRuntime(KubernetesConfig{BaseURL: server.URL, Namespace: "ns", WorkerImage: "image", ServiceAccount: "sa", Token: "token", HTTPClient: server.Client()})
	_, err := r.Observe(context.Background(), "job", "task", "attempt")
	if !errors.Is(err, ErrUnknown) {
		t.Fatalf("err=%v", err)
	}
}

func TestKubernetesRuntimeCancelDoesNotTreatNetworkFailureAsNotFound(t *testing.T) {
	t.Parallel()
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("network unavailable") })}
	r := NewKubernetesRuntime(KubernetesConfig{BaseURL: "http://kubernetes.invalid", Namespace: "ns", WorkerImage: "image", ServiceAccount: "sa", Token: "token", HTTPClient: client})
	if err := r.Cancel(context.Background(), "job", "task", "attempt"); !errors.Is(err, ErrUnknown) {
		t.Fatalf("Cancel() error = %v, want UNKNOWN for network failure", err)
	}
}

func TestKubernetesRuntimeCancelTreatsExplicitNotFoundAsIdempotent(t *testing.T) {
	t.Parallel()
	var methods []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.Method)
		writeNotFound(w, r)
	}))
	defer server.Close()
	r := NewKubernetesRuntime(KubernetesConfig{BaseURL: server.URL, Namespace: "ns", WorkerImage: "image", ServiceAccount: "sa", Token: "token", HTTPClient: server.Client()})
	if err := r.Cancel(context.Background(), "job", "task", "attempt"); err != nil {
		t.Fatalf("Cancel() error = %v, want idempotent success for explicit 404", err)
	}
	if !reflect.DeepEqual(methods, []string{http.MethodGet}) {
		t.Fatalf("methods = %v, want only identity GET", methods)
	}
}

func TestKubernetesRuntimeCancelUsesJobUIDDeletePrecondition(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			serveExecutionJobFixture(w)
			return
		}
		var options struct {
			Preconditions struct {
				UID string `json:"uid"`
			} `json:"preconditions"`
			PropagationPolicy string `json:"propagationPolicy"`
		}
		if err := json.NewDecoder(r.Body).Decode(&options); err != nil {
			t.Errorf("decode Job DeleteOptions: %v", err)
		}
		if options.Preconditions.UID != "uid-1" || options.PropagationPolicy != "Foreground" {
			t.Errorf("Job DeleteOptions = %+v", options)
		}
		writeDeleted(w, "job", "uid-1")
	}))
	defer server.Close()
	r := NewKubernetesRuntime(KubernetesConfig{BaseURL: server.URL, Namespace: "ns", WorkerImage: "image", ServiceAccount: "sa", Token: "token", HTTPClient: server.Client()})
	if err := r.Cancel(context.Background(), "job", "task", "attempt"); err != nil {
		t.Fatal(err)
	}
}

func TestKubernetesRuntimeFourXXDoesNotEchoResponseBody(t *testing.T) {
	t.Parallel()
	secret := "echo-secret-token"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(secret))
	}))
	defer server.Close()
	r := NewKubernetesRuntime(KubernetesConfig{BaseURL: server.URL, Namespace: "ns", WorkerImage: "image", ServiceAccount: "sa", Token: "token", HTTPClient: server.Client()})
	_, err := r.Observe(context.Background(), "job", "task", "attempt")
	if err == nil || !strings.Contains(err.Error(), "HTTP 403") || strings.Contains(err.Error(), secret) {
		t.Fatalf("err=%v", err)
	}
}

func TestKubernetesRuntimeRejectsInvalidLabelValues(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Fatal("request should be rejected before HTTP") }))
	defer server.Close()
	r := NewKubernetesRuntime(KubernetesConfig{BaseURL: server.URL, Namespace: "ns", WorkerImage: "image", ServiceAccount: "sa", Token: "token", HTTPClient: server.Client()})
	for _, req := range []JobRequest{{TaskID: "bad/value", AttemptID: "a"}, {TaskID: strings.Repeat("a", 64), AttemptID: "a"}, {TaskID: "task", AttemptID: strings.Repeat("a", 64)}} {
		if _, err := r.CreateJob(context.Background(), req); err == nil {
			t.Fatalf("request accepted: %+v", req)
		}
	}
}

func TestKubernetesRuntimeObserveMapsStates(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveExecutionJobFixture(w)
	}))
	defer server.Close()
	r := NewKubernetesRuntime(KubernetesConfig{BaseURL: server.URL, Namespace: "ns", Token: "token", WorkerImage: "image", ServiceAccount: "sa", HTTPClient: server.Client()})
	job, err := r.Observe(context.Background(), "job", "task", "attempt")
	if err != nil || job.State != JobRunning {
		t.Fatalf("job=%+v err=%v", job, err)
	}
}

func TestKubernetesRuntimeObserveRejectsMismatchedJobLabels(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"kind":"Job","apiVersion":"batch/v1","metadata":{"name":"job","uid":"uid-1","labels":{"task_id":"other-task","attempt_id":"attempt","executor":"k3s"}}}`))
	}))
	defer server.Close()
	r := NewKubernetesRuntime(KubernetesConfig{BaseURL: server.URL, Namespace: "ns", Token: "token", WorkerImage: "image", ServiceAccount: "sa", HTTPClient: server.Client()})
	if _, err := r.Observe(context.Background(), "job", "task", "attempt"); err == nil || !strings.Contains(err.Error(), "identity mismatch") {
		t.Fatalf("Observe() error = %v, want identity mismatch", err)
	}
}

func TestKubernetesRuntimeTimeoutIsUnknownAndTokenIsNotLeaked(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(100 * time.Millisecond)
	}))
	defer server.Close()
	token := "super-secret-token"
	r := NewKubernetesRuntime(KubernetesConfig{BaseURL: server.URL, Namespace: "ns", Token: token, WorkerImage: "image", ServiceAccount: "sa", HTTPClient: &http.Client{Timeout: time.Millisecond}})
	_, err := r.Observe(context.Background(), "job", "task", "attempt")
	if !errors.Is(err, ErrUnknown) || strings.Contains(err.Error(), token) {
		t.Fatalf("err=%v", err)
	}
}

func TestKubernetesRuntimeCollectResultUsesPersistentResultProxy(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/apis/batch/v1/namespaces/ns/jobs/job":
			serveExecutionJobFixture(w)
		case r.URL.Path == "/api/v1/namespaces/ns/pods":
			if r.Method != http.MethodGet || r.URL.Query().Get("labelSelector") != "job-name=job,task_id=task,attempt_id=attempt" {
				t.Errorf("pod list request: method=%s query=%s", r.Method, r.URL.RawQuery)
			}
			serveExecutionPodFixture(w)
		case r.URL.Path == "/api/v1/namespaces/ns/pods/pod:8080/proxy/v1/result":
			if r.Method != http.MethodGet {
				t.Errorf("result proxy method=%s", r.Method)
			}
			w.Write([]byte(`{"thread_id":"thread-1","events":["done"],"commit_sha":"0123456789abcdef0123456789abcdef01234567"}`))
		default:
			writeNotFound(w, r)
		}
	}))
	defer server.Close()
	r := NewKubernetesRuntime(KubernetesConfig{BaseURL: server.URL, Namespace: "ns", Token: "token", WorkerImage: "image", ServiceAccount: "sa", HTTPClient: server.Client()})
	result, err := r.CollectResult(context.Background(), "job", "task", "attempt")
	if err != nil || result.CommitSHA != "0123456789abcdef0123456789abcdef01234567" || !strings.Contains(result.Output, "thread-1") {
		t.Fatalf("result=%+v err=%v", result, err)
	}
}

func TestKubernetesRuntimeFollowUpUnsupportedAndCancelNotFound(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/apis/batch/v1/namespaces/ns/jobs/job" {
			serveExecutionJobFixture(w)
			return
		}
		w.Write([]byte(`{"kind":"PodList","apiVersion":"v1","items":[]}`))
	}))
	defer server.Close()
	r := NewKubernetesRuntime(KubernetesConfig{BaseURL: server.URL, Namespace: "ns", Token: "token", WorkerImage: "image", ServiceAccount: "sa", HTTPClient: server.Client()})
	if err := r.SendMessage(context.Background(), "job", "task", "attempt", "hi"); !errors.Is(err, ErrWorkerNotReady) {
		t.Fatalf("err=%v", err)
	}
}

func TestKubernetesRuntimeSendMessageUsesPodProxy(t *testing.T) {
	t.Parallel()
	var gotPath, gotBody string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/apis/batch/v1/namespaces/ns/jobs/job" {
			serveExecutionJobFixture(w)
			return
		}
		if r.URL.Path == "/api/v1/namespaces/ns/pods" {
			if r.Method != http.MethodGet || r.URL.Query().Get("labelSelector") != "job-name=job,task_id=task,attempt_id=attempt" {
				t.Errorf("pod list request: method=%s query=%s", r.Method, r.URL.RawQuery)
			}
			serveExecutionPodFixture(w)
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/namespaces/ns/pods/pod:8080/proxy/v1/messages" {
			t.Errorf("proxy request: method=%s path=%s", r.Method, r.URL.Path)
		}
		gotPath = r.URL.Path
		data, _ := io.ReadAll(r.Body)
		gotBody = string(data)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"thread_id":"thread-1","events":["turn/completed"]}`)
	}))
	defer server.Close()
	r := NewKubernetesRuntime(KubernetesConfig{BaseURL: server.URL, Namespace: "ns", Token: "token", WorkerImage: "image", ServiceAccount: "sa", HTTPClient: server.Client()})
	if err := r.SendMessage(context.Background(), "job", "task", "attempt", "follow up"); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/api/v1/namespaces/ns/pods/pod:8080/proxy/v1/messages" || gotBody != `{"prompt":"follow up"}` {
		t.Fatalf("path=%q body=%q", gotPath, gotBody)
	}
}

func TestKubernetesRuntimeSendMessageRejectsPodWithWrongOwner(t *testing.T) {
	t.Parallel()
	proxied := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/apis/batch/v1/namespaces/ns/jobs/job" {
			serveExecutionJobFixture(w)
			return
		}
		if r.URL.Path == "/api/v1/namespaces/ns/pods" {
			w.Write([]byte(`{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"name":"pod","labels":{"task_id":"task","attempt_id":"attempt","executor":"k3s"},"ownerReferences":[{"kind":"Job","name":"different-job","uid":"uid-1"}]}}]}`))
			return
		}
		proxied = true
	}))
	defer server.Close()
	r := NewKubernetesRuntime(KubernetesConfig{BaseURL: server.URL, Namespace: "ns", Token: "token", WorkerImage: "image", ServiceAccount: "sa", HTTPClient: server.Client()})
	if err := r.SendMessage(context.Background(), "job", "task", "attempt", "do not proxy"); err == nil || !strings.Contains(err.Error(), "owner mismatch") {
		t.Fatalf("SendMessage() error = %v, want owner mismatch", err)
	}
	if proxied {
		t.Fatal("SendMessage reached the Pod proxy for a mismatched owner")
	}
}

func TestKubernetesRuntimeCollectResultRequiresCommitSHA(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/apis/batch/v1/namespaces/ns/jobs/job" {
			serveExecutionJobFixture(w)
			return
		}
		if r.URL.Path == "/api/v1/namespaces/ns/pods" {
			if r.Method != http.MethodGet || r.URL.Query().Get("labelSelector") != "job-name=job,task_id=task,attempt_id=attempt" {
				t.Errorf("pod list request: method=%s query=%s", r.Method, r.URL.RawQuery)
			}
			serveExecutionPodFixture(w)
			return
		}
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/namespaces/ns/pods/pod:8080/proxy/v1/result" {
			t.Errorf("result proxy request: method=%s path=%s", r.Method, r.URL.Path)
		}
		w.Write([]byte(`{"thread_id":"thread-1","events":["done"]}`))
	}))
	defer server.Close()
	r := NewKubernetesRuntime(KubernetesConfig{BaseURL: server.URL, Namespace: "ns", Token: "token", WorkerImage: "image", ServiceAccount: "sa", HTTPClient: server.Client()})
	if _, err := r.CollectResult(context.Background(), "job", "task", "attempt"); !errors.Is(err, ErrResultProtocol) {
		t.Fatalf("err=%v", err)
	}
}

func TestKubernetesRuntimeCollectResultRejectsInvalidCommitSHA(t *testing.T) {
	t.Parallel()
	for _, commitSHA := range []string{"abc123", "0123456789abcdef0123456789abcdef0123456z"} {
		t.Run(commitSHA, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/apis/batch/v1/namespaces/ns/jobs/job" {
					serveExecutionJobFixture(w)
					return
				}
				if r.URL.Path == "/api/v1/namespaces/ns/pods" {
					serveExecutionPodFixture(w)
					return
				}
				w.Write([]byte(`{"thread_id":"thread-1","events":["done"],"commit_sha":"` + commitSHA + `"}`))
			}))
			defer server.Close()
			r := NewKubernetesRuntime(KubernetesConfig{BaseURL: server.URL, Namespace: "ns", Token: "token", WorkerImage: "image", ServiceAccount: "sa", HTTPClient: server.Client()})
			if _, err := r.CollectResult(context.Background(), "job", "task", "attempt"); !errors.Is(err, ErrResultProtocol) {
				t.Fatalf("err=%v", err)
			}
		})
	}
}

func TestKubernetesRuntimeCleanupExecutionDeletesJobAndVerifiesPodsGone(t *testing.T) {
	t.Parallel()
	jobDeleted := false
	podDeleted := false
	jobID := jobName("task", "attempt")
	jobPath := "/apis/batch/v1/namespaces/ns/jobs/" + jobID
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case jobPath:
			if r.Method == http.MethodDelete {
				var options struct {
					Preconditions struct {
						UID string `json:"uid"`
					} `json:"preconditions"`
					PropagationPolicy string `json:"propagationPolicy"`
				}
				if err := json.NewDecoder(r.Body).Decode(&options); err != nil {
					t.Errorf("decode Job DeleteOptions: %v", err)
				}
				if options.Preconditions.UID != "uid-1" || options.PropagationPolicy != "Foreground" {
					t.Errorf("Job DeleteOptions = %+v", options)
				}
				jobDeleted = true
				writeDeleted(w, jobID, "uid-1")
				return
			}
			if jobDeleted {
				writeNotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"kind":"Job","apiVersion":"batch/v1","metadata":{"name":"`+jobID+`","uid":"uid-1","labels":{"task_id":"task","attempt_id":"attempt","executor":"k3s"}}}`)
		case "/api/v1/namespaces/ns/pods/pod":
			if r.Method != http.MethodDelete {
				t.Errorf("orphan Pod delete method = %s", r.Method)
			}
			var options struct {
				Preconditions struct {
					UID string `json:"uid"`
				} `json:"preconditions"`
			}
			if err := json.NewDecoder(r.Body).Decode(&options); err != nil {
				t.Errorf("decode Pod DeleteOptions: %v", err)
			}
			if options.Preconditions.UID != "pod-uid" {
				t.Errorf("Pod DeleteOptions = %+v", options)
			}
			podDeleted = true
			writeDeleted(w, "pod", "pod-uid")
		case "/api/v1/namespaces/ns/pods":
			if r.URL.Query().Get("labelSelector") != "job-name="+jobID+",task_id=task,attempt_id=attempt" {
				t.Errorf("Pod selector = %q", r.URL.Query().Get("labelSelector"))
			}
			if podDeleted {
				w.Write([]byte(`{"kind":"PodList","apiVersion":"v1","items":[]}`))
				return
			}
			w.Write([]byte(`{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"name":"pod","uid":"pod-uid","labels":{"task_id":"task","attempt_id":"attempt","executor":"k3s"},"ownerReferences":[{"kind":"Job","name":"` + jobID + `","uid":"uid-1"}]}}]}`))
		default:
			t.Errorf("unexpected cleanup request %s %s", r.Method, r.URL.String())
			writeNotFound(w, r)
		}
	}))
	defer server.Close()
	r := NewKubernetesRuntime(KubernetesConfig{BaseURL: server.URL, Namespace: "ns", Token: "token", WorkerImage: "image", ServiceAccount: "sa", HTTPClient: server.Client(), DrainTimeout: time.Second, DrainPollInterval: time.Millisecond})
	if err := r.CleanupExecution(context.Background(), "task", "attempt"); err != nil {
		t.Fatal(err)
	}
	if !jobDeleted || !podDeleted {
		t.Fatalf("cleanup jobDeleted=%t podDeleted=%t", jobDeleted, podDeleted)
	}
}

func TestKubernetesRuntimeCleanupRejectsRecreatedJobUID(t *testing.T) {
	t.Parallel()
	jobID := jobName("task", "attempt")
	jobPath := "/apis/batch/v1/namespaces/ns/jobs/" + jobID
	gets, podDeletes := 0, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case jobPath:
			if r.Method == http.MethodDelete {
				writeDeleted(w, jobID, "uid-1")
				return
			}
			gets++
			uid := "uid-1"
			if gets > 1 {
				uid = "uid-2"
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"kind":"Job","apiVersion":"batch/v1","metadata":{"name":"`+jobID+`","uid":"`+uid+`","labels":{"task_id":"task","attempt_id":"attempt","executor":"k3s"}}}`)
		case "/api/v1/namespaces/ns/pods":
			w.Write([]byte(`{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"name":"pod","uid":"pod-uid","labels":{"task_id":"task","attempt_id":"attempt","executor":"k3s"},"ownerReferences":[{"kind":"Job","name":"` + jobID + `","uid":"uid-2"}]}}]}`))
		case "/api/v1/namespaces/ns/pods/pod":
			podDeletes++
			writeDeleted(w, "pod", "pod-uid")
		default:
			writeNotFound(w, r)
		}
	}))
	defer server.Close()
	r := NewKubernetesRuntime(KubernetesConfig{BaseURL: server.URL, Namespace: "ns", WorkerImage: "image", ServiceAccount: "sa", Token: "token", HTTPClient: server.Client(), DrainTimeout: time.Second, DrainPollInterval: time.Millisecond})
	if err := r.CleanupExecution(context.Background(), "task", "attempt"); err == nil || !strings.Contains(err.Error(), "identity") {
		t.Fatalf("CleanupExecution() error = %v, want Job identity failure", err)
	}
	if podDeletes != 0 {
		t.Fatalf("deleted %d Pod(s) owned by a recreated Job", podDeletes)
	}
}

func TestKubernetesRuntimeCreateJobSupportsHardeningAndNodeSelector(t *testing.T) {
	t.Parallel()
	var manifest map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			writeNotFound(w, r)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&manifest); err != nil {
			t.Fatal(err)
		}
		w.WriteHeader(http.StatusCreated)
		writeCreatedJob(w, manifest)
	}))
	defer server.Close()
	r := NewKubernetesRuntime(KubernetesConfig{
		BaseURL:               server.URL,
		Namespace:             "codex",
		Token:                 "secret",
		WorkerImage:           "worker:latest",
		ServiceAccount:        "codex-worker",
		QueueName:             "default",
		CPURequest:            "500m",
		MemoryRequest:         "512Mi",
		CPULimit:              "1",
		MemoryLimit:           "1Gi",
		NodeSelector:          map[string]string{"codex.homelab/role": "worker"},
		EphemeralStorageLimit: "8Gi",
		ActiveDeadlineSeconds: 1800,
		HardenedPodSecurity:   true,
		HTTPClient:            server.Client(),
	})
	if _, err := r.CreateJob(context.Background(), JobRequest{TaskID: "task-hard", AttemptID: "attempt-hard"}); err != nil {
		t.Fatal(err)
	}
	jobSpec := manifest["spec"].(map[string]any)
	if jobSpec["activeDeadlineSeconds"] != float64(1800) {
		t.Fatalf("activeDeadlineSeconds = %v, want 1800", jobSpec["activeDeadlineSeconds"])
	}
	podSpec := jobSpec["template"].(map[string]any)["spec"].(map[string]any)
	if _, hasNodeName := podSpec["nodeName"]; hasNodeName {
		t.Fatalf("nodeName unexpectedly set: %v", podSpec["nodeName"])
	}
	nodeSelector := podSpec["nodeSelector"].(map[string]any)
	if nodeSelector["codex.homelab/role"] != "worker" {
		t.Fatalf("nodeSelector = %v", nodeSelector)
	}
	if podSpec["hostNetwork"] != false || podSpec["hostIPC"] != false {
		t.Fatalf("hostNetwork/hostIPC = %v/%v", podSpec["hostNetwork"], podSpec["hostIPC"])
	}
	podSC := podSpec["securityContext"].(map[string]any)
	if podSC["seccompProfile"].(map[string]any)["type"] != "RuntimeDefault" {
		t.Fatalf("pod securityContext = %v", podSC)
	}
	emptyDir := podSpec["volumes"].([]any)[0].(map[string]any)["emptyDir"].(map[string]any)
	if emptyDir["sizeLimit"] != "8Gi" {
		t.Fatalf("emptyDir = %v, want sizeLimit 8Gi", emptyDir)
	}
	container := podSpec["containers"].([]any)[0].(map[string]any)
	limits := container["resources"].(map[string]any)["limits"].(map[string]any)
	if limits["ephemeral-storage"] != "8Gi" {
		t.Fatalf("limits = %v", limits)
	}
	sc := container["securityContext"].(map[string]any)
	if sc["allowPrivilegeEscalation"] != false {
		t.Fatalf("allowPrivilegeEscalation = %v", sc["allowPrivilegeEscalation"])
	}
	drops := sc["capabilities"].(map[string]any)["drop"].([]any)
	if len(drops) != 1 || drops[0] != "ALL" {
		t.Fatalf("capabilities.drop = %v", drops)
	}
}

func TestKubernetesConfigRejectsInvalidHardeningAndSelectorSettings(t *testing.T) {
	t.Parallel()
	base := KubernetesConfig{
		BaseURL:        "https://k3s.example:6443",
		Namespace:      "codex",
		Token:          "secret",
		WorkerImage:    "worker:latest",
		ServiceAccount: "codex-worker",
	}
	badSelector := base
	badSelector.NodeSelector = map[string]string{"bad key!": "worker"}
	if err := badSelector.ValidateConfig(); err == nil {
		t.Fatal("accepted invalid nodeSelector key")
	}
	badStorage := base
	badStorage.EphemeralStorageLimit = "not-a-qty"
	if err := badStorage.ValidateConfig(); err == nil {
		t.Fatal("accepted invalid ephemeral-storage limit")
	}
	badDeadline := base
	badDeadline.ActiveDeadlineSeconds = -1
	if err := badDeadline.ValidateConfig(); err == nil {
		t.Fatal("accepted negative activeDeadlineSeconds")
	}
}

func TestKubernetesRuntimeCleanupDoesNotDeleteOrphanPodWithoutKnownJobUID(t *testing.T) {
	t.Parallel()
	jobID := jobName("task", "attempt")
	podDeletes := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/apis/batch/v1/namespaces/ns/jobs/" + jobID:
			writeNotFound(w, r)
		case "/api/v1/namespaces/ns/pods":
			w.Write([]byte(`{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"name":"pod","uid":"pod-uid","labels":{"task_id":"task","attempt_id":"attempt","executor":"k3s"},"ownerReferences":[{"kind":"Job","name":"` + jobID + `","uid":"unknown-original-uid"}]}}]}`))
		case "/api/v1/namespaces/ns/pods/pod":
			podDeletes++
			writeDeleted(w, "pod", "pod-uid")
		default:
			writeNotFound(w, r)
		}
	}))
	defer server.Close()
	r := NewKubernetesRuntime(KubernetesConfig{BaseURL: server.URL, Namespace: "ns", WorkerImage: "image", ServiceAccount: "sa", Token: "token", HTTPClient: server.Client(), DrainTimeout: 20 * time.Millisecond, DrainPollInterval: time.Millisecond})
	if err := r.CleanupExecution(context.Background(), "task", "attempt"); err == nil {
		t.Fatal("CleanupExecution() succeeded without evidence tying an orphan Pod to the original Job UID")
	}
	if podDeletes != 0 {
		t.Fatalf("deleted %d orphan Pod(s) without a known Job UID", podDeletes)
	}
}

func TestKubernetesRuntimeMountsReadOnlyHostToolchains(t *testing.T) {
	t.Parallel()
	var manifest map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			writeNotFound(w, r)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&manifest); err != nil {
			t.Fatal(err)
		}
		w.WriteHeader(http.StatusCreated)
		writeCreatedJob(w, manifest)
	}))
	defer server.Close()
	r := NewKubernetesRuntime(KubernetesConfig{
		BaseURL:           server.URL,
		Namespace:         "default",
		WorkerImage:       "worker:latest",
		ServiceAccount:    "sa",
		Token:             "secret",
		ToolchainHostPath: "/opt/codex-toolchains",
		ToolchainPaths:    []string{"/opt/codex-toolchains/dart-sdk/bin"},
		HTTPClient:        server.Client(),
	})
	if _, err := r.CreateJob(context.Background(), JobRequest{TaskID: "task-tc", AttemptID: "attempt-tc"}); err != nil {
		t.Fatalf("CreateJob() error = %v", err)
	}
	spec := manifest["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
	volumes := spec["volumes"].([]any)
	foundVol := false
	for _, item := range volumes {
		v := item.(map[string]any)
		if v["name"] == "codex-toolchains" {
			hp := v["hostPath"].(map[string]any)
			if hp["path"] == "/opt/codex-toolchains" && hp["type"] == "Directory" {
				foundVol = true
			}
		}
	}
	if !foundVol {
		t.Fatalf("missing codex-toolchains hostPath volume: %v", volumes)
	}
	container := spec["containers"].([]any)[0].(map[string]any)
	mounts := container["volumeMounts"].([]any)
	foundMount := false
	for _, item := range mounts {
		m := item.(map[string]any)
		if m["name"] == "codex-toolchains" && m["mountPath"] == "/opt/codex-toolchains" && m["readOnly"] == true {
			foundMount = true
		}
	}
	if !foundMount {
		t.Fatalf("missing readOnly codex-toolchains mount: %v", mounts)
	}
	if !containsEnv(container["env"].([]any), "CODEX_TOOLCHAIN_PATHS", "/opt/codex-toolchains/dart-sdk/bin") {
		t.Fatalf("missing CODEX_TOOLCHAIN_PATHS env: %v", container["env"])
	}

	for _, bad := range []KubernetesConfig{
		{BaseURL: "https://k3s.invalid", Namespace: "ns", WorkerImage: "img", ServiceAccount: "sa", Token: "t", ToolchainPaths: []string{"/opt/codex-toolchains/dart-sdk/bin"}},
		{BaseURL: "https://k3s.invalid", Namespace: "ns", WorkerImage: "img", ServiceAccount: "sa", Token: "t", ToolchainHostPath: "/etc/host"},
		{BaseURL: "https://k3s.invalid", Namespace: "ns", WorkerImage: "img", ServiceAccount: "sa", Token: "t", ToolchainHostPath: "/opt/codex-toolchains", ToolchainPaths: []string{"/opt/codex-toolchains/../etc"}},
		{BaseURL: "https://k3s.invalid", Namespace: "ns", WorkerImage: "img", ServiceAccount: "sa", Token: "t", ToolchainHostPath: "/opt/codex-toolchains", ToolchainPaths: []string{"/usr/local/evil"}},
		{BaseURL: "https://k3s.invalid", Namespace: "ns", WorkerImage: "img", ServiceAccount: "sa", Token: "t", RuntimeClassName: "INVALID_CLASS!"},
	} {
		if err := bad.ValidateConfig(); err == nil {
			t.Fatalf("ValidateConfig() unexpectedly accepted invalid toolchain/runtimeClass config: %+v", bad)
		}
	}
}

func TestKubernetesRepositoryHostPath(t *testing.T) {
	t.Parallel()
	var manifest map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			writeNotFound(w, r)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&manifest); err != nil {
			t.Fatalf("decode Job: %v", err)
		}
		w.WriteHeader(http.StatusCreated)
		writeCreatedJob(w, manifest)
	}))
	defer server.Close()
	r := NewKubernetesRuntime(KubernetesConfig{
		BaseURL:            server.URL,
		Namespace:          "default",
		WorkerImage:        "worker:latest",
		ServiceAccount:     "sa",
		Token:              "secret",
		RepositoryHostPath: "/opt/codex-repositories",
		HTTPClient:         server.Client(),
	})
	if err := r.config.ValidateConfig(); err != nil {
		t.Fatalf("ValidateConfig() error = %v", err)
	}
	if _, err := r.CreateJob(context.Background(), JobRequest{TaskID: "task-repo", AttemptID: "attempt-repo"}); err != nil {
		t.Fatalf("CreateJob() error = %v", err)
	}
	spec := manifest["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
	volumes := spec["volumes"].([]any)
	foundVol := false
	for _, item := range volumes {
		v := item.(map[string]any)
		if v["name"] == "codex-repositories" {
			hp := v["hostPath"].(map[string]any)
			if hp["path"] == "/opt/codex-repositories" && hp["type"] == "Directory" {
				foundVol = true
			}
		}
	}
	if !foundVol {
		t.Fatalf("missing codex-repositories hostPath volume: %v", volumes)
	}
	container := spec["containers"].([]any)[0].(map[string]any)
	mounts := container["volumeMounts"].([]any)
	foundMount := false
	for _, item := range mounts {
		m := item.(map[string]any)
		if m["name"] == "codex-repositories" && m["mountPath"] == "/opt/codex-repositories" && m["readOnly"] == true {
			foundMount = true
		}
	}
	if !foundMount {
		t.Fatalf("missing readOnly codex-repositories mount: %v", mounts)
	}
	for _, bad := range []string{"/etc/host", "/opt", "/opt/", "/opt/../etc", "/opt/codex\n"} {
		cfg := KubernetesConfig{
			BaseURL:            "https://k3s.invalid",
			Namespace:          "ns",
			WorkerImage:        "img",
			ServiceAccount:     "sa",
			Token:              "t",
			RepositoryHostPath: bad,
		}
		if err := cfg.ValidateConfig(); err == nil {
			t.Fatalf("ValidateConfig() unexpectedly accepted RepositoryHostPath=%q", bad)
		}
	}
}

func TestKubernetesRuntimeClassName(t *testing.T) {
	t.Parallel()
	var manifest map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			writeNotFound(w, r)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&manifest); err != nil {
			t.Fatal(err)
		}
		w.WriteHeader(http.StatusCreated)
		writeCreatedJob(w, manifest)
	}))
	defer server.Close()
	r := NewKubernetesRuntime(KubernetesConfig{
		BaseURL:          server.URL,
		Namespace:        "default",
		WorkerImage:      "worker:latest",
		ServiceAccount:   "sa",
		Token:            "secret",
		RuntimeClassName: "kata",
		HTTPClient:       server.Client(),
	})
	if _, err := r.CreateJob(context.Background(), JobRequest{TaskID: "task-rc", AttemptID: "attempt-rc"}); err != nil {
		t.Fatalf("CreateJob() error = %v", err)
	}
	spec := manifest["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
	if spec["runtimeClassName"] != "kata" {
		t.Fatalf("runtimeClassName = %v, want kata", spec["runtimeClassName"])
	}
}
