package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
)

func TestIntakePausedEnvironmentValues(t *testing.T) {
	for value, want := range map[string]bool{"": false, "0": false, "false": false, "1": true, "true": true} {
		t.Setenv(intakePausedEnvironment, value)
		got, err := intakePausedFromEnvironment()
		if err != nil || got != want {
			t.Errorf("%q = %v %v, want %v", value, got, err, want)
		}
	}
	for _, value := range []string{"yes", "TRUE", "True", "2", " 1", "1 ", "on", "paused", "false\n"} {
		t.Setenv(intakePausedEnvironment, value)
		if _, err := intakePausedFromEnvironment(); err == nil {
			t.Errorf("%q accepted", value)
		}
	}
}

func TestInvalidIntakePauseRefusesStartupBeforeSQLite(t *testing.T) {
	setControllerEnvironment(t)
	setRequestAuthTestEnvironment(t)
	t.Setenv(intakePausedEnvironment, "yes")
	path := filepath.Join(t.TempDir(), "controller.sqlite")
	acquired := false
	_, closeStore, err := newHandlerFromEnvironmentWithLock(path, func(string) error { acquired = true; return nil }, legacyControllerTestAssembly())
	if closeStore != nil {
		closeStore()
	}
	if err == nil || !strings.Contains(err.Error(), intakePausedEnvironment) || acquired {
		t.Fatalf("invalid pause value: err=%v acquired=%v", err, acquired)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("SQLite created before refusing the pause value")
	}
}

// writerPrincipal installs a principal that may submit tasks, so a refusal
// can only come from the intake pause, not from authorization. extraScopes
// widens it for tests of later steps.
func writerPrincipal(t *testing.T, extraScopes ...string) string {
	t.Helper()
	setRequestAuthTestEnvironment(t)
	token := strings.Repeat("intake-writer-", 4)
	hash := sha256.Sum256([]byte(token))
	body, _ := json.Marshal([]any{map[string]any{"name": "intake-writer", "token_sha256": hex.EncodeToString(hash[:]), "scopes": append([]string{"read", "task-write"}, extraScopes...)}})
	path := filepath.Join(privateTempDir(t), "writer-principals.json")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_CONTROLLER_PRINCIPALS_FILE", path)
	return token
}

func submitTask(handler http.Handler, token string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/v1/tasks", strings.NewReader(`{"repository":"owner/repository","base_ref":"main","objective":"work","idempotency_key":"intake-env-1"}`))
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	return w
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &logs
}

func TestIntakePauseAppliedToEveryEnvironmentHandler(t *testing.T) {
	for _, complete := range []bool{false, true} {
		for _, paused := range []bool{false, true} {
			t.Run(map[bool]string{false: "incomplete", true: "complete"}[complete]+map[bool]string{false: "-open", true: "-paused"}[paused], func(t *testing.T) {
				setControllerEnvironment(t)
				token := writerPrincipal(t)
				if !complete {
					t.Setenv("KUBERNETES_BASE_URL", "")
				}
				t.Setenv(intakePausedEnvironment, map[bool]string{false: "0", true: "1"}[paused])
				logs := captureLog(t)
				handler, closeStore, err := newHandlerFromEnvironmentWithLock(filepath.Join(t.TempDir(), "controller.sqlite"), func(string) error { return nil }, legacyControllerTestAssembly())
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(closeStore)
				w := submitTask(handler, token)
				if paused && (w.Code != http.StatusServiceUnavailable || w.Body.String() != "{\"error\":\"intake_paused\"}\n") {
					t.Fatalf("paused submission = %d %s", w.Code, w.Body.String())
				}
				if !paused && w.Code != http.StatusCreated {
					t.Fatalf("open submission = %d %s", w.Code, w.Body.String())
				}
				health := httptest.NewRecorder()
				handler.ServeHTTP(health, httptest.NewRequest(http.MethodGet, "/v1/health", nil))
				want := map[bool]string{false: `"intake":"open"`, true: `"intake":"paused"`}[paused]
				if health.Code != http.StatusOK || !strings.Contains(health.Body.String(), want) {
					t.Fatalf("health = %d %s", health.Code, health.Body.String())
				}
				lines := strings.Count(logs.String(), "controller intake ")
				if lines != 1 || strings.Contains(logs.String(), "controller intake PAUSED") != paused {
					t.Fatalf("startup intake log lines=%d:\n%s", lines, logs.String())
				}
			})
		}
	}
}

func TestIntakePauseReachesControlledWorkerCoordinator(t *testing.T) {
	for _, paused := range []bool{false, true} {
		setControllerEnvironment(t)
		token := writerPrincipal(t)
		t.Setenv(intakePausedEnvironment, map[bool]string{false: "", true: "true"}[paused])
		path, _ := executionFixture(t)
		var coordinator *k3s.WorkerCoordinator
		options := controllerAssemblyOptions{
			prepare: func(db string, cfg *environmentConfig) (*preparedExecution, error) {
				return loadPreparedExecution(path, db, cfg, uint32(os.Geteuid()))
			},
			observeCoordinator: func(c *k3s.WorkerCoordinator) { coordinator = c },
		}
		handler, closeStore, err := newHandlerFromEnvironmentWithLock(filepath.Join(t.TempDir(), "controlled.sqlite"), func(string) error { return nil }, options)
		if err != nil {
			t.Fatal(err)
		}
		if coordinator == nil || coordinator.IntakePaused() != paused {
			closeStore()
			t.Fatalf("paused=%v: coordinator=%v", paused, coordinator)
		}
		w := submitTask(handler, token)
		closeStore()
		if paused != (w.Code == http.StatusServiceUnavailable) {
			t.Fatalf("paused=%v submission = %d %s", paused, w.Code, w.Body.String())
		}
	}
}

// TestIntakePausedEnvironmentKeepsLegacySettlementRoutes: with
// CODEX_CONTROLLER_INTAKE_PAUSED=1 the Controller built from the environment
// still serves every legacy UNKNOWN settlement/closure route to the task
// recovery operator (each answer comes from the route's handler, not the
// intake refusal), while a task submission is refused.
func TestIntakePausedEnvironmentKeepsLegacySettlementRoutes(t *testing.T) {
	setControllerEnvironment(t)
	writer := writerPrincipal(t)
	const recovery = "task-recovery-operator-token-0123456789abcdef"
	t.Setenv("CODEX_TASK_RECOVERY_OPERATOR_TOKEN", recovery)
	t.Setenv(intakePausedEnvironment, "1")
	handler, closeStore, err := newHandlerFromEnvironmentWithLock(filepath.Join(t.TempDir(), "controller.sqlite"), func(string) error { return nil }, legacyControllerTestAssembly())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeStore)
	if w := submitTask(handler, writer); w.Code != http.StatusServiceUnavailable || w.Body.String() != "{\"error\":\"intake_paused\"}\n" {
		t.Fatalf("paused submission = %d %s", w.Code, w.Body.String())
	}
	missingRow := `{"kind":"LEGACY_EXECUTION","expected":{"kind":"LEGACY_EXECUTION","row_id":"execution-missing","task_id":"task-missing","attempt_id":"attempt-missing","task_state":"PLANNED","attempt_state":"CREATED","state":"UNKNOWN"},"outcome":"execution_failed_observed","nonce":"settle-env-paused-0001","confirmation":"c","evidence_ref":"sha256:00","dry_run":true}`
	missingTask := `{"expected":{"task_id":"task-missing","repository_id":"r","base_ref":"main","objective":"o","execution_class":"","state":"PLANNED","created_at":"2026-12-01T00:00:00Z","attempts":[]},"nonce":"close-env-paused-0001","confirmation":"c","evidence_ref":"settlement:x","dry_run":true}`
	for _, c := range []struct {
		method, path, body string
		code               int
		contains           string
	}{
		{http.MethodGet, "/v1/recovery/legacy-unknown", "", http.StatusOK, `"rows":[]`},
		{http.MethodGet, "/v1/recovery/legacy-unknown/tasks", "", http.StatusOK, `"tasks"`},
		{http.MethodPost, "/v1/recovery/legacy-unknown/settlements", missingRow, http.StatusNotFound, `"refusal":"not_found"`},
		{http.MethodPost, "/v1/recovery/legacy-unknown/closures", missingTask, http.StatusNotFound, `"refusal":"not_found"`},
		{http.MethodGet, "/v1/recovery/legacy-unknown/settlements/settle-env-paused-0001", "", http.StatusNotFound, "nonce not consumed"},
	} {
		r := httptest.NewRequest(c.method, c.path, strings.NewReader(c.body))
		r.Header.Set("Authorization", "Bearer "+recovery)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != c.code || !strings.Contains(w.Body.String(), c.contains) || strings.Contains(w.Body.String(), "intake_paused") {
			t.Fatalf("%s %s while paused = %d %s, want %d containing %s", c.method, c.path, w.Code, w.Body.String(), c.code, c.contains)
		}
	}
}
