package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/agent-homelab/internal/modelrouter"
	"github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

type legacyWorkerTransport func(*http.Request) (*http.Response, error)

func (f legacyWorkerTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestLegacyWorkerOptInPropagatesOnlyExplicitControllerConfiguration(t *testing.T) {
	const key = "HOMELAB_LEGACY_EXECUTABLE_UNFREEZE"
	const allowed = "owner-break-glass-retained-line"

	// Exercise the real worker entry-point guard with -help only. No worker
	// configuration, workspace, Codex process or listener can start in this mode.
	binary := filepath.Join(t.TempDir(), "agentd.exe")
	buildCtx, cancelBuild := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancelBuild()
	if output, err := exec.CommandContext(buildCtx, "go", "build", "-o", binary, "../agentd").CombinedOutput(); err != nil {
		t.Fatalf("build agentd: %v\n%s", err, output)
	}

	for _, tc := range []struct {
		name, value string
		unset       bool
	}{
		{name: "unset", unset: true},
		{name: "empty"},
		{name: "one", value: "1"},
		{name: "true", value: "true"},
		{name: "wrong", value: "not-authorized"},
		{name: "case", value: strings.ToUpper(allowed)},
		{name: "leading-space", value: " " + allowed},
		{name: "trailing-newline", value: allowed + "\n"},
		{name: "exact", value: allowed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, ambient := range []string{"", allowed} {
				name := "ambient-empty"
				if ambient != "" {
					name = "ambient-allowed"
				}
				t.Run(name, func(t *testing.T) {
					setControllerEnvironment(t)
					for _, name := range []string{"SESSION_RUNTIME_TEMPLATE_VMID", "SESSION_WORKSPACE_SIZE_GIB", "CODEX_MODEL", "CODEX_MODEL_PROFILE", "CODEX_WIRE_API", "CODEX_MODEL_REASONING_EFFORT", "CODEX_OPENAI_BASE_URL", "CODEX_MODEL_SECRET_NAME", "CODEX_MODEL_SECRET_KEY", "KUEUE_QUEUE_NAME", "KUBERNETES_CPU_REQUEST", "KUBERNETES_CPU_LIMIT", "KUBERNETES_MEMORY_REQUEST", "KUBERNETES_MEMORY_LIMIT"} {
						t.Setenv(name, "")
					}
					t.Setenv("CODEX_OPENAI_ROUTE_BASE_URL", "https://openai.example.invalid/v1")
					t.Setenv("CODEX_OPENAI_ROUTE_SECRET_NAME", "openai-route")
					t.Setenv("CODEX_OPENAI_ROUTE_SECRET_KEY", "api-key")
					t.Setenv("CODEX_CCH_ROUTE_BASE_URL", "https://cch.example.invalid/v1")
					t.Setenv("CODEX_CCH_ROUTE_SECRET_NAME", "cch-route")
					t.Setenv("CODEX_CCH_ROUTE_SECRET_KEY", "api-key")
					t.Setenv(key, tc.value)
					if tc.unset {
						if err := os.Unsetenv(key); err != nil {
							t.Fatal(err)
						}
					}
					config, err := loadEnvironmentConfig()
					if err != nil {
						t.Fatal(err)
					}
					// Changing the process environment after config assembly must
					// neither grant nor revoke the runtime's explicit opt-in.
					t.Setenv(key, ambient)
					var pod struct {
						Metadata struct {
							Name   string
							Labels map[string]string
						}
						Spec struct {
							Template struct {
								Spec struct {
									Containers []struct {
										Env []struct{ Name, Value string }
									}
								}
							}
						}
					}
					var methods []string
					config.Kubernetes.HTTPClient = &http.Client{Transport: legacyWorkerTransport(func(r *http.Request) (*http.Response, error) {
						methods = append(methods, r.Method)
						status, body := http.StatusNotFound, legacyNotFoundBody(r.URL.Path)
						switch r.Method {
						case http.MethodGet:
						case http.MethodPost:
							defer r.Body.Close()
							if err := json.NewDecoder(r.Body).Decode(&pod); err != nil {
								t.Fatal(err)
							}
							// Kubernetes confirms the submitted identity with a UID;
							// a generic name-only reply cannot settle a creation.
							encoded, err := json.Marshal(map[string]any{"kind": "Job", "apiVersion": "batch/v1", "metadata": map[string]any{
								"name": pod.Metadata.Name, "uid": "synthetic-worker-job-uid", "labels": pod.Metadata.Labels,
							}})
							if err != nil {
								t.Fatal(err)
							}
							status, body = http.StatusCreated, string(encoded)
						default:
							t.Fatalf("unexpected method %s", r.Method)
						}
						return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
					})}
					route, err := modelrouter.Resolve(modelrouter.ModeNormal, modelrouter.RoleWorker, config.Routes)
					if err != nil {
						t.Fatal(err)
					}
					route.Generation = 1
					config.Kubernetes.WorkerControlRoot = "/var/lib/codex-worker/control"
					config.Kubernetes.WorkerPolicyPath = "/etc/codex-worker/source.json"
					config.Kubernetes.WorkerPolicySecretName = "worker-source"
					config.Kubernetes.WorkerPolicySecretKey = "policy.json"
					config.Kubernetes.WorkerResultAuthorName = "Test Worker"
					config.Kubernetes.WorkerResultAuthorEmail = "worker@users.noreply.github.com"
					prompt := "synthetic initial turn"
					routeJSON, _ := json.Marshal(route)
					spec := workerprotocol.Spec{Version: workerprotocol.Version, TaskID: "test-task", AttemptID: "test-attempt", Repository: "owner/repo", RepositoryIdentity: "sha256:" + strings.Repeat("b", 64), RequestedRef: "main", CanonicalRef: "refs/heads/main", BaseCommit: strings.Repeat("a", 40), ObjectFormat: "sha1", Branch: workerprotocol.ExpectedBranch("test-task", "test-attempt"), ValidationCommand: []string{"true"}, InitialPromptSHA256: workerprotocol.Hash([]byte(prompt)), RouteSHA256: workerprotocol.Hash(routeJSON)}
					runtime := k3s.NewProductionKubernetesRuntime(config.Kubernetes)
					request := k3s.JobRequest{CreationOperationID: "fixture-create", TaskID: spec.TaskID, AttemptID: spec.AttemptID, Route: &route, Repository: spec.Repository, BaseRef: spec.BaseCommit, Prompt: prompt, ValidationCommand: spec.ValidationCommand, Protocol: &k3s.ProtocolLaunch{Spec: spec, VerifierSHA256: strings.Repeat("c", 64), KeyID: "test-key"}}
					if _, err := runtime.CreateJob(context.Background(), request); err != nil {
						t.Fatal(err)
					}
					if strings.Join(methods, ",") != "GET,POST" || len(pod.Spec.Template.Spec.Containers) != 1 {
						t.Fatalf("methods=%v containers=%d", methods, len(pod.Spec.Template.Spec.Containers))
					}
					state := t.TempDir()
					workerEnv := []string{"HOME=" + state, "USERPROFILE=" + state}
					count := 0
					for _, entry := range pod.Spec.Template.Spec.Containers[0].Env {
						if entry.Name == key {
							count++
							if entry.Value != allowed {
								t.Errorf("worker opt-in differs from the exact guard contract")
							}
							workerEnv = append(workerEnv, entry.Name+"="+entry.Value)
						}
					}
					want := 0
					if tc.value == allowed {
						want = 1
					}
					if count != want {
						t.Errorf("worker opt-in entries=%d, want %d", count, want)
					}
					ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer cancel()
					cmd := exec.CommandContext(ctx, binary, "-help")
					cmd.Dir, cmd.Env = state, workerEnv
					output, err := cmd.CombinedOutput()
					if want == 1 {
						if err != nil || !strings.Contains(string(output), "Usage of ") {
							t.Errorf("authorized worker help: %v, output=%q", err, output)
						}
					} else {
						var exitErr *exec.ExitError
						if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 || string(output) != "agentd is retired and frozen; refusing to run. See docs/migration/frozen-audit-disposition-2026-10-14.md.\n" {
							t.Errorf("unauthorized worker help: %v, output=%q", err, output)
						}
					}
					if ctx.Err() != nil {
						t.Fatal(ctx.Err())
					}
					entries, err := os.ReadDir(state)
					if err != nil || len(entries) != 0 {
						t.Fatalf("worker help changed state: %v, %v", entries, err)
					}
				})
			}
		})
	}
}

// legacyNotFoundBody is the API server's NotFound Status for the Job a
// request path names; the k3s runtime accepts a 404 as absence only with it.
func legacyNotFoundBody(path string) string {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	encoded, _ := json.Marshal(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404, "details": map[string]any{"name": parts[len(parts)-1], "group": "batch", "kind": "jobs"}})
	return string(encoded)
}
