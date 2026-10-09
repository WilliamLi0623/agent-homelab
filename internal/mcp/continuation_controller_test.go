package mcp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/WilliamLi0623/codex-homelab/internal/api"
	"github.com/WilliamLi0623/codex-homelab/internal/store"
)

type controllerRoundTripper func(*http.Request) (*http.Response, error)

func (f controllerRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// controllerBackedContinuation wires an MCP server to an in-process Controller
// that shares the authoritative store, the way cmd/mcp-gateway does. dropReply
// makes the Controller process the request but lose the response.
func controllerBackedContinuation(t *testing.T, sender *mcpFakeMessageSender, dropReply *bool) (*Server, *store.Store, string, string) {
	t.Helper()
	base := newTestServer(t)
	task := submitTestTask(t, base)
	started := call[RetryTaskResult](t, base, "start_attempt", raw(map[string]any{"task_id": task.Task.ID}))
	controller := api.NewServerWithDispatcherCompletionReleaseAndMessageSender(base.store, nil, nil, nil, sender)
	client, err := NewControllerClient("http://controller.example.invalid", "", base.store)
	if err != nil {
		t.Fatal(err)
	}
	client.httpClient = &http.Client{Transport: controllerRoundTripper(func(r *http.Request) (*http.Response, error) {
		recorder := httptest.NewRecorder()
		controller.ServeHTTP(recorder, r)
		if dropReply != nil && *dropReply {
			return nil, errors.New("connection reset")
		}
		return recorder.Result(), nil
	})}
	return NewServerWithDispatcherAndMessageSender(base.store, client, client), base.store, task.Task.ID, started.Attempt.ID
}

func continuationFootprint(t *testing.T, database *store.Store, taskID string) (messages, requested int) {
	t.Helper()
	records, err := database.ListTaskMessages(context.Background(), taskID)
	if err != nil {
		t.Fatal(err)
	}
	events, err := database.ListTaskEvents(context.Background(), taskID)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		if event.Type == "task.continuation_requested" {
			requested++
		}
	}
	return len(records), requested
}

func TestControllerBackedContinuationCreatesOneMessageAndDelivery(t *testing.T) {
	sender := &mcpFakeMessageSender{}
	server, database, taskID, attemptID := controllerBackedContinuation(t, sender, nil)
	beforeMessages, _ := continuationFootprint(t, database, taskID)
	arguments := raw(map[string]any{"task_id": taskID, "attempt_id": attemptID, "body": "one follow-up", "idempotency_key": "stable-key"})

	first := call[ContinueTaskResult](t, server, "continue_task", arguments)
	second := call[ContinueTaskResult](t, server, "continue_task", arguments)

	messages, requested := continuationFootprint(t, database, taskID)
	if messages-beforeMessages != 1 || requested != 1 || sender.calls != 1 {
		t.Fatalf("added_messages=%d continuations=%d worker_calls=%d, want 1/1/1", messages-beforeMessages, requested, sender.calls)
	}
	if first.State != store.ContinuationDelivered || second.ID != first.ID || first.IdempotencyKey != "stable-key" || first.TaskID != taskID || first.AttemptID != attemptID {
		t.Fatalf("first=%+v second=%+v, want one delivered continuation with the original identity", first, second)
	}
	stored, err := database.GetContinuation(context.Background(), first.ID)
	if err != nil || stored.IdempotencyKey != "stable-key" {
		t.Fatalf("stored continuation = %+v, %v; want the caller's idempotency key", stored, err)
	}
}

func TestControllerBackedContinuationUnknownIsNeverReplayed(t *testing.T) {
	sender := &mcpFakeMessageSender{err: errors.New("timeout")}
	server, database, taskID, attemptID := controllerBackedContinuation(t, sender, nil)
	arguments := raw(map[string]any{"task_id": taskID, "attempt_id": attemptID, "body": "continue", "idempotency_key": "unknown-key"})
	first := call[ContinueTaskResult](t, server, "continue_task", arguments)
	second := call[ContinueTaskResult](t, server, "continue_task", arguments)
	_, requested := continuationFootprint(t, database, taskID)
	if first.State != store.ContinuationUnknown || second.State != store.ContinuationUnknown || second.ID != first.ID || sender.calls != 1 || requested != 1 {
		t.Fatalf("first=%+v second=%+v worker_calls=%d continuations=%d, want one UNKNOWN delivery never replayed", first, second, sender.calls, requested)
	}
}

func TestControllerBackedContinuationRetryAfterLostReplyDoesNotDuplicate(t *testing.T) {
	sender := &mcpFakeMessageSender{}
	drop := true
	server, database, taskID, attemptID := controllerBackedContinuation(t, sender, &drop)
	beforeMessages, _ := continuationFootprint(t, database, taskID)
	arguments := raw(map[string]any{"task_id": taskID, "attempt_id": attemptID, "body": "continue", "idempotency_key": "lost-reply-key"})
	lost := call[ContinueTaskResult](t, server, "continue_task", arguments)
	if lost.State != store.ContinuationUnknown || lost.IdempotencyKey != "lost-reply-key" {
		t.Fatalf("lost reply result = %+v, want an UNKNOWN result carrying the original key", lost)
	}
	drop = false
	retried := call[ContinueTaskResult](t, server, "continue_task", arguments)
	messages, requested := continuationFootprint(t, database, taskID)
	if retried.State != store.ContinuationDelivered || messages-beforeMessages != 1 || requested != 1 || sender.calls != 1 {
		t.Fatalf("retried=%+v added_messages=%d continuations=%d worker_calls=%d, want the original single delivery", retried, messages-beforeMessages, requested, sender.calls)
	}
}

func TestControllerBackedContinuationReportsRejectedAndConflict(t *testing.T) {
	sender := &mcpFakeMessageSender{err: store.ErrExecutionHandleNotFound}
	server, database, taskID, attemptID := controllerBackedContinuation(t, sender, nil)
	arguments := raw(map[string]any{"task_id": taskID, "attempt_id": attemptID, "body": "continue", "idempotency_key": "rejected-key"})
	rejected := call[ContinueTaskResult](t, server, "continue_task", arguments)
	if rejected.State != store.ContinuationRejected || rejected.ID == "" {
		t.Fatalf("rejected = %+v, want a REJECTED continuation result", rejected)
	}
	changed := raw(map[string]any{"task_id": taskID, "attempt_id": attemptID, "body": "different body", "idempotency_key": "rejected-key"})
	if _, err := server.CallTool(context.Background(), "continue_task", changed); !errors.Is(err, store.ErrContinuationConflict) {
		t.Fatalf("changed body error = %v, want ErrContinuationConflict", err)
	}
	if _, requested := continuationFootprint(t, database, taskID); requested != 1 || sender.calls != 1 {
		t.Fatalf("continuations=%d worker_calls=%d, want 1/1", requested, sender.calls)
	}
	unknownTask := raw(map[string]any{"task_id": "missing-task", "attempt_id": attemptID, "body": "x", "idempotency_key": "k"})
	if _, err := server.CallTool(context.Background(), "continue_task", unknownTask); !errors.Is(err, store.ErrTaskNotFound) {
		t.Fatalf("missing task error = %v, want ErrTaskNotFound", err)
	}
}
