//go:build linux

package main

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/sessionadmission"
)

func TestControllerProductionLifetimeLockSurvivesStoreClose(t *testing.T) {
	setControllerEnvironment(t) // clears every Controller variable, so first
	setRequestAuthTestEnvironment(t)
	t.Setenv("KUBERNETES_BASE_URL", "")
	t.Setenv("CODEX_SESSION_OPERATOR_TOKEN", "")
	path := filepath.Join(t.TempDir(), "controller.sqlite")
	_, closeStore, err := newHandlerFromEnvironmentWithInstanceLock(path, sessionadmission.AcquireInstanceLock, legacyControllerTestAssembly())
	if err != nil {
		t.Fatal(err)
	}
	closeStore()
	if _, _, err := newHandlerFromEnvironmentWithInstanceLock(path, sessionadmission.AcquireInstanceLock, legacyControllerTestAssembly()); !errors.Is(err, sessionadmission.ErrInstanceBusy) {
		t.Fatalf("second controller escaped lifetime lock after store close: %v", err)
	}
}
