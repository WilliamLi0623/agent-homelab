package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/controllerauth"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

func d40Hash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func writeD40Principals(t *testing.T, hermesTok, otherTok, uiTok string) string {
	t.Helper()
	entries := []map[string]any{
		{"name": "hermes", "token_sha256": d40Hash(hermesTok), "scopes": []string{"read", "task-write", "attempt-write", "dispatch", "task-cancel"}},
		{"name": "other", "token_sha256": d40Hash(otherTok), "scopes": []string{"read", "task-write", "attempt-write", "task-cancel"}},
		{"name": "ui-reader", "token_sha256": d40Hash(uiTok), "scopes": []string{"read", "read-all"}},
	}
	raw, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "principals.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func apiCallWithToken(handler http.Handler, token, method, target string, body any) *httptest.ResponseRecorder {
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, target, &buf)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestPrincipalTaskOwnershipAndIdempotencyLookup(t *testing.T) {
	t.Parallel()
	db, err := store.Open(filepath.Join(t.TempDir(), "controller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	hermesTok := strings.Repeat("h", 43)
	otherTok := strings.Repeat("o", 43)
	uiTok := strings.Repeat("u", 43)

	auth, err := controllerauth.LoadPrincipalsFile(writeD40Principals(t, hermesTok, otherTok, uiTok))
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(db)
	if err := srv.EnableRequestAuth(auth, log.New(&bytes.Buffer{}, "", 0)); err != nil {
		t.Fatal(err)
	}

	// Hermes creates a task; other creates a separate task.
	rec := apiCallWithToken(srv, hermesTok, http.MethodPost, "/v1/tasks", map[string]string{
		"repository": "owner/repo", "base_ref": "main", "objective": "hermes goal", "idempotency_key": "hermes-card-1",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("hermes create = %d: %s", rec.Code, rec.Body.String())
	}
	var hermesResp createTaskResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &hermesResp)

	rec = apiCallWithToken(srv, otherTok, http.MethodPost, "/v1/tasks", map[string]string{
		"repository": "owner/repo", "base_ref": "main", "objective": "other goal", "idempotency_key": "other-card-1",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("other create = %d: %s", rec.Code, rec.Body.String())
	}
	var otherResp createTaskResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &otherResp)

	// Hermes can look up its own task by idempotency_key, but not other's task.
	rec = apiCallWithToken(srv, hermesTok, http.MethodGet, "/v1/tasks/by-idempotency-key?idempotency_key=hermes-card-1", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), hermesResp.Task.ID) {
		t.Fatalf("hermes lookup = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := apiCallWithToken(srv, hermesTok, http.MethodGet, "/v1/tasks/by-idempotency-key?idempotency_key=other-card-1", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("hermes foreign key lookup = %d, want 404", rec.Code)
	}
	if rec := apiCallWithToken(srv, hermesTok, http.MethodGet, "/v1/tasks/"+otherResp.Task.ID, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("hermes foreign get = %d, want 404", rec.Code)
	}
	if rec := apiCallWithToken(srv, hermesTok, http.MethodPost, "/v1/tasks/"+otherResp.Task.ID+"/cancel", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("hermes foreign cancel = %d, want 404", rec.Code)
	}
	if rec := apiCallWithToken(srv, hermesTok, http.MethodPost, "/v1/tasks/"+otherResp.Task.ID+"/attempts", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("hermes foreign start_attempt = %d, want 404", rec.Code)
	}

	// list_tasks for hermes only returns hermes's task.
	rec = apiCallWithToken(srv, hermesTok, http.MethodGet, "/v1/tasks", nil)
	var listed listTasksResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &listed)
	if len(listed.Tasks) != 1 || listed.Tasks[0].ID != hermesResp.Task.ID {
		t.Fatalf("hermes listed = %+v", listed.Tasks)
	}

	// ui-reader with read-all sees both tasks and can look up either by key, but cannot write.
	rec = apiCallWithToken(srv, uiTok, http.MethodGet, "/v1/tasks", nil)
	_ = json.Unmarshal(rec.Body.Bytes(), &listed)
	if len(listed.Tasks) != 2 {
		t.Fatalf("ui-reader listed = %d, want 2", len(listed.Tasks))
	}
	if rec := apiCallWithToken(srv, uiTok, http.MethodGet, "/v1/tasks/by-idempotency-key?idempotency_key=other-card-1", nil); rec.Code != http.StatusOK {
		t.Fatalf("ui-reader foreign lookup = %d, want 200", rec.Code)
	}
	if rec := apiCallWithToken(srv, uiTok, http.MethodPost, "/v1/tasks", map[string]string{
		"repository": "owner/repo", "base_ref": "main", "objective": "forbidden", "idempotency_key": "ui-k",
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("ui-reader create = %d, want 403", rec.Code)
	}

	//Verify foreign task state untouched in store.
	storedOther, err := db.GetTask(context.Background(), otherResp.Task.ID)
	if err != nil || storedOther.State != "RECEIVED" {
		t.Fatalf("foreign task modified: %+v %v", storedOther, err)
	}
}

func TestPrincipalRateLimitPreservesReadAndCancelHeadroom(t *testing.T) {
	t.Parallel()
	db, err := store.Open(filepath.Join(t.TempDir(), "controller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	hermesTok := strings.Repeat("h", 43)
	otherTok := strings.Repeat("o", 43)
	uiTok := strings.Repeat("u", 43)

	auth, err := controllerauth.LoadPrincipalsFile(writeD40Principals(t, hermesTok, otherTok, uiTok))
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(db)
	if err := srv.EnableRequestAuth(auth, log.New(&bytes.Buffer{}, "", 0)); err != nil {
		t.Fatal(err)
	}
	srv.EnablePrincipalRateLimits(PrincipalRateLimitConfig{
		ReadCancelRate:           10,
		ReadCancelBurst:          5,
		ReadCancelMaxInFlight:    4,
		WriteDispatchRate:        0.01,
		WriteDispatchBurst:       1,
		WriteDispatchMaxInFlight: 2,
	})

	// First write consumes hermes's write burst=1.
	first := apiCallWithToken(srv, hermesTok, http.MethodPost, "/v1/tasks", map[string]string{
		"repository": "owner/repo", "base_ref": "main", "objective": "g1", "idempotency_key": "k-1",
	})
	if first.Code != http.StatusCreated {
		t.Fatalf("first write = %d: %s", first.Code, first.Body.String())
	}
	var created createTaskResponse
	_ = json.Unmarshal(first.Body.Bytes(), &created)

	// Second write for hermes is throttled with 429 before DB effect.
	second := apiCallWithToken(srv, hermesTok, http.MethodPost, "/v1/tasks", map[string]string{
		"repository": "owner/repo", "base_ref": "main", "objective": "g2", "idempotency_key": "k-2",
	})
	if second.Code != http.StatusTooManyRequests {
		t.Fatalf("second write = %d, want 429", second.Code)
	}

	// Read and cancel still have independent headroom for hermes.
	if rec := apiCallWithToken(srv, hermesTok, http.MethodGet, "/v1/tasks/"+created.Task.ID, nil); rec.Code != http.StatusOK {
		t.Fatalf("read while write throttled = %d, want 200", rec.Code)
	}
	if rec := apiCallWithToken(srv, hermesTok, http.MethodPost, "/v1/tasks/"+created.Task.ID+"/cancel", nil); rec.Code != http.StatusOK {
		t.Fatalf("cancel while write throttled = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	// Other principal's write bucket is isolated from hermes.
	if rec := apiCallWithToken(srv, otherTok, http.MethodPost, "/v1/tasks", map[string]string{
		"repository": "owner/repo", "base_ref": "main", "objective": "other", "idempotency_key": "o-1",
	}); rec.Code != http.StatusCreated {
		t.Fatalf("other principal write = %d, want 201", rec.Code)
	}
}
