package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/api"
	"github.com/WilliamLi0623/agent-homelab/internal/capacity"
	"github.com/WilliamLi0623/agent-homelab/internal/controllercustody"
	"github.com/WilliamLi0623/agent-homelab/internal/orchestrator"
	"github.com/WilliamLi0623/agent-homelab/internal/repositorysource"
	"github.com/WilliamLi0623/agent-homelab/internal/workercontrol"
)

func TestNewHandlerServesControllerHealth(t *testing.T) {
	handler, closeStore, err := newHandler(filepath.Join(t.TempDir(), "controller.sqlite"))
	if err != nil {
		t.Fatalf("newHandler() error = %v", err)
	}
	t.Cleanup(closeStore)

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/health", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("health status = %d, want %d", recorder.Code, http.StatusOK)
	}
}

func TestNewHandlerFailsClosedWhenDispatcherIsNotConfigured(t *testing.T) {
	handler, closeStore, err := newHandler(filepath.Join(t.TempDir(), "controller.sqlite"))
	if err != nil {
		t.Fatalf("newHandler() error = %v", err)
	}
	t.Cleanup(closeStore)

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/ready", nil))
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("readiness status = %d, want %d", recorder.Code, http.StatusServiceUnavailable)
	}
}

func TestNewHandlerWithDispatcherServesReady(t *testing.T) {
	handler, closeStore, err := newHandlerWithDispatcher(filepath.Join(t.TempDir(), "controller.sqlite"), testDispatcher{})
	if err != nil {
		t.Fatalf("newHandlerWithDispatcher() error = %v", err)
	}
	t.Cleanup(closeStore)

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/ready", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("readiness status = %d, want %d", recorder.Code, http.StatusOK)
	}
}

func TestNewHandlerFromEnvironmentFailsClosedWithoutLeakingSecrets(t *testing.T) {
	setControllerEnvironment(t)
	const token = "production-secret-token"
	t.Setenv("PROXMOX_TOKEN", token)
	t.Setenv("KUBERNETES_BASE_URL", "")

	handler, closeStore, err := newTestHandlerFromEnvironment(t, filepath.Join(t.TempDir(), "controller.sqlite"))
	if err != nil {
		t.Fatalf("newTestHandlerFromEnvironment() error = %v", err)
	}
	t.Cleanup(closeStore)

	for _, path := range []string{"/v1/health", "/v1/ready"} {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if path == "/v1/health" && recorder.Code != http.StatusOK {
			t.Fatalf("health status = %d, want %d", recorder.Code, http.StatusOK)
		}
		if path == "/v1/ready" && recorder.Code != http.StatusServiceUnavailable {
			t.Fatalf("readiness status = %d, want %d", recorder.Code, http.StatusServiceUnavailable)
		}
		if strings.Contains(recorder.Body.String(), token) {
			t.Fatalf("%s response leaked token", path)
		}
	}
}

func TestNewHandlerFromEnvironmentServesReadyWithCompleteConfig(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(server.Close)
	setControllerEnvironment(t)
	t.Setenv("PROXMOX_BASE_URL", server.URL)
	t.Setenv("KUBERNETES_BASE_URL", server.URL)
	const proxmoxToken = "production-proxmox-token"
	const kubernetesToken = "production-kubernetes-token"
	t.Setenv("PROXMOX_TOKEN", proxmoxToken)
	t.Setenv("KUBERNETES_TOKEN", kubernetesToken)

	handler, closeStore, err := newTestHandlerFromEnvironment(t, filepath.Join(t.TempDir(), "controller.sqlite"))
	if err != nil {
		t.Fatalf("newTestHandlerFromEnvironment() error = %v", err)
	}
	t.Cleanup(closeStore)

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/ready", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("readiness status = %d, want %d; body=%s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), proxmoxToken) || strings.Contains(recorder.Body.String(), kubernetesToken) {
		t.Fatal("readiness response leaked a token")
	}
}

type testDispatcher struct{}

func (testDispatcher) Dispatch(context.Context, orchestrator.Request) (orchestrator.Dispatch, error) {
	return orchestrator.Dispatch{}, nil
}

var _ api.Dispatcher = testDispatcher{}

func TestNewHandlerFromEnvironmentConstructsOptionalSessionRuntime(t *testing.T) {
	proxmoxServer := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(proxmoxServer.Close)
	setControllerEnvironment(t)
	t.Setenv("PROXMOX_BASE_URL", proxmoxServer.URL)
	t.Setenv("KUBERNETES_BASE_URL", proxmoxServer.URL)
	t.Setenv("SESSION_RUNTIME_TEMPLATE_VMID", "3900")
	t.Setenv("SESSION_WORKSPACE_SIZE_GIB", "32")
	t.Setenv("SESSION_PROXMOX_TOKEN", "independent-session-proxmox-token")

	handler, closeStore, err := newTestHandlerFromEnvironment(t, filepath.Join(t.TempDir(), "controller.sqlite"))
	if err != nil {
		t.Fatalf("newTestHandlerFromEnvironment() error = %v", err)
	}
	t.Cleanup(closeStore)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/ready", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("readiness status = %d, want %d; body=%s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/sessions", nil))
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("unauthenticated Session route status = %d, want 404", recorder.Code)
	}
}

func TestNewHandlerFromEnvironmentConstructsSessionBootstrapWithoutExposingAPI(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("production bootstrap driver requires Linux private-material checks")
	}
	proxmoxServer := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(proxmoxServer.Close)
	setControllerEnvironment(t)
	t.Setenv("PROXMOX_BASE_URL", proxmoxServer.URL)
	t.Setenv("KUBERNETES_BASE_URL", proxmoxServer.URL)
	t.Setenv("SESSION_RUNTIME_TEMPLATE_VMID", "3900")
	t.Setenv("SESSION_WORKSPACE_SIZE_GIB", "32")
	t.Setenv("SESSION_PROXMOX_TOKEN", "independent-session-proxmox-token")
	t.Setenv("SESSION_BOOTSTRAP_ENABLED", "true")
	root, keygen := hermeticBootstrapRoot(t)
	materialRoot := filepath.Join(root, "ssh")
	backupRoot := filepath.Join(root, "backups")
	for _, dir := range []string{materialRoot, backupRoot} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatalf("create private fixture directory: %v", err)
		}
	}
	t.Setenv("SESSION_SSH_MATERIAL_ROOT", materialRoot)
	t.Setenv("SESSION_SSH_KEYGEN", keygen)
	t.Setenv("SESSION_BOOTSTRAP_BACKUP_ROOT", backupRoot)
	t.Setenv("SESSION_BOOTSTRAP_ARTIFACT_ROOT", "/var/lib/codex-bootstrap-artifacts")
	t.Setenv("SESSION_BOOTSTRAP_HELPER_PATH", "/var/lib/codex-bootstrap-helpers/installer")
	t.Setenv("SESSION_BOOTSTRAP_HELPER_SHA256", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	t.Setenv("SESSION_SSH_EXECUTABLE", "/usr/bin/ssh")

	handler, closeStore, err := newTestHandlerFromEnvironment(t, filepath.Join(root, "controller.sqlite"))
	if err != nil {
		t.Fatalf("newTestHandlerFromEnvironment() with explicit bootstrap config: %v", err)
	}
	t.Cleanup(closeStore)
	ready := httptest.NewRecorder()
	handler.ServeHTTP(ready, httptest.NewRequest(http.MethodGet, "/v1/ready", nil))
	if ready.Code != http.StatusOK {
		t.Fatalf("readiness status = %d, want %d; body=%s", ready.Code, http.StatusOK, ready.Body.String())
	}
	sessions := httptest.NewRecorder()
	handler.ServeHTTP(sessions, httptest.NewRequest(http.MethodGet, "/v1/sessions", nil))
	if sessions.Code != http.StatusNotFound {
		t.Fatalf("Session API status = %d, want route to remain unavailable", sessions.Code)
	}
}

// hermeticBootstrapRoot returns a private (0700, symlink-free) fixture root
// whose every ancestor satisfies the production Session material trust rule,
// plus a stub ssh-keygen inside it (construction checks the file, it does not
// run it). The production check is not relaxed: when no candidate root has
// trustworthy ancestors, the test is skipped with the offending folder named.
func hermeticBootstrapRoot(t *testing.T) (string, string) {
	t.Helper()
	candidates := []func() (string, error){
		func() (string, error) { return filepath.EvalSymlinks(t.TempDir()) },
		func() (string, error) {
			dir, err := os.MkdirTemp("/tmp", "controller-bootstrap-")
			if err != nil {
				return "", err
			}
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			return filepath.EvalSymlinks(dir)
		},
	}
	var untrusted string
	for _, candidate := range candidates {
		root, err := candidate()
		if err != nil {
			continue
		}
		if err := os.Chmod(root, 0o700); err != nil {
			t.Fatalf("protect fixture root: %v", err)
		}
		if bad := untrustedAncestor(root); bad != "" {
			untrusted = bad
			continue
		}
		keygen := filepath.Join(root, "ssh-keygen")
		if err := os.WriteFile(keygen, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		return root, keygen
	}
	t.Skipf("fixture ancestor %s is a symlink, owned by another non-root user, or group/other-writable without the sticky bit; the production Session material trust check refuses it by design", untrusted)
	return "", ""
}

func untrustedAncestor(root string) string {
	uid := uint32(os.Geteuid())
	for dir := filepath.Dir(root); ; dir = filepath.Dir(dir) {
		info, err := os.Lstat(dir)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || (info.Mode().Perm()&0o022 != 0 && info.Mode()&os.ModeSticky == 0) {
			return dir
		}
		if owner, ok := fileOwner(info); !ok || (owner != 0 && owner != uid) {
			return dir
		}
		if filepath.Dir(dir) == dir {
			return ""
		}
	}
}

func TestNewSessionProxmoxRuntimeUsesSessionToken(t *testing.T) {
	const sessionToken = "PVEAPIToken=session-user!session-v1=session-secret"
	const workerToken = "PVEAPIToken=worker-user!worker-v1=worker-secret"
	var authorization string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorization = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":4000}`))
	}))
	t.Cleanup(server.Close)

	runtime, err := newSessionProxmoxRuntime(environmentConfig{
		Proxmox:             capacity.ProxmoxConfig{BaseURL: server.URL, Node: "pve-node", Token: workerToken},
		SessionProxmoxToken: sessionToken,
	})
	if err != nil {
		t.Fatalf("newSessionProxmoxRuntime() error = %v", err)
	}
	available, err := runtime.TargetAvailable(context.Background(), 4000)
	if err != nil {
		t.Fatalf("TargetAvailable() error = %v", err)
	}
	if !available {
		t.Fatal("TargetAvailable() = false, want available")
	}
	if authorization != sessionToken {
		t.Fatalf("Session Proxmox Authorization = %q, want independent Session token", authorization)
	}
}

func TestNewHandlerFromEnvironmentEnablesSessionOperatorOnlyWithRuntimeAndToken(t *testing.T) {
	proxmoxServer := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(proxmoxServer.Close)
	setControllerEnvironment(t)
	t.Setenv("PROXMOX_BASE_URL", proxmoxServer.URL)
	t.Setenv("KUBERNETES_BASE_URL", proxmoxServer.URL)
	t.Setenv("CODEX_SESSION_OPERATOR_TOKEN", "operator-token-0123456789abcdef-0123")
	if _, _, err := newTestHandlerFromEnvironment(t, filepath.Join(t.TempDir(), "controller.sqlite")); err == nil {
		t.Fatal("operator token without a Session runtime was accepted, want explicit configuration error")
	}

	t.Setenv("SESSION_RUNTIME_TEMPLATE_VMID", "3900")
	t.Setenv("SESSION_WORKSPACE_SIZE_GIB", "32")
	t.Setenv("SESSION_PROXMOX_TOKEN", "independent-session-proxmox-token")
	t.Setenv("CODEX_SESSION_OPERATOR_TOKEN", "short")
	if _, _, err := newTestHandlerFromEnvironment(t, filepath.Join(t.TempDir(), "controller.sqlite")); err == nil {
		t.Fatal("short operator token was accepted")
	}

	t.Setenv("CODEX_SESSION_OPERATOR_TOKEN", "operator-token-0123456789abcdef-0123")
	handler, closeStore, err := newTestHandlerFromEnvironment(t, filepath.Join(t.TempDir(), "controller.sqlite"))
	if err != nil {
		t.Fatalf("newTestHandlerFromEnvironment() with operator token: %v", err)
	}
	t.Cleanup(closeStore)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/internal/v1/session-runtimes/session-a/epoch-a", nil))
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated operator route status = %d, want 401", recorder.Code)
	}
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/sessions", nil))
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("browser Session API status = %d, want 404 (Task 7)", recorder.Code)
	}
}

func TestNewHandlerFromEnvironmentFailsWhenOperatorTokenSetButEnvironmentInvalid(t *testing.T) {
	t.Setenv("PROXMOX_BASE_URL", "")
	t.Setenv("CODEX_SESSION_OPERATOR_TOKEN", "operator-token-0123456789abcdef-0123")
	if _, _, err := newTestHandlerFromEnvironment(t, filepath.Join(t.TempDir(), "controller.sqlite")); err == nil {
		t.Fatal("operator token was silently ignored in degraded mode, want startup error")
	}
	t.Setenv("CODEX_SESSION_OPERATOR_TOKEN", "")
	handler, closeStore, err := newTestHandlerFromEnvironment(t, filepath.Join(t.TempDir(), "controller.sqlite"))
	if err != nil {
		t.Fatalf("degraded mode without operator token: %v", err)
	}
	t.Cleanup(closeStore)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/internal/v1/session-runtimes/session-a/epoch-a", nil))
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("operator route in degraded mode = %d, want 404", recorder.Code)
	}
}

func TestNewHandlerFromEnvironmentEnablesTaskRecoveryOperator(t *testing.T) {
	setControllerEnvironment(t)
	t.Setenv("CODEX_TASK_RECOVERY_OPERATOR_TOKEN", "task-recovery-operator-token-0123456789abcdef")
	handler, closeStore, err := newTestHandlerFromEnvironment(t, filepath.Join(t.TempDir(), "controller.sqlite"))
	if err != nil {
		t.Fatalf("newTestHandlerFromEnvironment() with recovery token: %v", err)
	}
	t.Cleanup(closeStore)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/tasks/task-1/attempts/attempt-1/reconcile", nil))
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated recovery route status = %d, want 401", recorder.Code)
	}
}

func TestNewHandlerFromEnvironmentRejectsBadTaskRecoveryToken(t *testing.T) {
	setControllerEnvironment(t)
	t.Setenv("CODEX_TASK_RECOVERY_OPERATOR_TOKEN", "short")
	if _, _, err := newTestHandlerFromEnvironment(t, filepath.Join(t.TempDir(), "controller.sqlite")); err == nil {
		t.Fatal("short recovery token was accepted")
	}
}

func TestNewHandlerFromEnvironmentRejectsSharedRecoveryToken(t *testing.T) {
	proxmoxServer := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(proxmoxServer.Close)
	setControllerEnvironment(t)
	t.Setenv("PROXMOX_BASE_URL", proxmoxServer.URL)
	t.Setenv("KUBERNETES_BASE_URL", proxmoxServer.URL)
	t.Setenv("SESSION_RUNTIME_TEMPLATE_VMID", "3900")
	t.Setenv("SESSION_WORKSPACE_SIZE_GIB", "32")
	t.Setenv("SESSION_PROXMOX_TOKEN", "independent-session-proxmox-token")
	t.Setenv("CODEX_SESSION_OPERATOR_TOKEN", "operator-token-0123456789abcdef-0123")
	t.Setenv("CODEX_TASK_RECOVERY_OPERATOR_TOKEN", "operator-token-0123456789abcdef-0123")
	if _, _, err := newTestHandlerFromEnvironment(t, filepath.Join(t.TempDir(), "controller.sqlite")); err == nil {
		t.Fatal("shared recovery/session token was accepted")
	}
}

func TestNewHandlerFromEnvironmentFailsWhenRecoveryTokenSetButEnvironmentInvalid(t *testing.T) {
	t.Setenv("PROXMOX_BASE_URL", "")
	t.Setenv("CODEX_TASK_RECOVERY_OPERATOR_TOKEN", "task-recovery-operator-token-0123456789abcdef")
	if _, _, err := newTestHandlerFromEnvironment(t, filepath.Join(t.TempDir(), "controller.sqlite")); err == nil {
		t.Fatal("recovery token was silently ignored in degraded mode, want startup error")
	}
}

func TestNewHandlerFromEnvironmentK3sPodModeServesReadyWithoutProxmox(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("controlled Controller assembly and owned-file checks require Linux")
	}
	k8sServer := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(k8sServer.Close)
	clearControllerEnvironment(t)
	setRequestAuthTestEnvironment(t)
	t.Setenv("CODEX_CAPACITY_MODE", "k3s-pod")
	t.Setenv("KUBERNETES_BASE_URL", k8sServer.URL)
	t.Setenv("KUBERNETES_NAMESPACE", "codex")
	t.Setenv("KUBERNETES_TOKEN", "kubernetes-token")
	t.Setenv("KUBERNETES_WORKER_IMAGE", "localhost/codex-worker:latest")
	t.Setenv("KUBERNETES_SERVICE_ACCOUNT", "codex-worker")
	t.Setenv("KUBERNETES_NODE_SELECTOR", "codex.homelab/role=worker")

	root, _ := hermeticBootstrapRoot(t)
	signer, err := workercontrol.NewSigner("key-1", []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	custodyDir := filepath.Join(root, "custody")
	if err := os.Mkdir(custodyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	objects, err := controllercustody.New(custodyDir, "/usr/bin/git", uint32(os.Geteuid()), controllercustody.Limits{QuotaBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	scratchDir := filepath.Join(root, "scratch")
	if err := os.Mkdir(scratchDir, 0o700); err != nil {
		t.Fatal(err)
	}
	resolver, err := repositorysource.New(repositorysource.SourcePolicy{
		GitBinary:             "/usr/bin/git",
		ResourceLimiterBinary: "/usr/bin/prlimit",
		ScratchRoot:           scratchDir,
		Repositories:          map[string]repositorysource.Source{"owner/repo": {Transport: "https", Location: "https://example.invalid/repo.git"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	assembly := controllerAssemblyOptions{
		prepare: func(_ string, cfg *environmentConfig) (*preparedExecution, error) {
			cfg.Kubernetes.WorkerControlRoot = "/var/lib/codex-worker/control"
			cfg.Kubernetes.WorkerPolicyPath = "/etc/codex-worker/policy.json"
			cfg.Kubernetes.WorkerPolicySecretName = "worker-policy"
			cfg.Kubernetes.WorkerPolicySecretKey = "policy.json"
			cfg.Kubernetes.WorkerResultAuthorName = "Test"
			cfg.Kubernetes.WorkerResultAuthorEmail = "test@users.noreply.github.com"
			return &preparedExecution{
				keyID:    "key-1",
				signer:   signer,
				objects:  objects,
				resolver: resolver,
			}, nil
		},
	}

	handler, closeStore, err := newHandlerFromEnvironmentWithLock(filepath.Join(t.TempDir(), "controller.sqlite"), func(string) error { return nil }, assembly)
	if err != nil {
		t.Fatalf("newHandlerFromEnvironmentWithLock() in k3s-pod mode error = %v", err)
	}
	t.Cleanup(closeStore)

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/ready", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("readiness status = %d, want %d; body=%s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
}
