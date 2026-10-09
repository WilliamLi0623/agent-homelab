package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/WilliamLi0623/codex-homelab/internal/store"
)

// TestMutationRoutesRejectTrailingAndOversizedBodies proves a valid first JSON
// value followed by a second value, garbage or over-limit trailing data is
// refused with 400 before any state changes or external submission.
func TestMutationRoutesRejectTrailingAndOversizedBodies(t *testing.T) {
	suffixes := map[string]string{
		"second value":   `{"unexpected":true}`,
		"trailing text":  ` garbage`,
		"over-limit pad": strings.Repeat(" ", 2<<20),
	}
	routes := []struct {
		name string
		path func(taskID, attemptID string) string
		body func(attemptID string) string
	}{
		{"create task", func(string, string) string { return "/v1/tasks" }, func(string) string {
			return `{"repository":"owner/repo","base_ref":"main","objective":"review","idempotency_key":"new-task"}`
		}},
		{"start attempt", func(task, _ string) string { return "/v1/tasks/" + task + "/attempts" }, func(string) string { return `{"profile":"openai-primary"}` }},
		{"retry", func(task, _ string) string { return "/v1/tasks/" + task + "/retry" }, func(string) string { return `{"profile":"openai-primary"}` }},
		{"dispatch", func(task, _ string) string { return "/v1/tasks/" + task + "/dispatch" }, func(attempt string) string {
			return `{"attempt_id":"` + attempt + `","prompt":"run","validation_command":["go","test"]}`
		}},
		{"complete", func(task, attempt string) string { return "/v1/tasks/" + task + "/attempts/" + attempt + "/complete" }, func(string) string {
			return `{"validation_command":["go","test"]}`
		}},
		{"continuation", func(task, _ string) string { return "/v1/tasks/" + task + "/turns" }, func(attempt string) string {
			return `{"attempt_id":"` + attempt + `","body":"continue","idempotency_key":"turn-trailing"}`
		}},
		{"append message", func(task, _ string) string { return "/v1/tasks/" + task + "/messages" }, func(string) string { return `{"body":"note"}` }},
	}
	for _, route := range routes {
		for suffixName, suffix := range suffixes {
			t.Run(route.name+" "+suffixName, func(t *testing.T) {
				database, taskID, attemptID := continuationFixture(t)
				dispatcher := &fakeDispatcher{}
				completer := &fakeCompleter{}
				sender := &fakeAttemptMessageSender{}
				server := NewServerWithDispatcherCompletionReleaseAndMessageSender(database, dispatcher, completer, nil, sender)
				before := mutationFootprint(t, database, taskID)

				path := route.path(taskID, attemptID)
				recorder := httptest.NewRecorder()
				server.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, path, strings.NewReader(route.body(attemptID)+suffix)))

				if recorder.Code != http.StatusBadRequest {
					t.Fatalf("POST %s status=%d body=%s, want 400", path, recorder.Code, recorder.Body.String())
				}
				if after := mutationFootprint(t, database, taskID); after != before {
					t.Fatalf("state changed: before=%+v after=%+v", before, after)
				}
				if len(dispatcher.requests) != 0 || completer.input.TaskID != "" || len(sender.calls) != 0 {
					t.Fatalf("external submission happened: dispatches=%d completer=%+v sends=%d", len(dispatcher.requests), completer.input, len(sender.calls))
				}
			})
		}
	}
}

type footprint struct{ tasks, attempts, messages, events int }

func mutationFootprint(t *testing.T, database *store.Store, taskID string) footprint {
	t.Helper()
	ctx := context.Background()
	tasks, err := database.ListTasks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	attempts, err := database.ListAttempts(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	messages, err := database.ListTaskMessages(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	events, err := database.ListTaskEvents(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	return footprint{len(tasks), len(attempts), len(messages), len(events)}
}

// TestMutationRoutesStillAcceptCleanBodies guards the legitimate shapes: a
// single JSON value with trailing whitespace, and an empty body where the
// route allows one.
func TestMutationRoutesStillAcceptCleanBodies(t *testing.T) {
	database, taskID, attemptID := continuationFixture(t)
	server := NewServerWithDispatcherCompletionReleaseAndMessageSender(database, nil, nil, nil, &fakeAttemptMessageSender{})
	for _, tc := range []struct {
		path, body string
		status     int
	}{
		{"/v1/tasks", `{"repository":"owner/repo","base_ref":"main","objective":"ok","idempotency_key":"clean"}` + "\n\n  ", http.StatusCreated},
		{"/v1/tasks/" + taskID + "/messages", `{"body":"note"}` + "\n", http.StatusCreated},
		{"/v1/tasks/" + taskID + "/turns", `{"attempt_id":"` + attemptID + `","body":"go","idempotency_key":"clean-turn"}` + "\n", http.StatusAccepted},
		{"/v1/tasks/" + taskID + "/attempts", ``, http.StatusConflict},
	} {
		recorder := httptest.NewRecorder()
		server.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body)))
		if recorder.Code != tc.status {
			t.Fatalf("POST %s status=%d body=%s, want %d", tc.path, recorder.Code, recorder.Body.String(), tc.status)
		}
	}
}
