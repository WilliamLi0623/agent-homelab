package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"

	"github.com/WilliamLi0623/codex-homelab/internal/api"
	"github.com/WilliamLi0623/codex-homelab/internal/store"
)

func newControllerBackedBFF(t *testing.T, controllerURL string) http.Handler {
	t.Helper()
	parsed, err := url.Parse(controllerURL)
	if err != nil {
		t.Fatal(err)
	}
	return newUIHandler(uiConfig{ControllerURL: parsed, OperatorToken: "bff-operator-secret"})
}

func bffCall(t *testing.T, handler http.Handler, method, path string, body any) (int, map[string]any) {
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
	request := httptest.NewRequest(method, path, reader)
	request.Header.Set("Authorization", "Bearer bff-operator-secret")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	var decoded map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("decode %s %s BFF response: %v", method, path, err)
	}
	return recorder.Code, decoded
}

// TestBFFProxiesRetainedPathsAgainstSharedController proves the task console
// BFF proxies the retained normal paths to the same Controller the REST and
// MCP surfaces use, and never exposes recovery routes: reconcile attempts
// through the BFF stay 404 while create/list/get/cancel/retry work.
func TestBFFProxiesRetainedPathsAgainstSharedController(t *testing.T) {
	database, err := store.Open(filepath.Join(t.TempDir(), "controller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	controller := httptest.NewServer(api.NewServer(database))
	t.Cleanup(controller.Close)
	handler := newControllerBackedBFF(t, controller.URL)

	code, created := bffCall(t, handler, http.MethodPost, "/ui/api/tasks", map[string]string{
		"repository": "owner/repository", "base_ref": "main", "objective": "bff parity", "idempotency_key": "bff-1",
	})
	if code != http.StatusCreated {
		t.Fatalf("BFF create status = %d, %v", code, created)
	}
	task, _ := created["task"].(map[string]any)
	taskID, _ := task["id"].(string)
	if taskID == "" {
		t.Fatalf("BFF create response = %v", created)
	}
	if code, _ := bffCall(t, handler, http.MethodGet, "/ui/api/tasks", nil); code != http.StatusOK {
		t.Fatalf("BFF list status = %d", code)
	}
	if code, got := bffCall(t, handler, http.MethodGet, "/ui/api/tasks/"+taskID, nil); code != http.StatusOK {
		t.Fatalf("BFF get status = %d, %v", code, got)
	}
	if code, _ := bffCall(t, handler, http.MethodPost, "/ui/api/tasks/"+taskID+"/cancel", nil); code != http.StatusOK {
		t.Fatalf("BFF cancel status = %d", code)
	}
	if code, retried := bffCall(t, handler, http.MethodPost, "/ui/api/tasks/"+taskID+"/retry", nil); code != http.StatusCreated {
		t.Fatalf("BFF retry status = %d, %v", code, retried)
	}
	for _, path := range []string{
		"/ui/api/tasks/" + taskID + "/attempts/attempt-1/reconcile",
		"/ui/api/tasks/" + taskID + "/attempts/attempt-1/release/reconcile",
	} {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, path, bytes.NewReader([]byte(`{"outcome":"EXECUTION_FAILED"}`)))
		request.Header.Set("Authorization", "Bearer bff-operator-secret")
		handler.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusNotFound {
			t.Fatalf("BFF recovery path %s status = %d, want 404 (never exposed)", path, recorder.Code)
		}
	}
}
