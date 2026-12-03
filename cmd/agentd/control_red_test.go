package main

import (
	"context"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestControlRejectsUnauthenticatedLegacyHealth(t *testing.T) {
	h := newHTTPHandler(newSession(&httpFakeRunner{}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/healthz", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated health status=%d, want401", w.Code)
	}
}

func TestControlStartupHelper(t *testing.T) {
	if os.Getenv("AGENTD_SYNTHETIC_STARTUP_HELPER") != "1" {
		return
	}
	flag.CommandLine = flag.NewFlagSet("agentd", flag.ExitOnError)
	os.Args = []string{"agentd", "--listen=127.0.0.1:0", "--codex=" + os.Getenv("SYNTHETIC_CODEX_PATH")}
	main()
}

func TestControlMissingAuthRefusesBeforeStartupEffects(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "version-effect")
	executable := filepath.Join(dir, "synthetic-codex")
	if err := os.WriteFile(executable, []byte("#!/bin/sh\nprintf invoked > \"$SYNTHETIC_EFFECT_PATH\"\nprintf 'codex 0.1.0\\n'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestControlStartupHelper$")
	cmd.Env = []string{"AGENTD_SYNTHETIC_STARTUP_HELPER=1", "HOMELAB_LEGACY_EXECUTABLE_UNFREEZE=owner-break-glass-retained-line", "SYNTHETIC_CODEX_PATH=" + executable, "SYNTHETIC_EFFECT_PATH=" + marker, "CODEX_ATTEMPT_ID=attempt-one", "CODEX_HOME=" + filepath.Join(dir, "attempt-one"), "CODEX_AGENTD_REQUEST={\"prompt\":\"must remain idle\"}"}
	_ = cmd.Run()
	if ctx.Err() != nil {
		t.Fatal("unauthenticated startup did not refuse promptly")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("HTTP startup invoked a process before authentication configuration")
	}
}
