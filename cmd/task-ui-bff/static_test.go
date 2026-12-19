package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestUIBFFServesOptionalStaticDirectoryWithoutExposingAPIToken(t *testing.T) {
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "index.html"), []byte("<title>Codex task console</title>"), 0o644); err != nil {
		t.Fatalf("write static fixture: %v", err)
	}
	config, err := loadUIConfig(func(name string) string {
		return map[string]string{"TASK_UI_CONTROLLER_URL": "http://127.0.0.1:18080", "TASK_UI_AUTH_TOKEN": fixtureOperatorToken}[name]
	}, "", "", "", "", directory)
	if err != nil {
		t.Fatalf("loadUIConfig() error = %v", err)
	}
	response := httptest.NewRecorder()
	newUIHandler(config).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/", nil))
	if response.Code != http.StatusOK || response.Body.String() != "<title>Codex task console</title>" {
		t.Fatalf("static response = %d %q, want fixture", response.Code, response.Body.String())
	}
	if got := response.Header().Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("index Cache-Control = %q, want no-cache", got)
	}
	if got := response.Header().Get("Permissions-Policy"); got != "camera=(), microphone=(), geolocation=()" {
		t.Fatalf("Permissions-Policy = %q", got)
	}
	if got := response.Header().Get("Cross-Origin-Opener-Policy"); got != "same-origin" {
		t.Fatalf("Cross-Origin-Opener-Policy = %q, want same-origin", got)
	}

	if err := os.MkdirAll(filepath.Join(directory, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "assets", "app-abc123.js"), []byte("console.log(1)"), 0o644); err != nil {
		t.Fatal(err)
	}
	assetResp := httptest.NewRecorder()
	newUIHandler(config).ServeHTTP(assetResp, httptest.NewRequest(http.MethodGet, "/assets/app-abc123.js", nil))
	if assetResp.Code != http.StatusOK {
		t.Fatalf("asset status = %d", assetResp.Code)
	}
	if got := assetResp.Header().Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Fatalf("asset Cache-Control = %q, want immutable", got)
	}

	missingResp := httptest.NewRecorder()
	newUIHandler(config).ServeHTTP(missingResp, httptest.NewRequest(http.MethodGet, "/assets/does-not-exist.js", nil))
	if missingResp.Code != http.StatusNotFound {
		t.Fatalf("missing asset status = %d, want 404", missingResp.Code)
	}
	if got := missingResp.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("missing asset Cache-Control = %q, want no-store", got)
	}
}
