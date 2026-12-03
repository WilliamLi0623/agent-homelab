package main

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/sessionadmission"
)

func TestControllerInstanceLockRefusesBeforeDatabaseOpen(t *testing.T) {
	setRequestAuthTestEnvironment(t)
	path := filepath.Join(t.TempDir(), "not-created.sqlite")
	_, _, err := newHandlerFromEnvironmentWithLock(path, func(got string) error {
		if got != path {
			t.Fatal("wrong database lock path")
		}
		return sessionadmission.ErrInstanceBusy
	}, legacyControllerTestAssembly())
	if !errors.Is(err, sessionadmission.ErrInstanceBusy) {
		t.Fatalf("startup=%v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("SQLite opened before lock: %v", err)
	}
}

// Route/environment unit tests do not validate a kernel lifetime lock. The
// real Linux primitive is exercised separately in sessionadmission tests.
func newTestHandlerFromEnvironment(t *testing.T, path string) (http.Handler, func(), error) {
	setRequestAuthTestEnvironment(t)
	return newHandlerFromEnvironmentWithLock(path, func(string) error { return nil }, legacyControllerTestAssembly())
}

// Existing authentication/Session assembly tests use an explicit in-process
// archival backend; the real executable never selects these dependencies.
func legacyControllerTestAssembly() controllerAssemblyOptions {
	return controllerAssemblyOptions{allowUnavailable: true, prepare: func(string, *environmentConfig) (*preparedExecution, error) {
		return &preparedExecution{archivalForTest: true}, nil
	}}
}
