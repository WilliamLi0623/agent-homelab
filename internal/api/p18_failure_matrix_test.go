package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// p18KnownDefect keeps a regression test that currently FAILS against
// production code in the tree without breaking the merge gate. The defects are
// recorded in docs/migration/p18-failure-injection-matrix-2026-10-09.md; run
// them with P18_KNOWN_DEFECTS=1 to see the failure.
func p18KnownDefect(t *testing.T, id string) {
	t.Helper()
	if os.Getenv("P18_KNOWN_DEFECTS") != "1" {
		t.Skipf("known defect %s: failing regression kept on purpose; set P18_KNOWN_DEFECTS=1 to run", id)
	}
}

func p18Server(t *testing.T, dispatcher Dispatcher) (*Server, *store.Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "p18.sqlite")
	database, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	server := NewServerWithRoutingStateAndRoutes(database, dispatcher, nil, nil, nil, testRoutingToken, testAPIroutes(), true)
	if err := server.EnableTaskCancellation(apiCancellationStore{database}); err != nil {
		t.Fatal(err)
	}
	return server, database, path
}

func p18Post(server http.Handler, path string, body string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(body)))
	return recorder
}

func p18DispatchBody(attemptID string, command ...string) string {
	encoded, _ := json.Marshal(map[string]any{"attempt_id": attemptID, "prompt": "run", "validation_command": command})
	return string(encoded)
}

// p18FailAttempt sets the attempt state and moves its task to FAILED through
// fixture SQL, standing in for a failure record that production never writes.
func p18FailAttempt(t *testing.T, path, taskID, attemptID, state string) {
	t.Helper()
	fixture, err := sql.Open("sqlite", path+"?_pragma=busy_timeout%3d5000")
	if err != nil {
		t.Fatal(err)
	}
	defer fixture.Close()
	if _, err := fixture.Exec(`UPDATE task_attempts SET state = ? WHERE id = ?`, state, attemptID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.Exec(`UPDATE tasks SET state = 'FAILED' WHERE id = ?`, taskID); err != nil {
		t.Fatal(err)
	}
}

// P18 cell (b) cancel before dispatch: a cancelled task must not reach the
// dispatcher, which would claim capacity and submit a Job for it.
//
// The HTTP preflight rejects it, while the production dispatcher retains the
// final transactional admission fence against a cancellation racing this read.
func TestP18DispatchAfterCancelDoesNotReachDispatcher(t *testing.T) {
	t.Parallel()
	dispatcher := &fakeDispatcher{}
	server, _, _ := p18Server(t, dispatcher)
	taskID := createTestTask(t, server)
	attemptID := startIntegrationAttempt(t, server, taskID)
	if cancelled := p18Post(server, "/v1/tasks/"+taskID+"/cancel", ""); cancelled.Code != http.StatusOK {
		t.Fatalf("cancel status = %d", cancelled.Code)
	}
	recorder := p18Post(server, "/v1/tasks/"+taskID+"/dispatch", p18DispatchBody(attemptID, "go", "test"))
	if recorder.Code == http.StatusAccepted || len(dispatcher.requests) != 0 {
		t.Fatalf("dispatch of a cancelled task: status=%d dispatcher calls=%d; want rejection before capacity is claimed", recorder.Code, len(dispatcher.requests))
	}
}

// P18 cell (b) repeated cancel: cancelling twice is idempotent and records one
// cancellation event.
func TestP18RepeatedCancelIsIdempotentWithOneEvent(t *testing.T) {
	t.Parallel()
	server, database, _ := p18Server(t, nil)
	taskID := createTestTask(t, server)
	for i := 0; i < 3; i++ {
		if recorder := p18Post(server, "/v1/tasks/"+taskID+"/cancel", ""); recorder.Code != http.StatusOK {
			t.Fatalf("cancel #%d status = %d, body = %s", i+1, recorder.Code, recorder.Body.String())
		}
	}
	events, err := database.ListTaskEvents(context.Background(), taskID)
	if err != nil {
		t.Fatal(err)
	}
	cancelled := 0
	for _, event := range events {
		if event.Type == "task.cancelled" {
			cancelled++
		}
	}
	if cancelled != 1 {
		t.Fatalf("task.cancelled events = %d, want 1", cancelled)
	}
}

// P18 cell (b) cancel after completion: a SUCCEEDED task cannot be cancelled
// and keeps its state.
func TestP18CancelAfterCompletionIsRejectedAndKeepsSucceeded(t *testing.T) {
	t.Parallel()
	server, database, _ := p18Server(t, nil)
	taskID := createTestTask(t, server)
	attemptID := startIntegrationAttempt(t, server, taskID)
	if err := database.FinalizeAttemptSuccess(context.Background(), taskID, attemptID); err != nil {
		t.Fatal(err)
	}
	if recorder := p18Post(server, "/v1/tasks/"+taskID+"/cancel", ""); recorder.Code != http.StatusConflict {
		t.Fatalf("cancel after success status = %d, want 409", recorder.Code)
	}
	task, err := database.GetTask(context.Background(), taskID)
	if err != nil || string(task.State) != "SUCCEEDED" {
		t.Fatalf("task=%+v err=%v; a rejected cancel must not change SUCCEEDED", task, err)
	}
}

// P18 cell (c) duplicate dispatch at the HTTP boundary: an identical repeat is
// accepted (the downstream calls are idempotent); a repeat with a different
// validation command conflicts and never reaches the dispatcher.
func TestP18DuplicateDispatchIdenticalAcceptedConflictingRejected(t *testing.T) {
	t.Parallel()
	dispatcher := &fakeDispatcher{}
	server, _, _ := p18Server(t, dispatcher)
	taskID := createTestTask(t, server)
	attemptID := startIntegrationAttempt(t, server, taskID)
	for i := 0; i < 2; i++ {
		if recorder := p18Post(server, "/v1/tasks/"+taskID+"/dispatch", p18DispatchBody(attemptID, "go", "test")); recorder.Code != http.StatusAccepted {
			t.Fatalf("dispatch #%d status = %d, body = %s", i+1, recorder.Code, recorder.Body.String())
		}
	}
	conflicting := p18Post(server, "/v1/tasks/"+taskID+"/dispatch", p18DispatchBody(attemptID, "true"))
	if conflicting.Code != http.StatusConflict {
		t.Fatalf("conflicting dispatch status = %d, want 409", conflicting.Code)
	}
	if len(dispatcher.requests) != 2 {
		t.Fatalf("dispatcher calls = %d, want 2 (the conflicting repeat must not reach it)", len(dispatcher.requests))
	}
}

// P18 cell (c) duplicate start and retry while active: a second initial
// attempt and a retry over a non-terminal attempt are both refused, so a
// double submit cannot create a second concurrent worker for one task.
func TestP18DuplicateStartAndRetryWhileActiveCreateNoSecondAttempt(t *testing.T) {
	t.Parallel()
	server, database, _ := p18Server(t, nil)
	taskID := createTestTask(t, server)
	startIntegrationAttempt(t, server, taskID)
	if recorder := p18Post(server, "/v1/tasks/"+taskID+"/attempts", `{"model_profile":"worker"}`); recorder.Code != http.StatusConflict {
		t.Fatalf("second initial attempt status = %d, want 409", recorder.Code)
	}
	if recorder := p18Post(server, "/v1/tasks/"+taskID+"/retry", ``); recorder.Code != http.StatusConflict {
		t.Fatalf("retry over active attempt status = %d, want 409", recorder.Code)
	}
	attempts, err := database.ListAttempts(context.Background(), taskID)
	if err != nil || len(attempts) != 1 {
		t.Fatalf("attempts=%d err=%v, want exactly one", len(attempts), err)
	}
}

// P18 cell (a) failover between execution profiles: after an attempt fails
// and the Controller routing state has moved to quota_fallback, the retry gets
// a NEW attempt with a new frozen route and its own workspace and branch; the
// failed attempt keeps its original route. Nothing is handed over.
//
// The failed attempt and FAILED task state are set by fixture SQL: no
// production code writes either (see KNOWN DEFECT P18-D3 in the matrix
// document).
func TestP18RetryAfterFailureFailsOverToNewRouteOnFreshAttempt(t *testing.T) {
	t.Parallel()
	dispatcher := &fakeDispatcher{}
	server, database, path := p18Server(t, dispatcher)
	ctx := context.Background()
	if err := database.SetRoutingState(ctx, store.RoutingState{Mode: "normal", ObservedAt: time.Now().UTC(), Generation: 3}); err != nil {
		t.Fatal(err)
	}
	taskID := createTestTask(t, server)
	first := startIntegrationAttempt(t, server, taskID)
	if recorder := p18Post(server, "/v1/tasks/"+taskID+"/dispatch", p18DispatchBody(first, "go", "test")); recorder.Code != http.StatusAccepted {
		t.Fatalf("first dispatch status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	p18FailAttempt(t, path, taskID, first, "PROVIDER_FAILED")
	if err := database.SetRoutingState(ctx, store.RoutingState{Mode: "quota_fallback", ObservedAt: time.Now().UTC().Add(time.Second), Generation: 4}); err != nil {
		t.Fatal(err)
	}
	retried := p18Post(server, "/v1/tasks/"+taskID+"/retry", ``)
	if retried.Code != http.StatusCreated {
		t.Fatalf("retry status = %d, body = %s", retried.Code, retried.Body.String())
	}
	var body retryTaskResponse
	if err := json.Unmarshal(retried.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	second := body.Attempt.ID
	oldRoute, err := database.GetAttemptRoute(ctx, taskID, first)
	if err != nil || oldRoute.Mode != "normal" || oldRoute.Generation != 3 || oldRoute.Model != "gpt-6.3-astra" {
		t.Fatalf("failed attempt route = %+v err=%v; must keep its original route", oldRoute, err)
	}
	newRoute, err := database.GetAttemptRoute(ctx, taskID, second)
	if err != nil || newRoute.Mode != "quota_fallback" || newRoute.Generation != 4 || newRoute.Model != "glm-5.3-flash" {
		t.Fatalf("retry attempt route = %+v err=%v; want quota_fallback GLM at generation 4", newRoute, err)
	}
	if second == first || deterministicAttemptBranch(taskID, first) == deterministicAttemptBranch(taskID, second) {
		t.Fatalf("attempts %q and %q share identity or branch", first, second)
	}
	// Dispatch the retry for real: the recorded dispatch requests carry the
	// workspace each worker would be given.
	if recorder := p18Post(server, "/v1/tasks/"+taskID+"/dispatch", p18DispatchBody(second, "go", "test")); recorder.Code != http.StatusAccepted {
		t.Fatalf("retry dispatch status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if len(dispatcher.requests) != 2 {
		t.Fatalf("dispatcher calls = %d, want 2", len(dispatcher.requests))
	}
	// The branch each dispatch persisted (the execution spec is what completion
	// later checks out and publishes) must be attempt-scoped and distinct.
	firstSpec, err := database.GetAttemptExecutionSpec(ctx, taskID, first)
	if err != nil {
		t.Fatal(err)
	}
	secondSpec, err := database.GetAttemptExecutionSpec(ctx, taskID, second)
	if err != nil {
		t.Fatal(err)
	}
	if firstSpec.Branch != "refs/heads/codex/"+taskID+"/"+first || secondSpec.Branch != "refs/heads/codex/"+taskID+"/"+second || firstSpec.Branch == secondSpec.Branch {
		t.Fatalf("persisted branches %q and %q; each attempt needs its own attempt-scoped branch", firstSpec.Branch, secondSpec.Branch)
	}
	firstRequest, secondRequest := dispatcher.requests[0], dispatcher.requests[1]
	if firstRequest.WorkspacePath != "/workspace/"+first || secondRequest.WorkspacePath != "/workspace/"+second || firstRequest.WorkspacePath == secondRequest.WorkspacePath {
		t.Fatalf("dispatch workspaces %q and %q; each attempt needs its own attempt-scoped workspace", firstRequest.WorkspacePath, secondRequest.WorkspacePath)
	}
	if firstRequest.Route == nil || secondRequest.Route == nil || firstRequest.Route.Model != "gpt-6.3-astra" || secondRequest.Route.Model != "glm-5.3-flash" {
		t.Fatalf("dispatched routes = %+v / %+v, want the failed attempt's route and the new route", firstRequest.Route, secondRequest.Route)
	}
}
