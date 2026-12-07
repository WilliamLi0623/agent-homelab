package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestUIBFFForwardsBoundCancellationRequest(t *testing.T) {
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != "POST" || r.URL.Path != "/v1/tasks/task-one/cancellations" {
			t.Errorf("wrong cancellation path %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(202)
		_, _ = w.Write([]byte(`{"task":{"id":"task-one"},"cancellation":{"id":"cancel-one","state":"REQUESTED"}}`))
	}))
	defer upstream.Close()
	config, err := loadUIConfig(func(name string) string {
		return map[string]string{"TASK_UI_CONTROLLER_URL": upstream.URL, "TASK_UI_AUTH_TOKEN": fixtureOperatorToken}[name]
	}, "", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/ui/api/tasks/task-one/cancellations", strings.NewReader(`{"expected_attempt_id":"attempt-one","idempotency_key":"cancel-key"}`))
	req.Header.Set("Authorization", "Bearer "+fixtureOperatorToken)
	w := httptest.NewRecorder()
	newUIHandler(config).ServeHTTP(w, req)
	if w.Code != 202 || calls != 1 {
		t.Fatalf("cancellation blocked: status=%d calls=%d", w.Code, calls)
	}
}
