package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WilliamLi0623/codex-homelab/internal/modelrouter"
	"github.com/WilliamLi0623/codex-homelab/internal/sessionruntime"
	"github.com/WilliamLi0623/codex-homelab/internal/store"
)

const (
	testTaskRecoveryToken = "task-recovery-operator-token-0123456789abcdef"
	testWrongScopeToken   = "wrong-scope-service-token-0123456789abcdef"
	testRecoveryConfirm   = "observed executor host_logs: attempt lost on worker restart"
	testRecoveryEvidence  = "evidence fixture pve-task-log-0042"
)

func newTaskRecoveryServer(t *testing.T, token string) (*Server, *store.Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "recovery.sqlite")
	database, err := store.Open(path)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	server := NewServerWithDispatcherCompletionAndRelease(database, nil, nil, &fakeReleaseReconciler{store: database})
	if token != "" {
		if err := server.EnableTaskRecoveryOperator(token); err != nil {
			t.Fatalf("EnableTaskRecoveryOperator() error = %v", err)
		}
	}
	return server, database, path
}

func recoveryRequest(t *testing.T, method, url, token string, body any) *http.Request {
	t.Helper()
	var reader *bytes.Reader
	if body == nil {
		reader = bytes.NewReader(nil)
	} else if raw, ok := body.(string); ok {
		reader = bytes.NewReader([]byte(raw))
	} else {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(encoded)
	}
	request := httptest.NewRequest(method, url, reader)
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	return request
}

func createTaskAndAttempt(t *testing.T, server *Server) (string, string) {
	t.Helper()
	taskID := createTestTask(t, server)
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/tasks/"+taskID+"/attempts", bytes.NewReader(nil)))
	if recorder.Code != http.StatusCreated {
		t.Fatalf("start attempt status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var body retryTaskResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode start attempt response: %v", err)
	}
	if body.Attempt.ID == "" {
		t.Fatalf("attempt id missing: %s", recorder.Body.String())
	}
	return taskID, body.Attempt.ID
}

// markAttemptUnknown moves a fixture attempt into UNKNOWN through test-only
// SQL, mirroring the store package's own fixture helpers. Fixture setup is
// not subject to the recovery contract; the HTTP behavior under test is.
func markAttemptUnknown(t *testing.T, dbPath, taskID, attemptID string) {
	t.Helper()
	fixture, err := sql.Open("sqlite", dbPath+"?_pragma=busy_timeout%3d5000")
	if err != nil {
		t.Fatal(err)
	}
	defer fixture.Close()
	if _, err := fixture.Exec(`UPDATE task_attempts SET state = 'UNKNOWN' WHERE task_id = ? AND id = ?`, taskID, attemptID); err != nil {
		t.Fatal(err)
	}
}

func confirmedReconcileBody(outcome string) map[string]string {
	return map[string]string{"outcome": outcome, "confirmation": testRecoveryConfirm, "evidence_ref": testRecoveryEvidence}
}

func TestTaskRecoveryUnconfiguredFailsClosed(t *testing.T) {
	server, database, dbPath := newTaskRecoveryServer(t, "")
	taskID, attemptID := createTaskAndAttempt(t, server)
	markAttemptUnknown(t, dbPath, taskID, attemptID)
	url := "/v1/tasks/" + taskID + "/attempts/" + attemptID + "/reconcile"
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, recoveryRequest(t, http.MethodPost, url, testTaskRecoveryToken, confirmedReconcileBody("EXECUTION_FAILED")))
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured recovery status = %d, body = %s; want 503 fail-closed", recorder.Code, recorder.Body.String())
	}
	attempt, err := database.GetAttempt(context.Background(), taskID, attemptID)
	if err != nil || string(attempt.State) != "UNKNOWN" {
		t.Fatalf("unconfigured recovery changed attempt = %+v, %v", attempt, err)
	}
	events, err := database.ListTaskEvents(context.Background(), taskID)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		if event.Type == "attempt.reconciled" {
			t.Fatalf("unconfigured recovery recorded audit event %+v", event)
		}
	}
}

func TestTaskRecoveryRejectsBadCredentials(t *testing.T) {
	server, database, dbPath := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID, attemptID := createTaskAndAttempt(t, server)
	markAttemptUnknown(t, dbPath, taskID, attemptID)
	url := "/v1/tasks/" + taskID + "/attempts/" + attemptID + "/reconcile"
	for name, header := range map[string]string{
		"missing":      "",
		"wrong":        "Bearer " + testWrongScopeToken,
		"truncated":    "Bearer " + testTaskRecoveryToken[:16],
		"wrong_scheme": "Token " + testTaskRecoveryToken,
	} {
		request := recoveryRequest(t, http.MethodPost, url, "", confirmedReconcileBody("EXECUTION_FAILED"))
		request.Header.Del("Authorization")
		if header != "" {
			request.Header.Set("Authorization", header)
		}
		recorder := httptest.NewRecorder()
		server.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusUnauthorized {
			t.Fatalf("%s credentials status = %d, body = %s; want 401", name, recorder.Code, recorder.Body.String())
		}
	}
	attempt, err := database.GetAttempt(context.Background(), taskID, attemptID)
	if err != nil || string(attempt.State) != "UNKNOWN" {
		t.Fatalf("rejected credentials changed attempt = %+v, %v", attempt, err)
	}
}

func TestTaskRecoveryRejectsMissingConfirmation(t *testing.T) {
	server, _, dbPath := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID, attemptID := createTaskAndAttempt(t, server)
	markAttemptUnknown(t, dbPath, taskID, attemptID)
	url := "/v1/tasks/" + taskID + "/attempts/" + attemptID + "/reconcile"
	for name, body := range map[string]any{
		"no_confirmation": map[string]string{"outcome": "EXECUTION_FAILED", "evidence_ref": testRecoveryEvidence},
		"no_evidence":     map[string]string{"outcome": "EXECUTION_FAILED", "confirmation": testRecoveryConfirm},
		"blank_both":      map[string]string{"outcome": "EXECUTION_FAILED", "confirmation": " ", "evidence_ref": " "},
		"malformed":       `{"outcome": "EXECUTION_FAILED", "confirmation": }`,
	} {
		recorder := httptest.NewRecorder()
		server.ServeHTTP(recorder, recoveryRequest(t, http.MethodPost, url, testTaskRecoveryToken, body))
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("%s status = %d, body = %s; want 400", name, recorder.Code, recorder.Body.String())
		}
	}
}

func TestTaskRecoverySettlesUnknownWithAudit(t *testing.T) {
	server, database, dbPath := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID, attemptID := createTaskAndAttempt(t, server)
	markAttemptUnknown(t, dbPath, taskID, attemptID)
	url := "/v1/tasks/" + taskID + "/attempts/" + attemptID + "/reconcile"
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, recoveryRequest(t, http.MethodPost, url, testTaskRecoveryToken, confirmedReconcileBody("EXECUTION_FAILED")))
	if recorder.Code != http.StatusOK {
		t.Fatalf("authorized settlement status = %d, body = %s; want 200", recorder.Code, recorder.Body.String())
	}
	attempt, err := database.GetAttempt(context.Background(), taskID, attemptID)
	if err != nil || string(attempt.State) != "EXECUTION_FAILED" {
		t.Fatalf("settled attempt = %+v, %v; want EXECUTION_FAILED", attempt, err)
	}
	events, err := database.ListTaskEvents(context.Background(), taskID)
	if err != nil || len(events) == 0 {
		t.Fatalf("events = %+v, %v; want audit trail", events, err)
	}
	audit := events[len(events)-1]
	if audit.Type != "attempt.reconciled" {
		t.Fatalf("last event = %q, want attempt.reconciled", audit.Type)
	}
	for _, want := range []string{"EXECUTION_FAILED", testRecoveryConfirm, testRecoveryEvidence} {
		if !strings.Contains(audit.Payload, want) {
			t.Fatalf("audit payload %q misses %q", audit.Payload, want)
		}
	}
	// A duplicate confirmed settlement has no second effect.
	before := len(events)
	again := httptest.NewRecorder()
	server.ServeHTTP(again, recoveryRequest(t, http.MethodPost, url, testTaskRecoveryToken, confirmedReconcileBody("EXECUTION_FAILED")))
	if again.Code != http.StatusConflict {
		t.Fatalf("duplicate settlement status = %d, body = %s; want 409", again.Code, again.Body.String())
	}
	after, err := database.ListTaskEvents(context.Background(), taskID)
	if err != nil || len(after) != before {
		t.Fatalf("duplicate settlement recorded audit: %d -> %d, %v", before, len(after), err)
	}
}

func TestTaskRecoveryRetryBlockedWhileUnknown(t *testing.T) {
	server, _, dbPath := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID, attemptID := createTaskAndAttempt(t, server)
	markAttemptUnknown(t, dbPath, taskID, attemptID)
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/tasks/"+taskID+"/retry", bytes.NewReader(nil)))
	if recorder.Code != http.StatusConflict {
		t.Fatalf("retry over UNKNOWN status = %d, body = %s; want 409", recorder.Code, recorder.Body.String())
	}
}

func createReleaseFixture(t *testing.T, database *store.Store, taskID string) {
	t.Helper()
	ctx := context.Background()
	if _, _, err := database.ClaimCapacity(ctx, store.CapacityClaimRequest{
		TaskID: taskID, AttemptID: "attempt-release", Generation: "gen-release", Priority: 1, VMID: 3010,
	}); err != nil {
		t.Fatalf("claim capacity: %v", err)
	}
	if _, _, err := database.EnsureReleaseProgress(ctx, store.ReleaseProgressRequest{TaskID: taskID, AttemptID: "attempt-release", VMID: 3010, Generation: "gen-release", KubeNode: "codex-3010"}); err != nil {
		t.Fatalf("ensure release progress: %v", err)
	}
	if err := database.UpdateReleaseProgress(ctx, taskID, "attempt-release", store.ReleaseStepCordon, store.ReleaseStateUnknown, "external outcome unknown"); err != nil {
		t.Fatalf("mark release unknown: %v", err)
	}
}

func confirmedReleaseBody() map[string]any {
	return map[string]any{"vmid": 3010, "generation": "gen-release", "kube_node": "codex-3010", "proof": "observed node and guest identity", "expected_step": "CORDON", "confirmation": testRecoveryConfirm, "evidence_ref": testRecoveryEvidence}
}

func TestTaskReleaseRecoveryFailsClosedUnconfigured(t *testing.T) {
	server, database, _ := newTaskRecoveryServer(t, "")
	taskID := createTestTask(t, server)
	createReleaseFixture(t, database, taskID)
	url := "/v1/tasks/" + taskID + "/attempts/attempt-release/release/reconcile"
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, recoveryRequest(t, http.MethodPost, url, testTaskRecoveryToken, confirmedReleaseBody()))
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured release recovery status = %d, body = %s; want 503", recorder.Code, recorder.Body.String())
	}
	progress, err := database.GetReleaseProgress(context.Background(), taskID, "attempt-release")
	if err != nil || progress.State != store.ReleaseStateUnknown {
		t.Fatalf("unconfigured recovery changed progress = %+v, %v", progress, err)
	}
}

func TestTaskReleaseRecoveryRejectsBadCredentials(t *testing.T) {
	server, _, _ := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID := createTestTask(t, server)
	url := "/v1/tasks/" + taskID + "/attempts/attempt-release/release/reconcile"
	for name, header := range map[string]string{
		"missing": "", "wrong": "Bearer " + testWrongScopeToken,
	} {
		request := recoveryRequest(t, http.MethodPost, url, "", confirmedReleaseBody())
		request.Header.Del("Authorization")
		if header != "" {
			request.Header.Set("Authorization", header)
		}
		recorder := httptest.NewRecorder()
		server.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusUnauthorized {
			t.Fatalf("%s credentials status = %d, body = %s; want 401", name, recorder.Code, recorder.Body.String())
		}
	}
}

func TestTaskReleaseRecoveryRejectsMissingConfirmation(t *testing.T) {
	server, database, _ := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID := createTestTask(t, server)
	createReleaseFixture(t, database, taskID)
	url := "/v1/tasks/" + taskID + "/attempts/attempt-release/release/reconcile"
	bodies := []map[string]any{
		{"vmid": 3010, "generation": "gen-release", "kube_node": "codex-3010", "proof": "observed", "expected_step": "CORDON", "evidence_ref": testRecoveryEvidence},
		{"vmid": 3010, "generation": "gen-release", "kube_node": "codex-3010", "proof": "observed", "expected_step": "CORDON", "confirmation": " "},
		{"vmid": 3010, "generation": "gen-release", "kube_node": "codex-3010", "proof": "observed", "expected_step": "NOPE", "confirmation": "c", "evidence_ref": "e"},
	}
	for index, body := range bodies {
		recorder := httptest.NewRecorder()
		server.ServeHTTP(recorder, recoveryRequest(t, http.MethodPost, url, testTaskRecoveryToken, body))
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("body %d status = %d, body = %s; want 400", index, recorder.Code, recorder.Body.String())
		}
	}
}

func TestTaskReleaseRecoverySettlesWithAudit(t *testing.T) {
	server, database, _ := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID := createTestTask(t, server)
	createReleaseFixture(t, database, taskID)
	url := "/v1/tasks/" + taskID + "/attempts/attempt-release/release/reconcile"
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, recoveryRequest(t, http.MethodPost, url, testTaskRecoveryToken, confirmedReleaseBody()))
	if recorder.Code != http.StatusOK {
		t.Fatalf("authorized release settlement status = %d, body = %s; want 200", recorder.Code, recorder.Body.String())
	}
	progress, err := database.GetReleaseProgress(context.Background(), taskID, "attempt-release")
	if err != nil || progress.State != store.ReleaseStatePending || progress.Step != store.ReleaseStepCordon {
		t.Fatalf("release progress = %+v, %v; want PENDING at CORDON, sequence preserved", progress, err)
	}
	for _, want := range []string{"observed node and guest identity", "task-recovery-operator", testRecoveryConfirm, testRecoveryEvidence} {
		if !strings.Contains(progress.ErrorSummary, want) {
			t.Fatalf("release audit %q misses %q", progress.ErrorSummary, want)
		}
	}
	// A duplicate confirmed settlement has no second effect.
	again := httptest.NewRecorder()
	server.ServeHTTP(again, recoveryRequest(t, http.MethodPost, url, testTaskRecoveryToken, confirmedReleaseBody()))
	if again.Code != http.StatusConflict {
		t.Fatalf("duplicate release settlement status = %d, body = %s; want 409", again.Code, again.Body.String())
	}
	progress, err = database.GetReleaseProgress(context.Background(), taskID, "attempt-release")
	if err != nil || progress.State != store.ReleaseStatePending || progress.Step != store.ReleaseStepCordon {
		t.Fatalf("duplicate changed progress = %+v, %v", progress, err)
	}
}

func TestTaskReleaseRecoveryRejectsStaleStep(t *testing.T) {
	server, database, _ := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID := createTestTask(t, server)
	createReleaseFixture(t, database, taskID)
	url := "/v1/tasks/" + taskID + "/attempts/attempt-release/release/reconcile"
	stale := confirmedReleaseBody()
	stale["expected_step"] = "STOP"
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, recoveryRequest(t, http.MethodPost, url, testTaskRecoveryToken, stale))
	if recorder.Code != http.StatusConflict {
		t.Fatalf("stale step status = %d, body = %s; want 409", recorder.Code, recorder.Body.String())
	}
	progress, err := database.GetReleaseProgress(context.Background(), taskID, "attempt-release")
	if err != nil || progress.State != store.ReleaseStateUnknown || progress.Step != store.ReleaseStepCordon {
		t.Fatalf("stale confirmation changed progress = %+v, %v", progress, err)
	}
}

func TestTaskRecoveryOperatorEnableValidation(t *testing.T) {
	server, _, _ := newTaskRecoveryServer(t, "")
	if err := server.EnableTaskRecoveryOperator("short"); err == nil {
		t.Fatal("short recovery token accepted")
	}
	if err := server.EnableTaskRecoveryOperator("  padded-token-0123456789abcdef  "); err == nil {
		t.Fatal("padded recovery token accepted")
	}
	if err := server.EnableTaskRecoveryOperator(testTaskRecoveryToken); err != nil {
		t.Fatalf("enable recovery operator: %v", err)
	}
	if err := server.EnableTaskRecoveryOperator(testWrongScopeToken); err == nil {
		t.Fatal("second recovery operator enable accepted")
	}
}

func TestOperatorTokenScopesStaySeparatedBothOrders(t *testing.T) {
	newScopedServer := func(t *testing.T) *Server {
		t.Helper()
		database, err := store.Open(filepath.Join(t.TempDir(), "scoped.sqlite"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = database.Close() })
		runtime := &operatorFakeRuntime{}
		manager, err := sessionruntime.NewManager(database, runtime, sessionruntime.Config{TemplateVMID: 3900, SystemStorage: "local", WorkspaceStorage: "pool", WorkspaceSizeGiB: 32})
		if err != nil {
			t.Fatal(err)
		}
		return NewServerWithRoutingStateAndRoutesAndSessionRuntime(database, nil, nil, nil, nil, testRoutingToken, modelrouter.RouteConfig{}, false, manager)
	}
	// Task recovery first, Session operator second with the same value.
	first := newScopedServer(t)
	if err := first.EnableTaskRecoveryOperator(testTaskRecoveryToken); err != nil {
		t.Fatal(err)
	}
	if err := first.EnableSessionRuntimeOperator(testTaskRecoveryToken); err == nil {
		t.Fatal("Session operator accepted the task recovery token")
	}
	// Session operator first, task recovery second with the same value.
	second := newScopedServer(t)
	if err := second.EnableSessionRuntimeOperator(testSessionOperatorToken); err != nil {
		t.Fatal(err)
	}
	if err := second.EnableTaskRecoveryOperator(testSessionOperatorToken); err == nil {
		t.Fatal("task recovery accepted the Session operator token")
	}
	// Routing-state token is rejected by task recovery enablement.
	third := newScopedServer(t)
	if err := third.EnableTaskRecoveryOperator(testRoutingToken); err == nil {
		t.Fatal("task recovery accepted the routing-state token")
	}
}

func TestTaskRecoveryRestartPersistsSettlement(t *testing.T) {
	server, database, dbPath := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID, attemptID := createTaskAndAttempt(t, server)
	markAttemptUnknown(t, dbPath, taskID, attemptID)
	url := "/v1/tasks/" + taskID + "/attempts/" + attemptID + "/reconcile"
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, recoveryRequest(t, http.MethodPost, url, testTaskRecoveryToken, confirmedReconcileBody("PROVIDER_FAILED")))
	if recorder.Code != http.StatusOK {
		t.Fatalf("settlement status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	restarted := NewServerWithDispatcherCompletionAndRelease(reopened, nil, nil, &fakeReleaseReconciler{store: reopened})
	if err := restarted.EnableTaskRecoveryOperator(testTaskRecoveryToken); err != nil {
		t.Fatal(err)
	}
	attempt, err := reopened.GetAttempt(context.Background(), taskID, attemptID)
	if err != nil || string(attempt.State) != "PROVIDER_FAILED" {
		t.Fatalf("restarted readback = %+v, %v; want PROVIDER_FAILED", attempt, err)
	}
	events, err := reopened.ListTaskEvents(context.Background(), taskID)
	if err != nil || len(events) == 0 || events[len(events)-1].Type != "attempt.reconciled" {
		t.Fatalf("restarted audit = %+v, %v", events, err)
	}
}

func TestTaskRecoveryCancelledRequestNeverReportsSuccess(t *testing.T) {
	server, database, dbPath := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID, attemptID := createTaskAndAttempt(t, server)
	markAttemptUnknown(t, dbPath, taskID, attemptID)
	url := "/v1/tasks/" + taskID + "/attempts/" + attemptID + "/reconcile"
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	request := recoveryRequest(t, http.MethodPost, url, testTaskRecoveryToken, confirmedReconcileBody("EXECUTION_FAILED")).WithContext(ctx)
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, request)
	if recorder.Code == http.StatusOK {
		t.Fatalf("cancelled request reported success: %s", recorder.Body.String())
	}
	attempt, err := database.GetAttempt(context.Background(), taskID, attemptID)
	if err != nil || string(attempt.State) != "UNKNOWN" {
		t.Fatalf("cancelled request changed attempt = %+v, %v", attempt, err)
	}
}

func TestTaskRecoveryRejectsNormalServiceCredentials(t *testing.T) {
	path := filepath.Join(t.TempDir(), "recovery.sqlite")
	database, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	server := NewServerWithRoutingStateToken(database, nil, nil, nil, nil, testRoutingToken)
	if err := server.EnableTaskRecoveryOperator(testTaskRecoveryToken); err != nil {
		t.Fatal(err)
	}
	taskID, attemptID := createTaskAndAttempt(t, server)
	markAttemptUnknown(t, path, taskID, attemptID)
	url := "/v1/tasks/" + taskID + "/attempts/" + attemptID + "/reconcile"
	// The routing-state service credential authorizes quota state, never recovery.
	other := recoveryRequest(t, http.MethodPost, url, "", confirmedReconcileBody("EXECUTION_FAILED"))
	other.Header.Set("Authorization", "Bearer "+testRoutingToken)
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, other)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("service credential status = %d, body = %s; want 401", recorder.Code, recorder.Body.String())
	}
	attempt, err := database.GetAttempt(context.Background(), taskID, attemptID)
	if err != nil || string(attempt.State) != "UNKNOWN" {
		t.Fatalf("service credential changed attempt = %+v, %v", attempt, err)
	}
}
