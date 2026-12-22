package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/agent-homelab/internal/modelrouter"
	"github.com/WilliamLi0623/agent-homelab/internal/orchestrator"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
	"github.com/WilliamLi0623/agent-homelab/internal/workflowcontract"
)

type fakePhaseDispatcher struct {
	dispatched []orchestrator.Request
}

func (f *fakePhaseDispatcher) Dispatch(_ context.Context, req orchestrator.Request) (orchestrator.Dispatch, error) {
	f.dispatched = append(f.dispatched, req)
	return orchestrator.Dispatch{
		Claim: orchestrator.Claim{ID: "claim-1", VMID: 3000},
		Job:   k3s.Job{ID: "job-1", TaskID: req.TaskID, AttemptID: req.AttemptID, State: k3s.JobRunning},
	}, nil
}

func TestPhase2TaskMetadataRouteWhitelistAndToolchainStatus(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "controller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	config := modelrouter.RouteConfig{
		FixedWorkerMode: modelrouter.ModeFixedGLM,
		GLM: modelrouter.RouteSettings{
			Provider: "cch", Model: "glm-5.3-flash", WireAPI: modelrouter.WireAPIChatCompletions,
			ReasoningEffort: "max", BaseURL: "https://cch.example.invalid/v1", SecretName: "cch-secret", SecretKey: "api-key",
		},
	}
	server := NewServerWithRoutingStateAndRoutes(db, nil, nil, nil, nil, "", config, true)
	server.EnableToolchainSummary([]string{"dart-sdk"})

	// Check /v1/status surfaces only toolchain names (no host paths).
	statusRec := httptest.NewRecorder()
	server.ServeHTTP(statusRec, httptest.NewRequest(http.MethodGet, "/v1/status", nil))
	if statusRec.Code != http.StatusOK {
		t.Fatalf("status HTTP %d: %s", statusRec.Code, statusRec.Body.String())
	}
	var stBody statusResponse
	if err := json.Unmarshal(statusRec.Body.Bytes(), &stBody); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(stBody.Toolchains, []string{"dart-sdk"}) {
		t.Fatalf("toolchains = %v, want [dart-sdk]", stBody.Toolchains)
	}

	task, _, err := db.CreateTask(ctx, domain.NewTask("task-meta-1", "WilliamLi0623/BoPoMoFo", "main", "Check metadata", "idem-meta-1"))
	if err != nil {
		t.Fatal(err)
	}
	listRec := httptest.NewRecorder()
	server.ServeHTTP(listRec, httptest.NewRequest(http.MethodGet, "/v1/tasks", nil))
	if listRec.Code != http.StatusOK {
		t.Fatalf("list HTTP %d: %s", listRec.Code, listRec.Body.String())
	}
	var listBody listTasksResponse
	if err := json.Unmarshal(listRec.Body.Bytes(), &listBody); err != nil || len(listBody.Tasks) != 1 {
		t.Fatalf("list = %+v, err=%v", listBody, err)
	}
	if listBody.Tasks[0].IdempotencyKey != "idem-meta-1" || listBody.Tasks[0].CreatedAt == "" {
		t.Fatalf("task metadata missing: %+v", listBody.Tasks[0])
	}

	startRec := httptest.NewRecorder()
	server.ServeHTTP(startRec, httptest.NewRequest(http.MethodPost, "/v1/tasks/"+task.ID+"/attempts", bytes.NewBufferString(`{"profile":"worker"}`)))
	if startRec.Code != http.StatusCreated {
		t.Fatalf("start HTTP %d: %s", startRec.Code, startRec.Body.String())
	}
	rawStart := startRec.Body.String()
	for _, forbidden := range []string{"base_url", "cch.example.invalid", "secret", "cch-secret"} {
		if strings.Contains(strings.ToLower(rawStart), forbidden) {
			t.Fatalf("route summary leaked %q: %s", forbidden, rawStart)
		}
	}
	var startBody retryTaskResponse
	if err := json.Unmarshal(startRec.Body.Bytes(), &startBody); err != nil {
		t.Fatal(err)
	}
	if startBody.Attempt.Route == nil || startBody.Attempt.Route.Model != "glm-5.3-flash" || startBody.Attempt.Route.Mode != "fixed_glm" || startBody.Attempt.Route.ReasoningEffort != "max" {
		t.Fatalf("unexpected attempt route summary: %+v", startBody.Attempt.Route)
	}
}

func TestPhase2WorkflowContractDispatchAndRejection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "controller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	allowlist, err := workflowcontract.ParseAllowlist([]byte(`{
  "repositories": {
    "WilliamLi0623/BoPoMoFo": {
      "default_validation_command": ["dart", "--version"],
      "allowed_validation_commands": [["dart", "analyze"]],
      "allowed_profiles": ["worker"],
      "allowed_toolchains": ["dart-sdk"]
    }
  }
}`))
	if err != nil {
		t.Fatal(err)
	}

	disp := &fakePhaseDispatcher{}
	config := modelrouter.RouteConfig{
		FixedWorkerMode: modelrouter.ModeFixedGLM,
		GLM: modelrouter.RouteSettings{
			Provider: "cch", Model: "glm-5.3-flash", WireAPI: modelrouter.WireAPIChatCompletions,
			ReasoningEffort: "max", BaseURL: "https://cch.example.invalid/v1", SecretName: "cch-secret", SecretKey: "api-key",
		},
	}
	server := NewServerWithRoutingStateAndRoutes(db, disp, nil, nil, nil, "", config, true)
	server.EnableWorkflowContracts(func(_ context.Context, repo, ref string) ([]byte, bool, error) {
		return []byte(`{"validation_command": ["dart", "analyze"], "toolchains": ["dart-sdk"]}`), true, nil
	}, &allowlist, []string{"dart-sdk"})

	task, _, err := db.CreateTask(ctx, domain.NewTask("task-wf-1", "WilliamLi0623/BoPoMoFo", "main", "Run workflow", "idem-wf-1"))
	if err != nil {
		t.Fatal(err)
	}
	_, att, err := db.StartAttemptWithRoute(ctx, task.ID, "worker", store.AttemptRouteSnapshot{
		Mode: "fixed_glm", Generation: 1, Role: "worker", Provider: "cch", Model: "glm-5.3-flash", WireAPI: "chat-completions", ReasoningEffort: "max",
		BaseURL: "https://cch.example.invalid/v1", SecretName: "cch-secret", SecretKey: "api-key",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Disallowed command must be rejected with 403 before creating any execution spec/dispatch.
	badRec := httptest.NewRecorder()
	server.ServeHTTP(badRec, httptest.NewRequest(http.MethodPost, "/v1/tasks/"+task.ID+"/dispatch", bytes.NewBufferString(`{"attempt_id":"`+att.ID+`","prompt":"check","validation_command":["sh","-c","id"]}`)))
	if badRec.Code != http.StatusForbidden || len(disp.dispatched) != 0 {
		t.Fatalf("disallowed command: status=%d dispatched=%d body=%s", badRec.Code, len(disp.dispatched), badRec.Body.String())
	}

	// Omitted validation_command falls back to WORKFLOW.md (`dart analyze`).
	okRec := httptest.NewRecorder()
	server.ServeHTTP(okRec, httptest.NewRequest(http.MethodPost, "/v1/tasks/"+task.ID+"/dispatch", bytes.NewBufferString(`{"attempt_id":"`+att.ID+`","prompt":"check"}`)))
	if okRec.Code != http.StatusAccepted || len(disp.dispatched) != 1 || !slices.Equal(disp.dispatched[0].ValidationCommand, []string{"dart", "analyze"}) {
		t.Fatalf("workflow dispatch: status=%d dispatched=%+v body=%s", okRec.Code, disp.dispatched, okRec.Body.String())
	}
}

func TestPhase2SSEHeartbeatAndUppercaseTerminal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// 1. Verify heartbeat ': ping\n\n' on idle stream and clean close on cancel.
	db1, err := store.Open(filepath.Join(t.TempDir(), "sse-ping.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db1.Close()
	task1, _, err := db1.CreateTask(ctx, domain.NewTask("task-sse-ping", "owner/repo", "main", "SSE ping", "idem-sse-ping"))
	if err != nil {
		t.Fatal(err)
	}
	srv1 := NewServer(db1)
	srv1.sseHeartbeat = 20 * time.Millisecond
	ts1 := httptest.NewServer(srv1)
	defer ts1.Close()

	// The timeout only bounds a broken stream; the test never waits for it.
	streamCtx1, cancel1 := context.WithTimeout(ctx, 30*time.Second)
	defer cancel1()
	req1, _ := http.NewRequestWithContext(streamCtx1, http.MethodGet, ts1.URL+"/v1/tasks/"+task1.ID+"/events/stream", nil)
	resp1, err := ts1.Client().Do(req1)
	if err != nil {
		t.Fatal(err)
	}
	defer resp1.Body.Close()
	// Cancel only after the first heartbeat arrived, however long that takes.
	var buf1 bytes.Buffer
	chunk := make([]byte, 512)
	for !strings.Contains(buf1.String(), ": ping\n\n") {
		n, err := resp1.Body.Read(chunk)
		buf1.Write(chunk[:n])
		if err != nil {
			t.Fatalf("stream stopped before the first heartbeat (%v), got: %q", err, buf1.String())
		}
	}
	if _, err := db1.CancelTask(ctx, task1.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := buf1.ReadFrom(resp1.Body); err != nil {
		t.Fatalf("stream did not close cleanly after cancel: %v", err)
	}
	if !strings.Contains(buf1.String(), ": ping\n\n") {
		t.Fatalf("expected SSE heartbeat ': ping', got: %q", buf1.String())
	}

	// 2. Verify uppercase terminal states (e.g. task.SUCCEEDED) terminate SSE streams.
	for _, ev := range []string{"task.SUCCEEDED", "task.FAILED", "task.BLOCKED", "task.CANCELLED"} {
		if !isTerminalEvent(ev) {
			t.Fatalf("isTerminalEvent(%q) = false, want true", ev)
		}
	}
	dbPath2 := filepath.Join(t.TempDir(), "sse-upper.sqlite")
	db2, err := store.Open(dbPath2)
	if err != nil {
		t.Fatal(err)
	}
	task2, _, err := db2.CreateTask(ctx, domain.NewTask("task-sse-upper", "owner/repo", "main", "SSE upper", "idem-sse-upper"))
	if err != nil {
		t.Fatal(err)
	}
	_ = db2.Close()

	raw, err := sql.Open("sqlite", dbPath2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec("INSERT INTO task_events(id, task_id, event_type, payload_json, created_at) VALUES ('ev-upper-1', ?, 'task.SUCCEEDED', '{}', ?)", task2.ID, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec("UPDATE tasks SET state = 'SUCCEEDED' WHERE id = ?", task2.ID); err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()

	db2Reopened, err := store.Open(dbPath2)
	if err != nil {
		t.Fatal(err)
	}
	defer db2Reopened.Close()
	ts2 := httptest.NewServer(NewServer(db2Reopened))
	defer ts2.Close()

	streamCtx2, cancel2 := context.WithTimeout(ctx, 30*time.Second)
	defer cancel2()
	req2, _ := http.NewRequestWithContext(streamCtx2, http.MethodGet, ts2.URL+"/v1/tasks/"+task2.ID+"/events/stream", nil)
	resp2, err := ts2.Client().Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	var buf2 bytes.Buffer
	if _, err := buf2.ReadFrom(resp2.Body); err != nil {
		t.Fatalf("stream did not end on the uppercase terminal event: %v", err)
	}
	resp2.Body.Close()
	if !strings.Contains(buf2.String(), "event: task.SUCCEEDED") {
		t.Fatalf("expected uppercase terminal event task.SUCCEEDED, got: %q", buf2.String())
	}
}
