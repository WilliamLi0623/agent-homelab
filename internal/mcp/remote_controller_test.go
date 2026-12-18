package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const remoteTaskFixture = `{"id":"task-a","repository":"owner/repo","base_ref":"main","objective":"change","execution_class":"dedicated-lxc","state":"PLANNED"}`

func TestRemoteControllerRoutesEveryToolWithoutLocalState(t *testing.T) {
	for _, tc := range []struct {
		tool, arguments, method, path, reply string
		status                               int
	}{
		{"submit_task", `{"repository":"owner/repo","base_ref":"main","objective":"change","idempotency_key":"create-1"}`, "POST", "/v1/tasks", `{"task":` + remoteTaskFixture + `,"idempotency_key":"create-1"}`, 201},
		{"list_tasks", `{}`, "GET", "/v1/tasks", `{"tasks":[` + remoteTaskFixture + `]}`, 200},
		{"get_task", `{"task_id":"task-a"}`, "GET", "/v1/tasks/task-a", `{"task":` + remoteTaskFixture + `}`, 200},
		{"start_attempt", `{"task_id":"task-a","profile":"worker"}`, "POST", "/v1/tasks/task-a/attempts", `{"task":` + remoteTaskFixture + `,"attempt":{"id":"attempt-a","number":1,"model_profile":"worker","state":"CREATED"}}`, 201},
		{"retry_task", `{"task_id":"task-a"}`, "POST", "/v1/tasks/task-a/retry", `{"task":` + remoteTaskFixture + `,"attempt":{"id":"attempt-b","number":2,"model_profile":"worker","state":"CREATED"}}`, 201},
		{"send_message", `{"task_id":"task-a","body":"hello"}`, "POST", "/v1/tasks/task-a/messages", `{"id":"message-a","task_id":"task-a","role":"user","created_at":"2026-11-10T00:00:00Z"}`, 201},
		{"continue_task", `{"task_id":"task-a","attempt_id":"attempt-a","body":"continue","idempotency_key":"same-key"}`, "POST", "/v1/tasks/task-a/turns", `{"id":"turn-a","task_id":"task-a","attempt_id":"attempt-a","idempotency_key":"same-key","state":"DELIVERED"}`, 202},
		{"cancel_task", `{"task_id":"task-a"}`, "POST", "/v1/tasks/task-a/cancellations", `{"task":` + remoteTaskFixture + `,"cancellation":{"id":"cancel-a","task_id":"task-a","outcome":"CANCELLED","state":"REQUESTED","cleanup_state":"PENDING"}}`, 202},
		{"get_task_events", `{"task_id":"task-a"}`, "GET", "/v1/tasks/task-a/events", `{"events":[{"id":"event-a","type":"task.created","created_at":"2026-11-10T00:00:00Z","payload":"do-not-forward"}]}`, 200},
		{"dispatch_task", `{"task_id":"task-a","attempt_id":"attempt-a","prompt":"change","validation_command":["git","diff","--check"]}`, "POST", "/v1/tasks/task-a/dispatch", `{"task_id":"task-a","attempt_id":"attempt-a","claim_id":"claim-a","vmid":3001,"job_id":"job-a","state":"PENDING"}`, 202},
		{"dispatch_task_workflow_default", `{"task_id":"task-a","attempt_id":"attempt-a","prompt":"change"}`, "POST", "/v1/tasks/task-a/dispatch", `{"task_id":"task-a","attempt_id":"attempt-a","claim_id":"claim-a","vmid":3001,"job_id":"job-a","state":"PENDING"}`, 202},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			toolName := tc.tool
			if toolName == "dispatch_task_workflow_default" {
				toolName = "dispatch_task"
			}
			calls := 0
			token := strings.Repeat("upstream-", 5)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.Method != tc.method || r.URL.Path != tc.path || r.Header.Get("Authorization") != "Bearer "+token {
					t.Errorf("wrong upstream binding: %s %s", r.Method, r.URL.Path)
				}
				if tc.tool == "continue_task" {
					var body map[string]string
					if json.NewDecoder(r.Body).Decode(&body) != nil || body["idempotency_key"] != "same-key" || body["task_id"] != "" {
						t.Error("continuation identity changed or introduced a second ledger key")
					}
				}
				if tc.tool == "dispatch_task_workflow_default" {
					var body map[string]any
					if json.NewDecoder(r.Body).Decode(&body) != nil {
						t.Error("invalid dispatch json body")
					}
					if _, exists := body["validation_command"]; exists {
						t.Errorf("expected validation_command to be omitted when resolved by workflow contract: %+v", body)
					}
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.reply))
			}))
			defer upstream.Close()
			client, err := NewRemoteController(upstream.URL, token)
			if err != nil {
				t.Fatal(err)
			}
			server, err := NewRemoteServer(client)
			if err != nil || server.store != nil {
				t.Fatalf("remote server acquired local state: %v", err)
			}
			result, err := server.CallTool(context.Background(), toolName, json.RawMessage(tc.arguments))
			if err != nil || calls != 1 {
				t.Fatalf("proxy call: calls=%d err=%v", calls, err)
			}
			encoded, _ := json.Marshal(result)
			if strings.Contains(string(encoded), "do-not-forward") || strings.Contains(string(encoded), token) {
				t.Fatal("proxy disclosed nonpublic response fields or credentials")
			}
			if tc.tool == "cancel_task" && !result.(CancelTaskResult).Pending {
				t.Fatal("asynchronous cancellation reported as completed")
			}
		})
	}
}

func TestRemoteControllerRefusesRedirectAndBadReplies(t *testing.T) {
	token := strings.Repeat("upstream-", 5)
	for _, response := range []string{
		`{"task":` + remoteTaskFixture + `} {"extra":true}`,
		`{"task":` + remoteTaskFixture + `,"Task":` + remoteTaskFixture + `}`,
		`{"task":` + strings.Replace(remoteTaskFixture, "task-a", "task-other", 1) + `}`,
		`{"task":null}`,
		strings.Repeat(" ", remoteReplyLimit+1) + `{}`,
	} {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(response)) }))
		client, err := NewRemoteController(upstream.URL, token)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.CallTool(context.Background(), "get_task", json.RawMessage(`{"task_id":"task-a"}`)); err == nil {
			t.Fatal("accepted unbound, ambiguous or oversized response")
		}
		upstream.Close()
	}
	for _, status := range []int{301, 302, 303, 307, 308} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			originCalls, targetCalls := 0, 0
			target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { targetCalls++ }))
			defer target.Close()
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { originCalls++; http.Redirect(w, r, target.URL, status) }))
			defer origin.Close()
			client, _ := NewRemoteController(origin.URL, token)
			client.client.CheckRedirect = func(*http.Request, []*http.Request) error { t.Error("caller redirect hook was used"); return nil }
			_, err := client.CallTool(context.Background(), "cancel_task", json.RawMessage(`{"task_id":"task-a"}`))
			if err == nil || originCalls != 1 || targetCalls != 0 {
				t.Fatalf("redirect/replay: origin=%d target=%d err=%v", originCalls, targetCalls, err)
			}
		})
	}
}

func TestRemoteControllerRejectsBadArgumentsBeforeHTTP(t *testing.T) {
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls++ }))
	defer upstream.Close()
	client, _ := NewRemoteController(upstream.URL, strings.Repeat("upstream-", 5))
	for _, raw := range []string{`null`, `{}`, `{"task_id":".."}`, `{"task_id":"task/other"}`, `{"task_id":"task-a","Task_ID":"task-b"}`, `{"task_id":"task-a","extra":true}`, `{"task_id":"task-a"} {}`} {
		if _, err := client.CallTool(context.Background(), "cancel_task", json.RawMessage(raw)); err == nil {
			t.Fatal("bad arguments accepted")
		}
	}
	for _, key := range []string{" key", "key ", "key\n", "\tkey"} {
		raw, _ := json.Marshal(continueTaskArguments{TaskID: "task-a", AttemptID: "attempt-a", Body: "continue", IdempotencyKey: key})
		if _, err := client.CallTool(context.Background(), "continue_task", raw); err == nil {
			t.Fatal("noncanonical continuation key accepted")
		}
	}
	if calls != 0 {
		t.Fatalf("invalid arguments reached Controller: %d", calls)
	}
}

func TestRemoteControllerPreservesContinuationUnknownAndRefusal(t *testing.T) {
	for _, state := range []string{"UNKNOWN", "REJECTED"} {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			status := http.StatusAccepted
			if state == "REJECTED" {
				status = http.StatusConflict
			}
			w.WriteHeader(status)
			_, _ = fmt.Fprintf(w, `{"id":"turn-a","task_id":"task-a","attempt_id":"attempt-a","idempotency_key":"key-a","state":%q,"error_summary":"untrusted-private-detail"}`, state)
		}))
		client, _ := NewRemoteController(upstream.URL, strings.Repeat("upstream-", 5))
		result, err := client.CallTool(context.Background(), "continue_task", json.RawMessage(`{"task_id":"task-a","attempt_id":"attempt-a","body":"continue","idempotency_key":"key-a"}`))
		if err != nil || result.(ContinueTaskResult).State != state || strings.Contains(result.(ContinueTaskResult).ErrorSummary, "untrusted-private-detail") {
			t.Fatalf("continuation outcome lost or disclosed: %v %v", result, err)
		}
		upstream.Close()
	}
}

func TestRemoteControllerConfiguration(t *testing.T) {
	for _, endpoint := range []string{"", "http://example.invalid", "https://user:secret@example.invalid", "https://example.invalid?q=secret", "https://example.invalid/#fragment"} {
		if _, err := NewRemoteController(endpoint, strings.Repeat("upstream-", 5)); err == nil {
			t.Fatal("unsafe endpoint accepted")
		}
	}
	for _, token := range []string{"", "short", strings.Repeat("a", 32) + " ", strings.Repeat("=", 32), strings.Repeat("a", 16) + "=" + strings.Repeat("a", 16)} {
		if _, err := NewRemoteController("http://127.0.0.1:18080", token); err == nil {
			t.Fatal("invalid service token accepted")
		}
	}
}
