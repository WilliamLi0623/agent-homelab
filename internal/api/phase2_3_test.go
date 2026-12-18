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
	dbPath := filepath.Join(t.TempDir(), "controller.sqlite")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	task, _, err := db.CreateTask(ctx, domain.NewTask("task-sse-1", "owner/repo", "main", "SSE check", "idem-sse-1"))
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(db)
	server.sseHeartbeat = 20 * time.Millisecond

	ts := httptest.NewServer(server)
	defer ts.Close()

	streamCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(streamCtx, http.MethodGet, ts.URL+"/v1/tasks/"+task.ID+"/events/stream", nil)
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	time.AfterFunc(80*time.Millisecond, func() {
		raw, openErr := sql.Open("sqlite", dbPath)
		if openErr != nil {
			return
		}
		defer raw.Close()
		_, _ = raw.Exec("INSERT INTO task_events(id, task_id, event_type, payload_json, created_at) VALUES ('ev-upper-1', ?, 'task.SUCCEEDED', '{}', ?)", task.ID, time.Now().UTC().Format(time.RFC3339Nano))
	})
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(resp.Body)
	body := buf.String()
	if !strings.Contains(body, ": ping\n\n") {
		t.Fatalf("expected SSE heartbeat ': ping', got: %q", body)
	}
	if !strings.Contains(body, "event: task.SUCCEEDED") {
		t.Fatalf("expected uppercase terminal event task.SUCCEEDED, got: %q", body)
	}
}
