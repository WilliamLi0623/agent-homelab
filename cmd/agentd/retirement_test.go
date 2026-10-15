package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Exercise the compiled entry point, not the retained handler/config helpers.
// The unguarded fixtures cannot contact infrastructure: Controller has an invalid
// listen address, and agentd has no Codex executable or workspace to prepare.
func TestLegacyExecutableRetirement(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "agentd.exe")
	buildCtx, cancelBuild := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancelBuild()
	if output, err := exec.CommandContext(buildCtx, "go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build entry point: %v\n%s", err, output)
	}

	const optIn = "HOMELAB_LEGACY_EXECUTABLE_UNFREEZE"
	const allowed = "owner-break-glass-retained-line"
	const refusal = "agentd is retired and frozen; refusing to run. See docs/migration/frozen-audit-disposition-2026-10-14.md.\n"
	for _, tc := range []struct {
		name  string
		value string
		set   bool
	}{
		{name: "unset"},
		{name: "empty", set: true},
		{name: "one", value: "1", set: true},
		{name: "true", value: "true", set: true},
		{name: "wrong", value: "not-authorized", set: true},
		{name: "case", value: strings.ToUpper(allowed), set: true},
		{name: "leading-space", value: " " + allowed, set: true},
		{name: "trailing-newline", value: allowed + "\n", set: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, mode := range []string{"startup", "help", "unknown-flag"} {
				t.Run(mode, func(t *testing.T) {
					state := t.TempDir()
					args := []string{"-listen=127.0.0.1:0", "-codex=" + filepath.Join(state, "absent-codex")}
					env := []string{
						"HOME=" + state, "USERPROFILE=" + state,
						"CODEX_HOME=" + filepath.Join(state, "attempt-retired"),
						"CODEX_ATTEMPT_ID=attempt-retired",
						"CODEX_CLI_VERSION=synthetic-test-version",
						"CODEX_MODEL=openai-primary",
						"CODEX_WIRE_API=responses",
						"CODEX_OPENAI_BASE_URL=https://example.invalid/v1",
					}
					if mode == "help" {
						args = []string{"-help"}
					} else if mode == "unknown-flag" {
						args = []string{"-not-a-legacy-flag"}
					}
					if tc.set {
						env = append(env, optIn+"="+tc.value)
					}
					ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer cancel()
					cmd := exec.CommandContext(ctx, binary, args...)
					cmd.Dir, cmd.Env = state, env // Never inherit credentials or an opt-in.
					var stdout, stderr bytes.Buffer
					cmd.Stdout, cmd.Stderr = &stdout, &stderr
					err := cmd.Run()
					var exitErr *exec.ExitError
					if ctx.Err() != nil || !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
						t.Errorf("exit = %v (deadline %v), want retirement exit 1", err, ctx.Err())
					}
					if stdout.Len() != 0 || stderr.String() != refusal {
						t.Errorf("stdout = %q, stderr = %q; want only retirement refusal", stdout.String(), stderr.String())
					}
					entries, err := os.ReadDir(state)
					if err != nil {
						t.Fatal(err)
					}
					if len(entries) != 0 {
						t.Errorf("retired executable touched store/config/work directory: %v", entries)
					}
				})
			}
		})
	}

	// Help proves the exact opt-in passes the guard without starting legacy work.
	t.Run("exact-opt-in-help", func(t *testing.T) {
		state := t.TempDir()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, binary, "-help")
		cmd.Dir, cmd.Env = state, []string{optIn + "=" + allowed, "HOME=" + state, "USERPROFILE=" + state}
		output, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(output), "Usage of ") || strings.Contains(string(output), "retired") {
			t.Fatalf("opt-in help: %v, output = %q", err, output)
		}
	})
}
