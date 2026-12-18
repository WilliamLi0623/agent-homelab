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

func TestPreparePubCacheAndResolveFlutterRoot(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	absentDefault := filepath.Join(t.TempDir(), "pub-cache")
	if got := preparePubCacheFrom(root, absentDefault); got != absentDefault {
		t.Fatalf("absent preparePubCacheFrom() = %q, want %q", got, absentDefault)
	}
	if _, err := os.Stat(absentDefault); !os.IsNotExist(err) {
		t.Fatalf("absent host pub-cache should not create default dir, stat err = %v", err)
	}
	if got := resolveFlutterRootFrom(root); got != "" {
		t.Fatalf("absent resolveFlutterRootFrom() = %q, want empty", got)
	}

	hostPub := filepath.Join(root, "pub-cache")
	for _, sub := range []string{"hosted", "hosted-hashes"} {
		if err := os.MkdirAll(filepath.Join(hostPub, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	flutterDir := filepath.Join(root, "flutter")
	if err := os.MkdirAll(flutterDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := resolveFlutterRootFrom(root); got != flutterDir {
		t.Fatalf("present resolveFlutterRootFrom() = %q, want %q", got, flutterDir)
	}

	writable := filepath.Join(t.TempDir(), "pub-cache")
	got := preparePubCacheFrom(root, writable)
	if got != writable {
		t.Fatalf("preparePubCacheFrom() = %q, want %q", got, writable)
	}
	for _, sub := range []string{"hosted", "hosted-hashes"} {
		target, err := os.Readlink(filepath.Join(writable, sub))
		if err != nil {
			if runtime.GOOS == "windows" {
				t.Skipf("symlink creation unavailable on Windows without privilege: %v", err)
			}
			t.Fatalf("Readlink(%s) error = %v", sub, err)
		}
		if target != filepath.Join(hostPub, sub) {
			t.Fatalf("Readlink(%s) = %q, want %q", sub, target, filepath.Join(hostPub, sub))
		}
	}
}
