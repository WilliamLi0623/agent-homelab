package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCreateTaskRejectsOptionInjectionBaseRef(t *testing.T) {
	t.Parallel()
	server := newTestServer(t)
	body, err := json.Marshal(map[string]string{
		"repository":      "WilliamLi0623/agent-homelab",
		"base_ref":        "--output=/tmp/pwn",
		"objective":       "test",
		"idempotency_key": "api-base-ref-inj-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/tasks", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s; want 400", rec.Code, rec.Body.String())
	}
}
