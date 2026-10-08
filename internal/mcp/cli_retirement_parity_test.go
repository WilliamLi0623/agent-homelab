package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WilliamLi0623/codex-homelab/internal/api"
	"github.com/WilliamLi0623/codex-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/codex-homelab/internal/orchestrator"
	"github.com/WilliamLi0623/codex-homelab/internal/store"
)

type smokeControllerDispatcher struct {
	dispatches int
}

func (f *smokeControllerDispatcher) Dispatch(_ context.Context, request orchestrator.Request) (orchestrator.Dispatch, error) {
	f.dispatches++
	return orchestrator.Dispatch{
		Claim: orchestrator.Claim{ID: "claim-1", VMID: 3010, TaskID: request.TaskID, AttemptID: request.AttemptID},
		Job:   k3s.Job{ID: "job-1", TaskID: request.TaskID, AttemptID: request.AttemptID, State: k3s.JobRunning},
	}, nil
}

type smokeMessageSender struct {
	deliveries map[string]string
}

func (s *smokeMessageSender) SendMessageForAttempt(_ context.Context, attemptID, body string) error {
	if s.deliveries == nil {
		s.deliveries = map[string]string{}
	}
	s.deliveries[attemptID] = body
	return nil
}

func restCall(t *testing.T, handler http.Handler, method, path string, body any) (int, map[string]any) {
	t.Helper()
	var reader *bytes.Reader
	if body == nil {
		reader = bytes.NewReader(nil)
	} else {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(encoded)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(method, path, reader))
	var decoded map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("decode %s %s response: %v", method, path, err)
	}
	return recorder.Code, decoded
}

func attemptCount(t *testing.T, database *store.Store, taskID string) int {
	t.Helper()
	attempts, err := database.ListAttempts(context.Background(), taskID)
	if err != nil {
		t.Fatal(err)
	}
	return len(attempts)
}

// TestNormalOperationsWithoutDedicatedCLI proves every retained normal
// capability the codexctl client exposes also works without that binary,
// over real HTTP transport: the MCP gateway drives a shared Controller
// through its ControllerClient while REST drives the same Controller
// directly. It covers REST create/dispatch/query, MCP submit/query,
// message append versus worker continuation, events, cancel and retry.
// Recovery tools stay out of the normal MCP surface.
func TestNormalOperationsWithoutDedicatedCLI(t *testing.T) {
	database, err := store.Open(filepath.Join(t.TempDir(), "controller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	executor := &smokeControllerDispatcher{}
	sender := &smokeMessageSender{}
	controller := api.NewServerWithDispatcherCompletionReleaseAndMessageSender(database, executor, nil, nil, sender)
	upstream := httptest.NewServer(controller)
	t.Cleanup(upstream.Close)
	client, err := NewControllerClient(upstream.URL, "", database)
	if err != nil {
		t.Fatal(err)
	}
	gateway := NewServerWithDispatcherAndMessageSender(database, client, client)

	code, created := restCall(t, controller, http.MethodPost, "/v1/tasks", map[string]string{
		"repository": "owner/repository", "base_ref": "main", "objective": "parity smoke", "idempotency_key": "smoke-a",
	})
	if code != http.StatusCreated {
		t.Fatalf("REST create status = %d, %v", code, created)
	}
	taskA, _ := created["task"].(map[string]any)["id"].(string)
	if taskA == "" {
		t.Fatalf("REST create response = %v", created)
	}
	submitted := call[SubmitTaskResult](t, gateway, "submit_task", raw(map[string]any{
		"repository": "owner/repository", "base_ref": "main", "objective": "parity smoke b", "idempotency_key": "smoke-b",
	}))
	taskB := submitted.Task.ID
	if taskB == "" || taskB == taskA {
		t.Fatalf("MCP submit = %+v", submitted)
	}
	listed := call[ListTasksResult](t, gateway, "list_tasks", raw(map[string]any{}))
	if len(listed.Tasks) != 2 {
		t.Fatalf("MCP list_tasks = %d tasks, want both REST and MCP creations", len(listed.Tasks))
	}
	got := call[GetTaskResult](t, gateway, "get_task", raw(map[string]any{"task_id": taskA}))
	if got.Task.ID != taskA {
		t.Fatalf("MCP get_task = %+v", got)
	}
	started := call[RetryTaskResult](t, gateway, "start_attempt", raw(map[string]any{"task_id": taskA, "profile": "openai-primary"}))
	if started.Attempt.ID == "" {
		t.Fatalf("MCP start_attempt = %+v", started)
	}
	// Dispatch traverses the gateway transport to the shared Controller,
	// which records the executor effect.
	dispatched := call[DispatchTaskResult](t, gateway, "dispatch_task", raw(map[string]any{
		"task_id": taskA, "attempt_id": started.Attempt.ID, "prompt": "run", "validation_command": []string{"sh", "-c", "printf ok"},
	}))
	if dispatched.JobID == "" {
		t.Fatalf("MCP dispatch_task = %+v", dispatched)
	}
	if executor.dispatches != 1 {
		t.Fatalf("controller executor dispatches = %d, want exactly one via transport", executor.dispatches)
	}
	// Append is an observable message, not a new attempt and not a live
	// continuation of the worker.
	code, _ = restCall(t, controller, http.MethodPost, "/v1/tasks/"+taskA+"/messages", map[string]string{"body": "operator note"})
	if code != http.StatusCreated {
		t.Fatalf("REST append message status = %d", code)
	}
	if n := attemptCount(t, database, taskA); n != 1 {
		t.Fatalf("attempts after append = %d, want 1", n)
	}
	code, continued := restCall(t, controller, http.MethodPost, "/v1/tasks/"+taskA+"/turns", map[string]string{
		"attempt_id": started.Attempt.ID, "body": "follow-up", "idempotency_key": "smoke-turn-1",
	})
	if code != http.StatusAccepted && code != http.StatusCreated {
		t.Fatalf("REST continue status = %d, %v", code, continued)
	}
	if n := attemptCount(t, database, taskA); n != 1 {
		t.Fatalf("attempts after continuation = %d, want still 1", n)
	}
	if sender.deliveries[started.Attempt.ID] != "follow-up" {
		t.Fatalf("continuation deliveries = %v", sender.deliveries)
	}
	timeline := call[GetTaskEventsResult](t, gateway, "get_task_events", raw(map[string]any{"task_id": taskA}))
	if !hasEventType(timeline.Events, "task.message_received") {
		types := make([]string, 0, len(timeline.Events))
		for _, event := range timeline.Events {
			types = append(types, event.Type)
		}
		t.Fatalf("timeline lacks the appended message, types = %v", types)
	}
	if !hasEventType(timeline.Events, "task.continuation_requested") {
		t.Fatalf("timeline lacks the continuation record; append and continuation must stay distinct")
	}
	code, _ = restCall(t, controller, http.MethodPost, "/v1/tasks/"+taskB+"/cancel", nil)
	if code != http.StatusOK {
		t.Fatalf("REST cancel status = %d", code)
	}
	code, retried := restCall(t, controller, http.MethodPost, "/v1/tasks/"+taskB+"/retry", nil)
	if code != http.StatusCreated {
		t.Fatalf("REST retry status = %d, %v", code, retried)
	}
	if n := attemptCount(t, database, taskB); n != 1 {
		t.Fatalf("attempts after retry = %d, want first append-only attempt", n)
	}
	for _, tool := range gateway.Tools() {
		if strings.Contains(tool.Name, "reconcile") {
			t.Fatalf("normal MCP surface exposes recovery tool %q", tool.Name)
		}
	}
}
