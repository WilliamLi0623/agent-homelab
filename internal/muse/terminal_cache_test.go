package muse

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestTerminalIsolatesCacheAndHomeOutsideWorkspace(t *testing.T) {
	t.Parallel()
	workspace := t.TempDir()
	terminal := NewTerminal(workspace)
	t.Cleanup(func() {
		if terminal.cacheRoot != "" {
			_ = os.RemoveAll(terminal.cacheRoot)
		}
	})

	var cmd string
	if runtime.GOOS == "windows" {
		cmd = "Set-Content -Path \"$env:GOCACHE\\probe.txt\" -Value cached; Write-Output $env:HOME"
	} else {
		cmd = "printf cached > \"$GOCACHE/probe.txt\" && printf cached > \"$HOME/.cache-marker\" && printf \"%s\" \"$HOME\""
	}
	res, err := terminal.Run(context.Background(), cmd)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if strings.Contains(strings.TrimSpace(res.Stdout), workspace) {
		t.Fatalf("terminal HOME inside workspace: got %q, workspace=%q", res.Stdout, workspace)
	}
	entries, err := os.ReadDir(workspace)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("workspace polluted with cache files: %v", entries)
	}
	if _, err := os.Stat(filepath.Join(terminal.cacheRoot, "cache", "go-build", "probe.txt")); err != nil {
		t.Fatalf("expected isolated GOCACHE file missing: %v", err)
	}
}

func TestSanitizeAndBuildWorkerPathRejectsUnsafeEntries(t *testing.T) {
	t.Parallel()
	got := BuildWorkerPath("/opt/codex-toolchains/dart-sdk/bin:/etc/passwd:/opt/codex-toolchains/../root:/opt/codex-toolchains/dart-sdk/bin")
	want := "/usr/local/bin:/usr/bin:/bin:/opt/codex-toolchains/dart-sdk/bin"
	if got != want {
		t.Fatalf("BuildWorkerPath() = %q, want %q", got, want)
	}
}
