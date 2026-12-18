package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestLoadUIConfigReadOnlyValidation(t *testing.T) {
	base := map[string]string{
		"TASK_UI_CONTROLLER_URL": "http://127.0.0.1:18080",
		"TASK_UI_AUTH_TOKEN":     strings.Repeat("u", 43),
	}
	getenv := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}
	cfg, err := loadUIConfig(getenv(base), "", "", "", "")
	if err != nil || cfg.ReadOnly {
		t.Fatalf("default ReadOnly = (%v, %v), want (false, nil)", cfg.ReadOnly, err)
	}

	ro := map[string]string{"TASK_UI_CONTROLLER_URL": base["TASK_UI_CONTROLLER_URL"], "TASK_UI_AUTH_TOKEN": base["TASK_UI_AUTH_TOKEN"], "TASK_UI_READ_ONLY": "true"}
	cfg, err = loadUIConfig(getenv(ro), "", "", "", "")
	if err != nil || !cfg.ReadOnly {
		t.Fatalf("TASK_UI_READ_ONLY=true = (%v, %v)", cfg.ReadOnly, err)
	}

	bad := map[string]string{"TASK_UI_CONTROLLER_URL": base["TASK_UI_CONTROLLER_URL"], "TASK_UI_AUTH_TOKEN": base["TASK_UI_AUTH_TOKEN"], "TASK_UI_READ_ONLY": "yes"}
	if _, err := loadUIConfig(getenv(bad), "", "", "", ""); err == nil {
		t.Fatal("accepted invalid TASK_UI_READ_ONLY value")
	}
}

func TestUIBFFReadOnlyModeBlocksMutationsAndProxiesDiffAndStatus(t *testing.T) {
	upstreamCalls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls++
		switch r.URL.Path {
		case "/v1/status":
			_, _ = w.Write([]byte(`{"controller":"ok","tasks":3,"intake_paused":false}`))
		case "/v1/tasks/task-1/attempts/att-1/diff":
			_, _ = w.Write([]byte(`{"task_id":"task-1","attempt_id":"att-1","custody_reference":"lc-1","branch":"refs/heads/codex/task-1/att-1","base_commit":"abc","commit_sha":"def","stat":" 1 file changed","diff":"+hello"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()
	parsed, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	tok := strings.Repeat("t", 43)
	handler := newUIHandler(uiConfig{ControllerURL: parsed, OperatorToken: tok, ReadOnly: true})

	// Mutating endpoints must fail closed before reaching Controller.
	for _, target := range []string{"/ui/api/tasks", "/ui/api/tasks/task-1/messages", "/ui/api/tasks/task-1/attempts", "/ui/api/tasks/task-1/turns", "/ui/api/tasks/task-1/cancellations", "/ui/api/tasks/task-1/retry"} {
		req := httptest.NewRequest(http.MethodPost, target, bytes.NewBufferString(`{}`))
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), readOnlyModeReason) {
			t.Fatalf("POST %s = %d %s, want 403 %s", target, rec.Code, rec.Body.String(), readOnlyModeReason)
		}
	}
	if upstreamCalls != 0 {
		t.Fatalf("read-only mutations reached upstream %d times", upstreamCalls)
	}

	// GET /ui/api/status exposes read_only: true.
	req := httptest.NewRequest(http.MethodGet, "/ui/api/status", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	var status map[string]any
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &status) != nil || status["read_only"] != true {
		t.Fatalf("GET /ui/api/status = %d %s", rec.Code, rec.Body.String())
	}

	// GET .../diff proxies cleanly.
	req = httptest.NewRequest(http.MethodGet, "/ui/api/tasks/task-1/attempts/att-1/diff", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "custody_reference") {
		t.Fatalf("GET .../diff = %d %s", rec.Code, rec.Body.String())
	}
}
