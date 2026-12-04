package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRemoteCancellationPreservesIdentityOnNewEndpoint(t *testing.T) {
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != "POST" || r.URL.Path != "/v1/tasks/task-a/cancellations" {
			t.Errorf("unsafe cancellation endpoint: %s %s", r.Method, r.URL.Path)
		}
		var in map[string]string
		if json.NewDecoder(r.Body).Decode(&in) != nil || in["expected_attempt_id"] != "attempt-a" || in["idempotency_key"] != "cancel-a" || in["task_id"] != "" {
			t.Error("lost cancellation identity")
		}
		w.WriteHeader(202)
		_, _ = w.Write([]byte(`{"task":` + remoteTaskFixture + `,"cancellation":{"id":"cancel-id","task_id":"task-a","attempt_id":"attempt-a","outcome":"CANCELLED","state":"REQUESTED","cleanup_state":"PENDING","idempotency_key":"cancel-a"}}`))
	}))
	defer upstream.Close()
	client, err := NewRemoteController(upstream.URL, strings.Repeat("synthetic-", 5))
	if err != nil {
		t.Fatal(err)
	}
	result, err := client.CallTool(context.Background(), "cancel_task", json.RawMessage(`{"task_id":"task-a","expected_attempt_id":"attempt-a","idempotency_key":"cancel-a"}`))
	if err != nil || calls != 1 {
		t.Fatalf("bound cancellation not sent: calls=%d err=%v", calls, err)
	}
	if !result.(CancelTaskResult).Pending {
		t.Fatal("accepted request reported stopped")
	}
}
func TestCancellationToolDescribesExternalDestructiveEffect(t *testing.T) {
	for _, tool := range NewServer(nil).Tools() {
		if tool.Name == "cancel_task" {
			if !tool.Annotations.DestructiveHint || !tool.Annotations.OpenWorldHint || !tool.Annotations.IdempotentHint {
				t.Fatalf("cancellation hints hide external stop: %+v", tool.Annotations)
			}
		}
	}
}

func TestCancellationNeverFallsBackToLegacyEndpoint(t *testing.T) {
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if strings.HasSuffix(r.URL.Path, "/cancel") {
			t.Error("legacy endpoint called")
		}
		w.WriteHeader(404)
	}))
	defer upstream.Close()
	client, _ := NewRemoteController(upstream.URL, strings.Repeat("fixture-", 6))
	if _, err := client.CallTool(context.Background(), "cancel_task", json.RawMessage(`{"task_id":"task-a","expected_attempt_id":"attempt-a","idempotency_key":"key-a"}`)); err == nil || calls != 1 {
		t.Fatalf("missing new endpoint not refused: calls=%d err=%v", calls, err)
	}
}
func TestCancellationReplyMustMatchTargetAndHTTPState(t *testing.T) {
	valid := `{"id":"cancel-id","task_id":"task-a","attempt_id":"attempt-a","outcome":"CANCELLED","state":"REQUESTED","cleanup_state":"PENDING"}`
	for _, identity := range []string{`null`, strings.Replace(valid, "attempt-a", "different", 1), strings.Replace(valid, "task-a", "different", 1), strings.Replace(valid, "REQUESTED", "SETTLED", 1), strings.Replace(valid, "CANCELLED", "EXECUTION_FAILED", 1)} {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(202)
			_, _ = w.Write([]byte(`{"task":` + remoteTaskFixture + `,"cancellation":` + identity + `}`))
		}))
		client, _ := NewRemoteController(upstream.URL, strings.Repeat("fixture-", 6))
		if _, err := client.CallTool(context.Background(), "cancel_task", json.RawMessage(`{"task_id":"task-a","expected_attempt_id":"attempt-a","idempotency_key":"key-a"}`)); err == nil {
			t.Fatal("unbound cancellation response accepted")
		}
		upstream.Close()
	}
}
