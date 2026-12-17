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

	"github.com/WilliamLi0623/agent-homelab/internal/modelrouter"
	"github.com/WilliamLi0623/agent-homelab/internal/sessionruntime"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	// A client that lost the first response reads back the prior settlement
	// instead of settling again.
	lost, err := database.GetAttempt(context.Background(), taskID, attemptID)
	if err != nil || string(lost.State) != "EXECUTION_FAILED" {
		t.Fatalf("lost-response readback = %+v, %v", lost, err)
	}
	readback := httptest.NewRecorder()
	server.ServeHTTP(readback, recoveryRequest(t, http.MethodGet, "/v1/tasks/"+taskID+"/attempts/"+attemptID+"/recovery", testTaskRecoveryToken, nil))
	if readback.Code != http.StatusOK {
		t.Fatalf("post-duplicate readback status = %d", readback.Code)
	}
	var observed map[string]any
	if err := json.Unmarshal(readback.Body.Bytes(), &observed); err != nil {
		t.Fatal(err)
	}
	if observed["attempt_state"] != "EXECUTION_FAILED" {
		t.Fatalf("post-duplicate readback = %v", observed)
	}
}

func TestTaskRecoveryRetryBlockedWhileUnknown(t *testing.T) {
	t.Parallel()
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
	createReleaseFixtureAtStep(t, database, taskID, attemptID, store.ReleaseStepCordon)
}

func createReleaseFixtureAtStep(t *testing.T, database *store.Store, taskID, attemptID, step string) {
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
	if err := database.UpdateReleaseProgress(ctx, taskID, attemptID, step, store.ReleaseStateUnknown, "external outcome unknown"); err != nil {
		t.Fatalf("mark release unknown: %v", err)
	}
}

func releaseBodyFor(t *testing.T, database *store.Store, taskID, attemptID, nonce string, mutate func(map[string]any)) map[string]any {
	t.Helper()
	progress, err := database.GetReleaseProgress(context.Background(), taskID, attemptID)
	if err != nil {
		t.Fatal(err)
	}
	body := map[string]any{"vmid": 3010, "generation": "gen-release", "kube_node": "codex-3010", "proof": "observed node and guest identity", "expected_step": progress.Step, "resolution": "effect_absent", "nonce": nonce, "expected_updated_at": progress.UpdatedAt, "confirmation": testRecoveryConfirm, "evidence_ref": testRecoveryEvidence}
	if mutate != nil {
		mutate(body)
	}
	return body
}

func confirmedReleaseBody() map[string]any {
	return map[string]any{"vmid": 3010, "generation": "gen-release", "kube_node": "codex-3010", "proof": "observed node and guest identity", "expected_step": "CORDON", "resolution": "effect_absent", "nonce": "api-nonce-1", "confirmation": testRecoveryConfirm, "evidence_ref": testRecoveryEvidence}
}

func TestTaskReleaseRecoveryFailsClosedUnconfigured(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	server, database, _ := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID := createTestTask(t, server)
	createReleaseFixture(t, database, taskID)
	url := "/v1/tasks/" + taskID + "/attempts/attempt-release/release/reconcile"
	marker, err := database.GetReleaseProgress(context.Background(), taskID, "attempt-release")
	if err != nil {
		t.Fatal(err)
	}
	bodies := []map[string]any{
		{"vmid": 3010, "generation": "gen-release", "kube_node": "codex-3010", "proof": "observed", "expected_step": "CORDON", "resolution": "effect_absent", "nonce": "api-nonce-2", "expected_updated_at": marker.UpdatedAt, "evidence_ref": testRecoveryEvidence},
		{"vmid": 3010, "generation": "gen-release", "kube_node": "codex-3010", "proof": "observed", "expected_step": "CORDON", "resolution": "effect_absent", "nonce": "api-nonce-3", "expected_updated_at": marker.UpdatedAt, "confirmation": " "},
		{"vmid": 3010, "generation": "gen-release", "kube_node": "codex-3010", "proof": "observed", "expected_step": "NOPE", "resolution": "effect_absent", "nonce": "api-nonce-4", "expected_updated_at": marker.UpdatedAt, "confirmation": "c", "evidence_ref": "e"},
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
	t.Parallel()
	server, database, _ := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID, attemptID := createKeyedTaskAndAttempt(t, server, "request-release-1")
	createReleaseFixtureFor(t, database, taskID, attemptID)
	url := "/v1/tasks/" + taskID + "/attempts/" + attemptID + "/release/reconcile"
	settleBody := releaseBodyFor(t, database, taskID, attemptID, "api-nonce-observed-1", func(b map[string]any) { b["resolution"] = "effect_observed" })
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, recoveryRequest(t, http.MethodPost, url, testTaskRecoveryToken, settleBody))
	if recorder.Code != http.StatusOK {
		t.Fatalf("authorized release settlement status = %d, body = %s; want 200", recorder.Code, recorder.Body.String())
	}
	progress, err := database.GetReleaseProgress(context.Background(), taskID, attemptID)
	if err != nil || progress.State != store.ReleaseStateCompleted || progress.Step != store.ReleaseStepCordon {
		t.Fatalf("release progress = %+v, %v; want COMPLETED at CORDON without replay", progress, err)
	}
	for _, want := range []string{"observed node and guest identity", "task-recovery-operator", testRecoveryConfirm, testRecoveryEvidence, "effect_observed"} {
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
	}
	// A duplicate confirmed settlement has no second effect.
	again := httptest.NewRecorder()
	server.ServeHTTP(again, recoveryRequest(t, http.MethodPost, url, testTaskRecoveryToken, settleBody))
	if again.Code != http.StatusConflict {
		t.Fatalf("duplicate release settlement status = %d, body = %s; want 409", again.Code, again.Body.String())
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
	if release["step"] != "CORDON" || release["state"] != "COMPLETED" {
		t.Fatalf("release readback = %v", observed)
	}
}

func TestTaskReleaseRecoveryRefusesAbsentEffect(t *testing.T) {
	t.Parallel()
	server, database, _ := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID, attemptID := createKeyedTaskAndAttempt(t, server, "request-release-absent")
	createReleaseFixtureFor(t, database, taskID, attemptID)
	url := "/v1/tasks/" + taskID + "/attempts/" + attemptID + "/release/reconcile"
	absent := releaseBodyFor(t, database, taskID, attemptID, "api-nonce-absent-1", nil)
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, recoveryRequest(t, http.MethodPost, url, testTaskRecoveryToken, absent))
	if recorder.Code != http.StatusConflict {
		t.Fatalf("absent effect status = %d, body = %s; want 409 with UNKNOWN retained", recorder.Code, recorder.Body.String())
	}
	progress, err := database.GetReleaseProgress(context.Background(), taskID, attemptID)
	if err != nil || progress.State != store.ReleaseStateUnknown {
		t.Fatalf("refused absent effect changed progress = %+v, %v", progress, err)
	}
}

func TestTaskReleaseRecoveryRejectsAmbiguousResolution(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	server, database, _ := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID := createTestTask(t, server)
	createReleaseFixture(t, database, taskID)
	attemptID := "attempt-release"
	url := "/v1/tasks/" + taskID + "/attempts/attempt-release/release/reconcile"
	stale := releaseBodyFor(t, database, taskID, attemptID, "api-nonce-stale-1", func(b map[string]any) { b["expected_step"] = "STOP" })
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
	t.Parallel()
	server, database, _ := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID, attemptID := createKeyedTaskAndAttempt(t, server, "request-release-nonce")
	createReleaseFixtureAtStep(t, database, taskID, attemptID, store.ReleaseStepVerifyIdentity)
	url := "/v1/tasks/" + taskID + "/attempts/" + attemptID + "/release/reconcile"
	verifyBody := func(nonce string) map[string]any {
		return releaseBodyFor(t, database, taskID, attemptID, nonce, func(b map[string]any) {
			b["expected_step"] = "VERIFY_IDENTITY"
			b["proof"] = "identity check unreadable"
			b["confirmation"] = "re-running identity check"
			b["evidence_ref"] = "evidence-1"
		})
	}
	settle := httptest.NewRecorder()
	server.ServeHTTP(settle, recoveryRequest(t, http.MethodPost, url, testTaskRecoveryToken, verifyBody("api-nonce-verify-1")))
	if settle.Code != http.StatusOK {
		t.Fatalf("first settlement status = %d, body = %s", settle.Code, settle.Body.String())
	}
	// The check becomes UNKNOWN again for a new ambiguous issuance.
	if err := database.UpdateReleaseProgress(context.Background(), taskID, attemptID, store.ReleaseStepVerifyIdentity, store.ReleaseStateUnknown, "ambiguous again"); err != nil {
		t.Fatalf("reopen step: %v", err)
	}
	replay := httptest.NewRecorder()
	server.ServeHTTP(replay, recoveryRequest(t, http.MethodPost, url, testTaskRecoveryToken, verifyBody("api-nonce-verify-1")))
	if replay.Code != http.StatusConflict {
		t.Fatalf("consumed nonce status = %d, body = %s; want 409", replay.Code, replay.Body.String())
	}
	again := httptest.NewRecorder()
	server.ServeHTTP(again, recoveryRequest(t, http.MethodPost, url, testTaskRecoveryToken, verifyBody("api-nonce-verify-2")))
	if again.Code != http.StatusOK {
		t.Fatalf("fresh nonce status = %d, body = %s; want 200", again.Code, again.Body.String())
	}
}

func TestTaskRecoveryObservationReadback(t *testing.T) {
	t.Parallel()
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

func TestTaskRecoveryAuditIsBoundToAttempt(t *testing.T) {
	t.Parallel()
	server, database, dbPath := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID, attempt1 := createKeyedTaskAndAttempt(t, server, "request-bind-1")
	markAttemptUnknown(t, dbPath, taskID, attempt1)
	settle1 := httptest.NewRecorder()
	server.ServeHTTP(settle1, recoveryRequest(t, http.MethodPost, "/v1/tasks/"+taskID+"/attempts/"+attempt1+"/reconcile", testTaskRecoveryToken, echoedReconcileBody(taskID, attempt1, "EXECUTION_FAILED")))
	if settle1.Code != http.StatusOK {
		t.Fatalf("settle attempt 1 status = %d", settle1.Code)
	}
	// Cancelling the task then retrying opens a second attempt.
	cancel := httptest.NewRecorder()
	server.ServeHTTP(cancel, httptest.NewRequest(http.MethodPost, "/v1/tasks/"+taskID+"/cancel", nil))
	if cancel.Code != http.StatusOK {
		t.Fatalf("cancel status = %d", cancel.Code)
	}
	retry := httptest.NewRecorder()
	server.ServeHTTP(retry, httptest.NewRequest(http.MethodPost, "/v1/tasks/"+taskID+"/retry", nil))
	if retry.Code != http.StatusCreated {
		t.Fatalf("retry status = %d, body = %s", retry.Code, retry.Body.String())
	}
	var retried struct {
		Attempt struct {
			ID string `json:"id"`
		} `json:"attempt"`
	}
	if err := json.Unmarshal(retry.Body.Bytes(), &retried); err != nil || retried.Attempt.ID == "" || retried.Attempt.ID == attempt1 {
		t.Fatalf("retry response = %s", retry.Body.String())
	}
	attempt2 := retried.Attempt.ID
	markAttemptUnknown(t, dbPath, taskID, attempt2)
	// The unreconciled newer attempt carries no audit.
	read2 := httptest.NewRecorder()
	server.ServeHTTP(read2, recoveryRequest(t, http.MethodGet, "/v1/tasks/"+taskID+"/attempts/"+attempt2+"/recovery", testTaskRecoveryToken, nil))
	if read2.Code != http.StatusOK {
		t.Fatalf("readback attempt 2 status = %d", read2.Code)
	}
	var observed2 map[string]any
	if err := json.Unmarshal(read2.Body.Bytes(), &observed2); err != nil {
		t.Fatal(err)
	}
	if observed2["attempt_state"] != "UNKNOWN" {
		t.Fatalf("attempt 2 observation = %v", observed2)
	}
	if _, hasAudit := observed2["attempt_audit"]; hasAudit {
		t.Fatalf("unreconciled attempt 2 shows audit: %v", observed2)
	}
	// Settle the second attempt differently; each readback shows its own.
	settle2 := httptest.NewRecorder()
	server.ServeHTTP(settle2, recoveryRequest(t, http.MethodPost, "/v1/tasks/"+taskID+"/attempts/"+attempt2+"/reconcile", testTaskRecoveryToken, echoedReconcileBody(taskID, attempt2, "COMPLETED")))
	if settle2.Code != http.StatusOK {
		t.Fatalf("settle attempt 2 status = %d", settle2.Code)
	}
	for attempt, want := range map[string]string{attempt1: "EXECUTION_FAILED", attempt2: "COMPLETED"} {
		read := httptest.NewRecorder()
		server.ServeHTTP(read, recoveryRequest(t, http.MethodGet, "/v1/tasks/"+taskID+"/attempts/"+attempt+"/recovery", testTaskRecoveryToken, nil))
		if read.Code != http.StatusOK {
			t.Fatalf("readback %s status = %d", attempt, read.Code)
		}
		var observed map[string]any
		if err := json.Unmarshal(read.Body.Bytes(), &observed); err != nil {
			t.Fatal(err)
		}
		if observed["attempt_state"] != want {
			t.Fatalf("attempt %s observation = %v, want %s", attempt, observed, want)
		}
		audit, _ := observed["attempt_audit"].(map[string]any)
		if audit["outcome"] != want {
			t.Fatalf("attempt %s audit = %v, want outcome %s", attempt, audit, want)
		}
	}
	_ = database
}

func TestTaskRecoveryObservationOmitsOnlyAbsentRows(t *testing.T) {
	t.Parallel()
	server, _, dbPath := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID, attemptID := createTaskAndAttempt(t, server)
	_ = dbPath
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, recoveryRequest(t, http.MethodGet, "/v1/tasks/"+taskID+"/attempts/"+attemptID+"/recovery", testTaskRecoveryToken, nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("absence control status = %d", recorder.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["claim"] != nil || body["release"] != nil {
		t.Fatalf("unexpected optional rows: %v", body)
	}
	if body["attempt_state"] != "CREATED" && body["attempt_state"] != "STARTING" {
		t.Fatalf("attempt state = %v", body["attempt_state"])
	}
}

func TestTaskRecoveryObservationRejectsUnreadableRows(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"malformed_progress", "malformed_claim", "release_read_failure", "claim_read_failure"} {
		t.Run(scenario, func(t *testing.T) {
			server, database, dbPath := newTaskRecoveryServer(t, testTaskRecoveryToken)
			taskID, attemptID := createTaskAndAttempt(t, server)
			createReleaseFixtureFor(t, database, taskID, attemptID)
			raw, err := sql.Open("sqlite", dbPath)
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			query := map[string]string{
				"malformed_progress":   `UPDATE release_progress SET updated_at='' WHERE task_id=? AND attempt_id=?`,
				"malformed_claim":      `UPDATE capacity_nodes SET generation='' WHERE task_id=? AND attempt_id=?`,
				"release_read_failure": `ALTER TABLE release_progress RENAME TO inaccessible_release_progress`,
				"claim_read_failure":   `ALTER TABLE capacity_nodes RENAME TO inaccessible_capacity_nodes`,
			}[scenario]
			if strings.HasPrefix(scenario, "malformed") {
				if _, err := raw.Exec(query, taskID, attemptID); err != nil {
					t.Fatal(err)
				}
			} else if _, err := raw.Exec(query); err != nil {
				t.Fatal(err)
			}
			before, err := database.ListTaskEvents(context.Background(), taskID)
			if err != nil {
				t.Fatal(err)
			}
			recorder := httptest.NewRecorder()
			server.ServeHTTP(recorder, recoveryRequest(t, http.MethodGet, "/v1/tasks/"+taskID+"/attempts/"+attemptID+"/recovery", testTaskRecoveryToken, nil))
			after, err := database.ListTaskEvents(context.Background(), taskID)
			if err != nil {
				t.Fatal(err)
			}
			if len(after) != len(before) {
				t.Fatal("observation changed durable event count")
			}
			if recorder.Code < 400 {
				t.Fatalf("unreadable row hidden as success: %d %s", recorder.Code, recorder.Body.String())
			}
			if strings.Contains(recorder.Body.String(), "SQL") || strings.Contains(recorder.Body.String(), "inaccessible_") {
				t.Fatalf("internal DB details leaked: %s", recorder.Body.String())
			}
		})
	}
}

func TestTaskRecoveryObservationExposesProgressTuple(t *testing.T) {
	t.Parallel()
	server, database, dbPath := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID, attemptID := createTaskAndAttempt(t, server)
	createReleaseFixtureFor(t, database, taskID, attemptID)
	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(`UPDATE release_progress SET kube_node='pve-node-observed', generation='progress-generation-observed' WHERE task_id=? AND attempt_id=?`, taskID, attemptID); err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, recoveryRequest(t, http.MethodGet, "/v1/tasks/"+taskID+"/attempts/"+attemptID+"/recovery", testTaskRecoveryToken, nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("observation status = %d", recorder.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	release, ok := body["release"].(map[string]any)
	if !ok {
		t.Fatalf("missing release view: %v", body)
	}
	for key, want := range map[string]any{"vmid": float64(3010), "generation": "progress-generation-observed", "kube_node": "pve-node-observed"} {
		if release[key] != want {
			t.Fatalf("progress %s = %v, want %v", key, release[key], want)
		}
	}
	claim, _ := body["claim"].(map[string]any)
	if claim["generation"] != "gen-release" {
		t.Fatalf("claim replaced by progress: %v", body)
	}
}

func TestTaskReleaseReceiptSurvivesProgressionAndRestart(t *testing.T) {
	t.Parallel()
	for _, withClaimRemoval := range []bool{false, true} {
		name := "checkpoint"
		if withClaimRemoval {
			name = "done_without_claim"
		}
		t.Run(name, func(t *testing.T) {
			server, database, dbPath := newTaskRecoveryServer(t, testTaskRecoveryToken)
			taskID, attemptID := createTaskAndAttempt(t, server)
			createReleaseFixtureFor(t, database, taskID, attemptID)
			body := releaseBodyFor(t, database, taskID, attemptID, "receipt-nonce-"+name, func(b map[string]any) { b["resolution"] = "effect_observed" })
			settle := httptest.NewRecorder()
			server.ServeHTTP(settle, recoveryRequest(t, http.MethodPost, "/v1/tasks/"+taskID+"/attempts/"+attemptID+"/release/reconcile", testTaskRecoveryToken, body))
			if settle.Code != http.StatusOK {
				t.Fatalf("settlement status = %d", settle.Code)
			}
			step := store.ReleaseStepDrain
			if withClaimRemoval {
				step = store.ReleaseStepDone
			}
			if err := database.UpdateReleaseProgress(context.Background(), taskID, attemptID, step, store.ReleaseStateCompleted, ""); err != nil {
				t.Fatal(err)
			}
			if withClaimRemoval {
				if err := database.DeleteCapacityClaimIfState(context.Background(), taskID, attemptID, 3010, store.CapacityClaimed); err != nil {
					t.Fatal(err)
				}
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
			read := httptest.NewRecorder()
			restarted.ServeHTTP(read, recoveryRequest(t, http.MethodGet, "/v1/tasks/"+taskID+"/attempts/"+attemptID+"/recovery", testTaskRecoveryToken, nil))
			if read.Code != http.StatusOK {
				t.Fatalf("post-restart readback status = %d", read.Code)
			}
			for _, want := range []string{"receipt-nonce-" + name, testRecoveryConfirm, testRecoveryEvidence} {
				if !strings.Contains(read.Body.String(), want) {
					t.Fatalf("durable receipt field %q lost: %s", want, read.Body.String())
				}
			}
		})
	}
}

func TestTaskRecoveryObservationMissingAttempt(t *testing.T) {
	t.Parallel()
	server, _, _ := newTaskRecoveryServer(t, testTaskRecoveryToken)
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, recoveryRequest(t, http.MethodGet, "/v1/tasks/nope/attempts/nope/recovery", testTaskRecoveryToken, nil))
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("missing observation status = %d; want 404", recorder.Code)
	}
}

func TestTaskReleaseRecoveryConsumedNonceSurvivesRestart(t *testing.T) {
	t.Parallel()
	server, database, dbPath := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID, attemptID := createKeyedTaskAndAttempt(t, server, "request-release-restart")
	createReleaseFixtureFor(t, database, taskID, attemptID)
	url := "/v1/tasks/" + taskID + "/attempts/" + attemptID + "/release/reconcile"
	body := releaseBodyFor(t, database, taskID, attemptID, "api-nonce-restart-1", func(b map[string]any) { b["resolution"] = "effect_observed" })
	first := httptest.NewRecorder()
	server.ServeHTTP(first, recoveryRequest(t, http.MethodPost, url, testTaskRecoveryToken, body))
	if first.Code != http.StatusOK {
		t.Fatalf("settlement status = %d", first.Code)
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
	replay := httptest.NewRecorder()
	restarted.ServeHTTP(replay, recoveryRequest(t, http.MethodPost, url, testTaskRecoveryToken, body))
	if replay.Code != http.StatusConflict {
		t.Fatalf("replayed nonce after restart status = %d; want 409", replay.Code)
	}
	progress, err := reopened.GetReleaseProgress(context.Background(), taskID, attemptID)
	if err != nil || progress.State != store.ReleaseStateCompleted {
		t.Fatalf("restarted progress = %+v, %v", progress, err)
	}
}

func TestTaskReleaseReceiptIsolatedByAttempt(t *testing.T) {
	t.Parallel()
	server, database, dbPath := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID, attempt1 := createKeyedTaskAndAttempt(t, server, "request-iso-1")
	createReleaseFixtureFor(t, database, taskID, attempt1)
	body := releaseBodyFor(t, database, taskID, attempt1, "api-nonce-iso-1", func(b map[string]any) { b["resolution"] = "effect_observed" })
	settle := httptest.NewRecorder()
	server.ServeHTTP(settle, recoveryRequest(t, http.MethodPost, "/v1/tasks/"+taskID+"/attempts/"+attempt1+"/release/reconcile", testTaskRecoveryToken, body))
	if settle.Code != http.StatusOK {
		t.Fatalf("settlement status = %d", settle.Code)
	}
	// Settle the first attempt terminally so cancel+retry opens a second one.
	markAttemptUnknown(t, dbPath, taskID, attempt1)
	settleAttempt := httptest.NewRecorder()
	server.ServeHTTP(settleAttempt, recoveryRequest(t, http.MethodPost, "/v1/tasks/"+taskID+"/attempts/"+attempt1+"/reconcile", testTaskRecoveryToken, echoedReconcileBody(taskID, attempt1, "EXECUTION_FAILED")))
	if settleAttempt.Code != http.StatusOK {
		t.Fatalf("settle attempt 1 status = %d", settleAttempt.Code)
	}
	// A second attempt on the same task shows no receipt.
	cancel := httptest.NewRecorder()
	server.ServeHTTP(cancel, httptest.NewRequest(http.MethodPost, "/v1/tasks/"+taskID+"/cancel", nil))
	if cancel.Code != http.StatusOK {
		t.Fatalf("cancel status = %d", cancel.Code)
	}
	retry := httptest.NewRecorder()
	server.ServeHTTP(retry, httptest.NewRequest(http.MethodPost, "/v1/tasks/"+taskID+"/retry", nil))
	if retry.Code != http.StatusCreated {
		t.Fatalf("retry status = %d", retry.Code)
	}
	var retried struct {
		Attempt struct {
			ID string `json:"id"`
		} `json:"attempt"`
	}
	if err := json.Unmarshal(retry.Body.Bytes(), &retried); err != nil || retried.Attempt.ID == "" {
		t.Fatalf("retry response = %s", retry.Body.String())
	}
	read := httptest.NewRecorder()
	server.ServeHTTP(read, recoveryRequest(t, http.MethodGet, "/v1/tasks/"+taskID+"/attempts/"+retried.Attempt.ID+"/recovery", testTaskRecoveryToken, nil))
	if read.Code != http.StatusOK {
		t.Fatalf("readback status = %d", read.Code)
	}
	var observed map[string]any
	if err := json.Unmarshal(read.Body.Bytes(), &observed); err != nil {
		t.Fatal(err)
	}
	if release, ok := observed["release"].(map[string]any); ok {
		if _, hasReceipt := release["receipt"]; hasReceipt {
			t.Fatalf("attempt 2 shows attempt 1 receipt: %v", observed)
		}
	}
}

func TestTaskReleaseReceiptFailsClosedWhenAuditMalformed(t *testing.T) {
	t.Parallel()
	server, database, dbPath := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID, attemptID := createKeyedTaskAndAttempt(t, server, "request-malformed-1")
	createReleaseFixtureFor(t, database, taskID, attemptID)
	body := releaseBodyFor(t, database, taskID, attemptID, "api-nonce-malformed-1", func(b map[string]any) { b["resolution"] = "effect_observed" })
	settle := httptest.NewRecorder()
	server.ServeHTTP(settle, recoveryRequest(t, http.MethodPost, "/v1/tasks/"+taskID+"/attempts/"+attemptID+"/release/reconcile", testTaskRecoveryToken, body))
	if settle.Code != http.StatusOK {
		t.Fatalf("settlement status = %d", settle.Code)
	}
	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	dropReleaseRecoveryGuards(t, raw)
	if _, err := raw.Exec(`UPDATE task_events SET payload_json='not-json{{{' WHERE event_type='release.reconciled' AND task_id=? AND attempt_id=?`, taskID, attemptID); err != nil {
		t.Fatal(err)
	}
	read := httptest.NewRecorder()
	server.ServeHTTP(read, recoveryRequest(t, http.MethodGet, "/v1/tasks/"+taskID+"/attempts/"+attemptID+"/recovery", testTaskRecoveryToken, nil))
	if read.Code != http.StatusInternalServerError {
		t.Fatalf("malformed audit readback status = %d; want loud failure, not a forged receipt", read.Code)
	}
	if strings.Contains(read.Body.String(), "json:") || strings.Contains(read.Body.String(), "SQL") || strings.Contains(read.Body.String(), "not-json") {
		t.Fatalf("internal details leaked: %s", read.Body.String())
	}
	// The durable row itself is untouched by the failed read.
	progress, err := database.GetReleaseProgress(context.Background(), taskID, attemptID)
	if err != nil || progress.State != store.ReleaseStateCompleted {
		t.Fatalf("failed read changed progress = %+v, %v", progress, err)
	}
}

func TestTaskReleaseReceiptPreservesOccurrenceAndEvent(t *testing.T) {
	t.Parallel()
	server, database, dbPath := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID, attemptID := createKeyedTaskAndAttempt(t, server, "request-receipt-1")
	createReleaseFixtureFor(t, database, taskID, attemptID)
	observe := httptest.NewRecorder()
	server.ServeHTTP(observe, recoveryRequest(t, http.MethodGet, "/v1/tasks/"+taskID+"/attempts/"+attemptID+"/recovery", testTaskRecoveryToken, nil))
	if observe.Code != http.StatusOK {
		t.Fatalf("observation status = %d", observe.Code)
	}
	var seen map[string]any
	if err := json.Unmarshal(observe.Body.Bytes(), &seen); err != nil {
		t.Fatal(err)
	}
	release, _ := seen["release"].(map[string]any)
	marker, _ := release["updated_at"].(string)
	if marker == "" {
		t.Fatalf("observation lacks progress marker: %v", seen)
	}
	body := map[string]any{"vmid": 3010, "generation": "gen-release", "kube_node": "codex-3010", "proof": "observed", "expected_step": "CORDON", "resolution": "effect_observed", "nonce": "api-nonce-receipt-1", "expected_updated_at": marker, "confirmation": "observed", "evidence_ref": "evidence-1"}
	settle := httptest.NewRecorder()
	server.ServeHTTP(settle, recoveryRequest(t, http.MethodPost, "/v1/tasks/"+taskID+"/attempts/"+attemptID+"/release/reconcile", testTaskRecoveryToken, body))
	if settle.Code != http.StatusOK {
		t.Fatalf("settlement status = %d, body = %s", settle.Code, settle.Body.String())
	}
	// Progress past the settlement, remove the claim, restart.
	if err := database.UpdateReleaseProgress(context.Background(), taskID, attemptID, store.ReleaseStepDone, store.ReleaseStateCompleted, ""); err != nil {
		t.Fatal(err)
	}
	if err := database.DeleteCapacityClaimIfState(context.Background(), taskID, attemptID, 3010, store.CapacityClaimed); err != nil {
		t.Fatal(err)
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
	read := httptest.NewRecorder()
	restarted.ServeHTTP(read, recoveryRequest(t, http.MethodGet, "/v1/tasks/"+taskID+"/attempts/"+attemptID+"/recovery", testTaskRecoveryToken, nil))
	if read.Code != http.StatusOK {
		t.Fatalf("post-restart readback status = %d", read.Code)
	}
	var observed map[string]any
	if err := json.Unmarshal(read.Body.Bytes(), &observed); err != nil {
		t.Fatal(err)
	}
	receipt, _ := observed["release"].(map[string]any)["receipt"].(map[string]any)
	if receipt == nil {
		t.Fatalf("durable receipt lost: %v", observed)
	}
	for key, want := range map[string]string{"expected_updated_at": marker, "nonce": "api-nonce-receipt-1", "evidence_ref": "evidence-1"} {
		if receipt[key] != want {
			t.Fatalf("receipt %s = %v, want %s; full=%v", key, receipt[key], want, observed)
		}
	}
	if receipt["event_id"] == "" || receipt["created_at"] == "" {
		t.Fatalf("receipt lacks event identity/time: %v", observed)
	}
}

// Each receipt type is corrupted on its own fixture so the reader under test
// is the one that fails: a shared fixture would let the attempt reader reject
// first and never exercise the release reader's checks.
func TestTaskRecoveryMalformedSemanticReceiptFailsClosed(t *testing.T) {
	t.Parallel()
	t.Run("attempt_receipt_only", func(t *testing.T) {
		server, _, dbPath := newTaskRecoveryServer(t, testTaskRecoveryToken)
		taskID, attemptID := createKeyedTaskAndAttempt(t, server, "request-semantic-attempt")
		markAttemptUnknown(t, dbPath, taskID, attemptID)
		settle := httptest.NewRecorder()
		server.ServeHTTP(settle, recoveryRequest(t, http.MethodPost, "/v1/tasks/"+taskID+"/attempts/"+attemptID+"/reconcile", testTaskRecoveryToken, echoedReconcileBody(taskID, attemptID, "EXECUTION_FAILED")))
		if settle.Code != http.StatusOK {
			t.Fatalf("settlement status = %d", settle.Code)
		}
		raw := openRawFixture(t, dbPath)
		corruptEventPayload(t, raw, "attempt.reconciled", map[string]any{"outcome": nil, "operator": nil, "confirmation": nil, "evidence_ref": nil})
		before := durableSnapshot(t, raw)
		assertSanitizedFailure(t, authedObserveRecoveryHTTP(t, server, taskID, attemptID), attemptAuditFailure)
		if durableSnapshot(t, raw) != before {
			t.Fatal("failed read changed durable state")
		}
	})
	t.Run("release_receipt_only", func(t *testing.T) {
		server, database, dbPath := newTaskRecoveryServer(t, testTaskRecoveryToken)
		taskID, attemptID := createKeyedTaskAndAttempt(t, server, "request-semantic-release")
		createReleaseFixtureFor(t, database, taskID, attemptID)
		body := releaseBodyFor(t, database, taskID, attemptID, "api-nonce-semantic-1", func(b map[string]any) { b["resolution"] = "effect_observed" })
		settle := httptest.NewRecorder()
		server.ServeHTTP(settle, recoveryRequest(t, http.MethodPost, "/v1/tasks/"+taskID+"/attempts/"+attemptID+"/release/reconcile", testTaskRecoveryToken, body))
		if settle.Code != http.StatusOK {
			t.Fatalf("settlement status = %d", settle.Code)
		}
		raw := openCorruptibleRawFixture(t, dbPath)
		corruptEventPayload(t, raw, "release.reconciled", map[string]any{"operator": nil, "confirmation": nil, "evidence_ref": nil, "proof": nil, "nonce": nil})
		before := durableSnapshot(t, raw)
		assertSanitizedFailure(t, authedObserveRecoveryHTTP(t, server, taskID, attemptID), releaseAuditFailure)
		if durableSnapshot(t, raw) != before {
			t.Fatal("failed read changed durable state")
		}
	})
}

func TestTaskRecoveryOperatorEnableValidation(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
