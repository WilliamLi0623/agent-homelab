package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRequestAuthConfigurationRejectedBeforeSQLite(t *testing.T) {
	for _, mode := range []string{"", "off", "audit", "unknown"} {
		t.Run("mode-"+mode, func(t *testing.T) {
			t.Setenv("CODEX_CONTROLLER_PRINCIPALS_FILE", "")
			t.Setenv("CODEX_CONTROLLER_AUTH_MODE", mode)
			t.Setenv("CODEX_CONTROLLER_AUTH_EXEMPT_ROUTES", "")
			t.Setenv("CODEX_CONTROLLER_AUTH_EXEMPT_UNTIL", "")
			path := filepath.Join(t.TempDir(), "controller.sqlite")
			acquired := false
			_, closeStore, err := newHandlerFromEnvironmentWithLock(path, func(string) error { acquired = true; return nil }, legacyControllerTestAssembly())
			if closeStore != nil {
				closeStore()
			}
			if err == nil || !strings.Contains(err.Error(), "request authentication") {
				t.Errorf("expected request authentication error, got %v", err)
			}
			if acquired {
				t.Error("auth error reached lifetime lock")
			}
			if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
				t.Errorf("SQLite created before rejecting auth: %v", statErr)
			}
		})
	}
}

func setRequestAuthTestEnvironment(t *testing.T) string {
	t.Helper()
	token := strings.Repeat("controller-fixture-", 4)
	hash := sha256.Sum256([]byte(token))
	body, _ := json.Marshal([]any{map[string]any{"name": "test-controller", "token_sha256": hex.EncodeToString(hash[:]), "scopes": []string{"read"}}})
	path := filepath.Join(privateTempDir(t), "principals.json")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_CONTROLLER_PRINCIPALS_FILE", path)
	t.Setenv("CODEX_CONTROLLER_AUTH_MODE", "enforce")
	for _, key := range []string{"CODEX_CONTROLLER_AUTH_EXEMPT_ROUTES", "CODEX_CONTROLLER_AUTH_EXEMPT_UNTIL", "CODEX_CONTROLLER_AUTH_ALLOW_OPEN_UNTIL"} {
		t.Setenv(key, "")
	}
	return token
}
func TestRequestAuthEnvironmentFilesAndCollisionsBeforeSQLite(t *testing.T) {
	for _, tc := range []string{"missing-file", "bad-json", "wide-mode", "off", "audit", "unknown", "exempt-route", "exempt-until", "open-until", "routing-collision", "session-collision", "recovery-collision"} {
		t.Run(tc, func(t *testing.T) {
			token := setRequestAuthTestEnvironment(t)
			file := os.Getenv("CODEX_CONTROLLER_PRINCIPALS_FILE")
			switch tc {
			case "missing-file":
				t.Setenv("CODEX_CONTROLLER_PRINCIPALS_FILE", filepath.Join(t.TempDir(), "missing"))
			case "bad-json":
				if err := os.WriteFile(file, []byte("invalid"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "wide-mode":
				if err := os.Chmod(file, 0o644); err != nil {
					t.Fatal(err)
				}
			case "off", "audit", "unknown":
				t.Setenv("CODEX_CONTROLLER_AUTH_MODE", tc)
			case "exempt-route":
				t.Setenv("CODEX_CONTROLLER_AUTH_EXEMPT_ROUTES", "GET /v1/tasks")
			case "exempt-until":
				t.Setenv("CODEX_CONTROLLER_AUTH_EXEMPT_UNTIL", "2099-01-01T00:00:00Z")
			case "open-until":
				t.Setenv("CODEX_CONTROLLER_AUTH_ALLOW_OPEN_UNTIL", "2099-01-01T00:00:00Z")
			case "routing-collision":
				t.Setenv("CODEX_ROUTING_STATE_TOKEN", token)
			case "session-collision":
				t.Setenv("CODEX_SESSION_OPERATOR_TOKEN", token)
			case "recovery-collision":
				t.Setenv("CODEX_TASK_RECOVERY_OPERATOR_TOKEN", token)
			}
			path := filepath.Join(t.TempDir(), "controller.sqlite")
			acquired := false
			_, closeStore, err := newHandlerFromEnvironmentWithLock(path, func(string) error { acquired = true; return nil }, legacyControllerTestAssembly())
			if closeStore != nil {
				closeStore()
			}
			if err == nil || acquired {
				t.Fatalf("rejection after side effect: error=%v acquired=%v", err, acquired)
			}
			if strings.Contains(err.Error(), token) || strings.Contains(err.Error(), file) {
				t.Fatal("configuration error leaked sensitive value")
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatal("SQLite created")
			}
		})
	}
}
func TestRequestAuthMountedOnEveryEnvironmentHandler(t *testing.T) {
	for _, complete := range []bool{false, true} {
		t.Run(map[bool]string{false: "incomplete-environment", true: "complete-environment"}[complete], func(t *testing.T) {
			setControllerEnvironment(t)
			token := setRequestAuthTestEnvironment(t)
			if !complete {
				t.Setenv("KUBERNETES_BASE_URL", "")
			}
			t.Setenv("CODEX_CONTROLLER_AUTH_MODE", "") // file without mode implies enforce
			handler, closeStore, err := newHandlerFromEnvironmentWithLock(filepath.Join(t.TempDir(), "controller.sqlite"), func(string) error { return nil }, legacyControllerTestAssembly())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(closeStore)
			for _, authorized := range []bool{false, true} {
				r := httptest.NewRequest("GET", "/v1/tasks", nil)
				if authorized {
					r.Header.Set("Authorization", "Bearer "+token)
				}
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, r)
				want := 401
				if authorized {
					want = 200
				}
				if w.Code != want {
					t.Fatalf("authorized %v got %d", authorized, w.Code)
				}
			}
		})
	}
}

func TestRequestAuthInvalidSpecialConfigurationBeforeSQLite(t *testing.T) {
	for _, which := range []string{"short-session", "short-recovery", "duplicate-special"} {
		t.Run(which, func(t *testing.T) {
			setRequestAuthTestEnvironment(t)
			switch which {
			case "short-session":
				t.Setenv("CODEX_SESSION_OPERATOR_TOKEN", "short")
			case "short-recovery":
				t.Setenv("CODEX_TASK_RECOVERY_OPERATOR_TOKEN", "short")
			case "duplicate-special":
				token := strings.Repeat("special-fixture-", 4)
				t.Setenv("CODEX_SESSION_OPERATOR_TOKEN", token)
				t.Setenv("CODEX_TASK_RECOVERY_OPERATOR_TOKEN", token)
			}
			path := filepath.Join(t.TempDir(), "controller.sqlite")
			called := false
			_, closeStore, err := newHandlerFromEnvironmentWithLock(path, func(string) error { called = true; return nil }, legacyControllerTestAssembly())
			if closeStore != nil {
				closeStore()
			}
			if err == nil || called {
				t.Fatalf("invalid special configuration reached dependencies: %v", err)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatal("SQLite created")
			}
		})
	}
}

func TestRequestAuthRejectsInternalWhitespaceBeforeSQLite(t *testing.T) {
	for _, key := range []string{"CODEX_ROUTING_STATE_TOKEN", "CODEX_SESSION_OPERATOR_TOKEN", "CODEX_TASK_RECOVERY_OPERATOR_TOKEN"} {
		for _, separator := range []string{" ", "\t", "\n", "\r", "\x01", "\u00a0"} {
			t.Run(key+"/"+fmt.Sprintf("%q", separator), func(t *testing.T) {
				setRequestAuthTestEnvironment(t)
				t.Setenv(key, strings.Repeat("a", 32)+separator+strings.Repeat("b", 32))
				path := filepath.Join(t.TempDir(), "controller.sqlite")
				called := false
				_, closeStore, err := newHandlerFromEnvironmentWithLock(path, func(string) error { called = true; return nil }, legacyControllerTestAssembly())
				if closeStore != nil {
					closeStore()
				}
				if err == nil || called {
					t.Fatalf("unusable special token reached dependencies: %v", err)
				}
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatal("SQLite created")
				}
			})
		}
	}
}

func TestRequestAuthRawRoutingTokenRejectedBeforeSQLite(t *testing.T) {
	for _, token := range []string{"short", " " + strings.Repeat("r", 43), strings.Repeat("r", 43) + " ", strings.Repeat(" ", 43)} {
		t.Run("invalid-raw-routing-token", func(t *testing.T) {
			setRequestAuthTestEnvironment(t)
			t.Setenv("CODEX_ROUTING_STATE_TOKEN", token)
			path := filepath.Join(t.TempDir(), "controller.sqlite")
			acquired := false
			_, closeStore, err := newHandlerFromEnvironmentWithLock(path, func(string) error { acquired = true; return nil }, legacyControllerTestAssembly())
			if closeStore != nil {
				closeStore()
			}
			if err == nil || acquired {
				t.Fatalf("raw token validation reached lock: error=%v acquired=%v", err, acquired)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatal("SQLite created before raw-token rejection")
			}
		})
	}
}
