package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRemoteControllerTypesIntakePausedRefusal(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		paused     bool
	}{
		{"typed refusal", "{\"error\":\"intake_paused\"}\n", http.StatusServiceUnavailable, true},
		{"other 503", `{"error":"dispatcher is not configured"}`, http.StatusServiceUnavailable, false},
		{"extra field", `{"error":"intake_paused","detail":"x"}`, http.StatusServiceUnavailable, false},
		{"wrong status", `{"error":"intake_paused"}`, http.StatusConflict, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer upstream.Close()
			client, err := NewRemoteController(upstream.URL, strings.Repeat("upstream-", 5))
			if err != nil {
				t.Fatal(err)
			}
			server, err := NewRemoteServer(client)
			if err != nil {
				t.Fatal(err)
			}
			for _, call := range []struct{ tool, args string }{
				{"submit_task", `{"repository":"owner/repo","base_ref":"main","objective":"change","idempotency_key":"k-1"}`},
				{"dispatch_task", `{"task_id":"task-a","attempt_id":"attempt-a","prompt":"p","validation_command":["true"]}`},
				{"retry_task", `{"task_id":"task-a"}`},
			} {
				_, err := server.CallTool(context.Background(), call.tool, json.RawMessage(call.args))
				if errors.Is(err, ErrIntakePaused) != tc.paused || err == nil {
					t.Fatalf("%s error = %v, want paused=%v", call.tool, err, tc.paused)
				}
				if tc.paused && toolErrorText(err) != "intake_paused: Controller intake is paused; nothing was recorded" {
					t.Fatalf("tool text = %q", toolErrorText(err))
				}
			}
			if calls != 3 {
				t.Fatalf("gateway retried a refused POST: calls=%d", calls)
			}
		})
	}
}
