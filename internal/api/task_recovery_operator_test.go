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
	return createKeyedTaskAndAttempt(t, server, "request-1")
}

func createKeyedTaskAndAttempt(t *testing.T, server *Server, idempotencyKey string) (string, string) {
	t.Helper()
	payload := []byte(`{"repository":"owner/repository","base_ref":"main","objective":"Fix the failing tests","idempotency_key":"` + idempotencyKey + `"}`)
	created := httptest.NewRecorder()
	server.ServeHTTP(created, httptest.NewRequest(http.MethodPost, "/v1/tasks", bytes.NewReader(payload)))
	if created.Code != http.StatusCreated {
		t.Fatalf("create status = %d, body = %s", created.Code, created.Body.String())
	}
	var taskBody struct {
		Task struct {
			ID string `json:"id"`
		} `json:"task"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &taskBody); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	taskID := taskBody.Task.ID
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

func echoedReconcileBody(taskID, attemptID, outcome string) map[string]string {
	return map[string]string{
		"outcome": outcome, "confirmation": testRecoveryConfirm, "evidence_ref": testRecoveryEvidence,
		"expected_task_id": taskID, "expected_attempt_id": attemptID, "expected_outcome": outcome,
	}
}

func TestTaskRecoveryUnconfiguredFailsClosed(t *testing.T) {
	server, database, dbPath := newTaskRecoveryServer(t, "")
	taskID, attemptID := createTaskAndAttempt(t, server)
	markAttemptUnknown(t, dbPath, taskID, attemptID)
	url := "/v1/tasks/" + taskID + "/attempts/" + attemptID + "/reconcile"
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, recoveryRequest(t, http.MethodPost, url, testTaskRecoveryToken, echoedReconcileBody(taskID, attemptID, "EXECUTION_FAILED")))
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

func TestTaskRecoveryRejectsMismatchedEcho(t *testing.T) {
	server, database, dbPath := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID, attemptID := createTaskAndAttempt(t, server)
	markAttemptUnknown(t, dbPath, taskID, attemptID)
	otherTask, _ := createKeyedTaskAndAttempt(t, server, "request-2")
	url := "/v1/tasks/" + taskID + "/attempts/" + attemptID + "/reconcile"
	base := echoedReconcileBody(taskID, attemptID, "EXECUTION_FAILED")
	mutate := func(key, value string) map[string]string {
		out := map[string]string{}
		for k, v := range base {
			out[k] = v
		}
		out[key] = value
		return out
	}
	cases := map[string]map[string]string{
		"wrong_task":         mutate("expected_task_id", otherTask),
		"wrong_attempt":      mutate("expected_attempt_id", "attempt-other"),
		"conflicting_result": mutate("expected_outcome", "COMPLETED"),
		"missing_echo":       {"outcome": "EXECUTION_FAILED", "confirmation": testRecoveryConfirm, "evidence_ref": testRecoveryEvidence},
	}
	for name, body := range cases {
		recorder := httptest.NewRecorder()
		server.ServeHTTP(recorder, recoveryRequest(t, http.MethodPost, url, testTaskRecoveryToken, body))
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("%s status = %d, body = %s; want 400", name, recorder.Code, recorder.Body.String())
		}
	}
	attempt, err := database.GetAttempt(context.Background(), taskID, attemptID)
	if err != nil || string(attempt.State) != "UNKNOWN" {
		t.Fatalf("mismatched echo changed attempt = %+v, %v", attempt, err)
	}
	// A fully echoed confirmation settles.
	settled := httptest.NewRecorder()
	server.ServeHTTP(settled, recoveryRequest(t, http.MethodPost, url, testTaskRecoveryToken, echoedReconcileBody(taskID, attemptID, "EXECUTION_FAILED")))
	if settled.Code != http.StatusOK {
		t.Fatalf("echoed settlement status = %d, body = %s; want 200", settled.Code, settled.Body.String())
	}
}

func TestTaskRecoverySettlesUnknownWithAudit(t *testing.T) {
	server, database, dbPath := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID, attemptID := createTaskAndAttempt(t, server)
	markAttemptUnknown(t, dbPath, taskID, attemptID)
	url := "/v1/tasks/" + taskID + "/attempts/" + attemptID + "/reconcile"
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, recoveryRequest(t, http.MethodPost, url, testTaskRecoveryToken, echoedReconcileBody(taskID, attemptID, "EXECUTION_FAILED")))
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
	server.ServeHTTP(again, recoveryRequest(t, http.MethodPost, url, testTaskRecoveryToken, echoedReconcileBody(taskID, attemptID, "EXECUTION_FAILED")))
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
	createReleaseFixtureFor(t, database, taskID, "attempt-release")
}

func createReleaseFixtureFor(t *testing.T, database *store.Store, taskID, attemptID string) {
	t.Helper()
	ctx := context.Background()
	if _, _, err := database.ClaimCapacity(ctx, store.CapacityClaimRequest{
		TaskID: taskID, AttemptID: attemptID, Generation: "gen-release", Priority: 1, VMID: 3010,
	}); err != nil {
		t.Fatalf("claim capacity: %v", err)
	}
	if _, _, err := database.EnsureReleaseProgress(ctx, store.ReleaseProgressRequest{TaskID: taskID, AttemptID: attemptID, VMID: 3010, Generation: "gen-release", KubeNode: "codex-3010"}); err != nil {
		t.Fatalf("ensure release progress: %v", err)
	}
	if err := database.UpdateReleaseProgress(ctx, taskID, attemptID, store.ReleaseStepCordon, store.ReleaseStateUnknown, "external outcome unknown"); err != nil {
		t.Fatalf("mark release unknown: %v", err)
	}
}

func confirmedReleaseBody() map[string]any {
	return map[string]any{"vmid": 3010, "generation": "gen-release", "kube_node": "codex-3010", "proof": "observed node and guest identity", "expected_step": "CORDON", "resolution": "effect_absent", "nonce": "api-nonce-1", "confirmation": testRecoveryConfirm, "evidence_ref": testRecoveryEvidence}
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
		{"vmid": 3010, "generation": "gen-release", "kube_node": "codex-3010", "proof": "observed", "expected_step": "CORDON", "resolution": "effect_absent", "nonce": "api-nonce-2", "evidence_ref": testRecoveryEvidence},
		{"vmid": 3010, "generation": "gen-release", "kube_node": "codex-3010", "proof": "observed", "expected_step": "CORDON", "resolution": "effect_absent", "nonce": "api-nonce-3", "confirmation": " "},
		{"vmid": 3010, "generation": "gen-release", "kube_node": "codex-3010", "proof": "observed", "expected_step": "NOPE", "resolution": "effect_absent", "nonce": "api-nonce-4", "confirmation": "c", "evidence_ref": "e"},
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
	taskID, attemptID := createKeyedTaskAndAttempt(t, server, "request-release-1")
	createReleaseFixtureFor(t, database, taskID, attemptID)
	url := "/v1/tasks/" + taskID + "/attempts/" + attemptID + "/release/reconcile"
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, recoveryRequest(t, http.MethodPost, url, testTaskRecoveryToken, confirmedReleaseBody()))
	if recorder.Code != http.StatusOK {
		t.Fatalf("authorized release settlement status = %d, body = %s; want 200", recorder.Code, recorder.Body.String())
	}
	progress, err := database.GetReleaseProgress(context.Background(), taskID, attemptID)
	if err != nil || progress.State != store.ReleaseStatePending || progress.Step != store.ReleaseStepCordon {
		t.Fatalf("release progress = %+v, %v; want PENDING at CORDON, sequence preserved", progress, err)
	}
	for _, want := range []string{"observed node and guest identity", "task-recovery-operator", testRecoveryConfirm, testRecoveryEvidence} {
		if !strings.Contains(progress.ErrorSummary, want) {
			t.Fatalf("release audit %q misses %q", progress.ErrorSummary, want)
		}
	}
	events, err := database.ListTaskEvents(context.Background(), taskID)
	if err != nil || len(events) == 0 {
		t.Fatalf("release events = %+v, %v", events, err)
	}
	if last := events[len(events)-1]; last.Type != "release.reconciled" {
		t.Fatalf("last event = %q, want release.reconciled", last.Type)
	} else {
		for _, want := range []string{"CORDON", "effect_absent", "observed node and guest identity"} {
			if !strings.Contains(last.Payload, want) {
				t.Fatalf("release event audit %q misses %q", last.Payload, want)
			}
		}
	}
	// A duplicate confirmed settlement has no second effect.
	again := httptest.NewRecorder()
	server.ServeHTTP(again, recoveryRequest(t, http.MethodPost, url, testTaskRecoveryToken, confirmedReleaseBody()))
	if again.Code != http.StatusConflict {
		t.Fatalf("duplicate release settlement status = %d, body = %s; want 409", again.Code, again.Body.String())
	}
	progress, err = database.GetReleaseProgress(context.Background(), taskID, attemptID)
	if err != nil || progress.State != store.ReleaseStatePending || progress.Step != store.ReleaseStepCordon {
		t.Fatalf("duplicate changed progress = %+v, %v", progress, err)
	}
	read := httptest.NewRecorder()
	server.ServeHTTP(read, recoveryRequest(t, http.MethodGet, "/v1/tasks/"+taskID+"/attempts/"+attemptID+"/recovery", testTaskRecoveryToken, nil))
	if read.Code != http.StatusOK {
		t.Fatalf("release readback status = %d", read.Code)
	}
	var observed map[string]any
	if err := json.Unmarshal(read.Body.Bytes(), &observed); err != nil {
		t.Fatal(err)
	}
	release, _ := observed["release"].(map[string]any)
	if release["step"] != "CORDON" || release["state"] != "PENDING" {
		t.Fatalf("release readback = %v", observed)
	}
	if summary, _ := release["summary"].(string); !strings.Contains(summary, "effect_absent") {
		t.Fatalf("release readback summary misses resolution: %v", observed)
	}
}

func TestTaskReleaseRecoveryRejectsAmbiguousResolution(t *testing.T) {
	server, database, _ := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID := createTestTask(t, server)
	createReleaseFixture(t, database, taskID)
	url := "/v1/tasks/" + taskID + "/attempts/attempt-release/release/reconcile"
	for name, resolution := range map[string]string{"blank": "", "unknown": "maybe"} {
		body := confirmedReleaseBody()
		body["resolution"] = resolution
		recorder := httptest.NewRecorder()
		server.ServeHTTP(recorder, recoveryRequest(t, http.MethodPost, url, testTaskRecoveryToken, body))
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("%s resolution status = %d, body = %s; want 400", name, recorder.Code, recorder.Body.String())
		}
	}
	progress, err := database.GetReleaseProgress(context.Background(), taskID, "attempt-release")
	if err != nil || progress.State != store.ReleaseStateUnknown {
		t.Fatalf("refused resolution changed progress = %+v, %v", progress, err)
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

func TestTaskReleaseRecoveryConsumesNonceOnce(t *testing.T) {
	server, database, _ := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID, attemptID := createKeyedTaskAndAttempt(t, server, "request-release-1")
	createReleaseFixtureFor(t, database, taskID, attemptID)
	url := "/v1/tasks/" + taskID + "/attempts/" + attemptID + "/release/reconcile"
	settle := httptest.NewRecorder()
	server.ServeHTTP(settle, recoveryRequest(t, http.MethodPost, url, testTaskRecoveryToken, confirmedReleaseBody()))
	if settle.Code != http.StatusOK {
		t.Fatalf("first settlement status = %d, body = %s", settle.Code, settle.Body.String())
	}
	// The step becomes UNKNOWN again for a new ambiguous issuance.
	if err := database.UpdateReleaseProgress(context.Background(), taskID, attemptID, store.ReleaseStepCordon, store.ReleaseStateUnknown, "ambiguous again"); err != nil {
		t.Fatalf("reopen step: %v", err)
	}
	replay := httptest.NewRecorder()
	server.ServeHTTP(replay, recoveryRequest(t, http.MethodPost, url, testTaskRecoveryToken, confirmedReleaseBody()))
	if replay.Code != http.StatusConflict {
		t.Fatalf("consumed nonce status = %d, body = %s; want 409", replay.Code, replay.Body.String())
	}
	fresh := confirmedReleaseBody()
	fresh["nonce"] = "api-nonce-fresh-2"
	lgain := httptest.NewRecorder()
	server.ServeHTTP(lgain, recoveryRequest(t, http.MethodPost, url, testTaskRecoveryToken, fresh))
	if lgain.Code != http.StatusOK {
		t.Fatalf("fresh nonce status = %d, body = %s; want 200", lgain.Code, lgain.Body.String())
	}
}

func TestTaskRecoveryObservationReadback(t *testing.T) {
	server, database, dbPath := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID, attemptID := createTaskAndAttempt(t, server)
	markAttemptUnknown(t, dbPath, taskID, attemptID)
	settleURL := "/v1/tasks/" + taskID + "/attempts/" + attemptID + "/reconcile"
	readURL := "/v1/tasks/" + taskID + "/attempts/" + attemptID + "/recovery"
	// Unauthenticated observation is refused.
	anon := httptest.NewRecorder()
	server.ServeHTTP(anon, httptest.NewRequest(http.MethodGet, readURL, nil))
	if anon.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous readback status = %d; want 401", anon.Code)
	}
	// Before settlement: attempt observable, no audit yet.
	before := httptest.NewRecorder()
	server.ServeHTTP(before, recoveryRequest(t, http.MethodGet, readURL, testTaskRecoveryToken, nil))
	if before.Code != http.StatusOK {
		t.Fatalf("pre-settlement readback status = %d, body = %s", before.Code, before.Body.String())
	}
	var pre map[string]any
	if err := json.Unmarshal(before.Body.Bytes(), &pre); err != nil {
		t.Fatal(err)
	}
	if pre["attempt_state"] != "UNKNOWN" {
		t.Fatalf("pre-settlement observation = %v", pre)
	}
	if _, hasAudit := pre["attempt_audit"]; hasAudit {
		t.Fatalf("pre-settlement observation carries audit: %v", pre)
	}
	// Settle, then read back state and audit over HTTP.
	sent := httptest.NewRecorder()
	server.ServeHTTP(sent, recoveryRequest(t, http.MethodPost, settleURL, testTaskRecoveryToken, echoedReconcileBody(taskID, attemptID, "EXECUTION_FAILED")))
	if sent.Code != http.StatusOK {
		t.Fatalf("settlement status = %d", sent.Code)
	}
	after := httptest.NewRecorder()
	server.ServeHTTP(after, recoveryRequest(t, http.MethodGet, readURL, testTaskRecoveryToken, nil))
	if after.Code != http.StatusOK {
		t.Fatalf("post-settlement readback status = %d", after.Code)
	}
	var post map[string]any
	if err := json.Unmarshal(after.Body.Bytes(), &post); err != nil {
		t.Fatal(err)
	}
	if post["attempt_state"] != "EXECUTION_FAILED" {
		t.Fatalf("post-settlement observation = %v", post)
	}
	audit, _ := post["attempt_audit"].(map[string]any)
	for key, want := range map[string]string{"outcome": "EXECUTION_FAILED", "confirmation": testRecoveryConfirm, "evidence_ref": testRecoveryEvidence} {
		if audit[key] != want {
			t.Fatalf("audit %v misses %s=%s", audit, key, want)
		}
	}
	_ = database
}

func TestTaskRecoveryObservationMissingAttempt(t *testing.T) {
	server, _, _ := newTaskRecoveryServer(t, testTaskRecoveryToken)
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, recoveryRequest(t, http.MethodGet, "/v1/tasks/nope/attempts/nope/recovery", testTaskRecoveryToken, nil))
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("missing observation status = %d; want 404", recorder.Code)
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
	server.ServeHTTP(recorder, recoveryRequest(t, http.MethodPost, url, testTaskRecoveryToken, echoedReconcileBody(taskID, attemptID, "PROVIDER_FAILED")))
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
	request := recoveryRequest(t, http.MethodPost, url, testTaskRecoveryToken, echoedReconcileBody(taskID, attemptID, "EXECUTION_FAILED")).WithContext(ctx)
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
