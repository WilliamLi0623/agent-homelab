package muse

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

type ToolResult struct {
	ExitCode  int    `json:"exit_code"`
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr"`
	Truncated bool   `json:"truncated"`
}

type Terminal struct {
	Workspace      string
	Timeout        time.Duration
	MaxOutputBytes int
	MaxCommands    int
	mu             sync.Mutex
	commands       int
	cacheRoot      string
}

func NewTerminal(workspace string) *Terminal {
	return NewTerminalWithLimits(workspace, 2*time.Minute, 64*1024, 32)
}

func NewTerminalWithLimits(workspace string, timeout time.Duration, maxOutputBytes, maxCommands int) *Terminal {
	return &Terminal{Workspace: workspace, Timeout: timeout, MaxOutputBytes: maxOutputBytes, MaxCommands: maxCommands}
}

func (t *Terminal) Run(parent context.Context, command string) (ToolResult, error) {
	if t == nil || strings.TrimSpace(t.Workspace) == "" {
		return ToolResult{}, errors.New("terminal workspace is required")
	}
	if !isSafeTerminalCommand(command) {
		return ToolResult{}, fmt.Errorf("terminal command rejected: unsafe command")
	}
	t.mu.Lock()
	if t.MaxCommands > 0 && t.commands >= t.MaxCommands {
		t.mu.Unlock()
		return ToolResult{}, errors.New("terminal command limit reached")
	}
	t.commands++
	cacheRoot, cacheErr := t.ensureCacheRootLocked()
	t.mu.Unlock()
	if cacheErr != nil {
		return ToolResult{}, fmt.Errorf("prepare isolated terminal cache: %w", cacheErr)
	}

	ctx := parent
	cancel := func() {}
	if t.Timeout > 0 {
		ctx, cancel = context.WithTimeout(parent, t.Timeout)
	}
	defer cancel()
	cmd := terminalCommand(ctx, command)
	cmd.Dir = t.Workspace
	cmd.Env = safeTerminalEnvironment(t.Workspace, cacheRoot)
	stdout := &limitedBuffer{limit: t.MaxOutputBytes}
	stderr := &limitedBuffer{limit: t.MaxOutputBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err := cmd.Run()
	result := ToolResult{ExitCode: 0, Stdout: stdout.String(), Stderr: stderr.String(), Truncated: stdout.truncated || stderr.truncated}
	if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() >= 0 {
		result.ExitCode = cmd.ProcessState.ExitCode()
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return result, fmt.Errorf("terminal command timed out: %w", ctx.Err())
	}
	if err != nil {
		return result, fmt.Errorf("terminal command failed with exit code %d: %w", result.ExitCode, err)
	}
	return result, nil
}

func terminalCommand(ctx context.Context, command string) *exec.Cmd {
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(ctx, "powershell.exe", "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", command)
	} else {
		cmd = exec.CommandContext(ctx, "/bin/sh", "-c", command)
	}
	configureTerminalCommand(cmd)
	return cmd
}

func isSafeTerminalCommand(command string) bool {
	lower := strings.ToLower(strings.TrimSpace(command))
	if lower == "" {
		return false
	}
	for _, denied := range []string{
		"../", "..\\", "cd /", "cd ~/", " /etc", " /root", " /proc", " /sys", " /dev",
		"set-location c:\\", "get-content c:\\windows", "$env:codex_api_key", "$env:openai_api_key",
		"ssh ", "scp ", "rsync ", "curl ", "wget ", " nc ", "kubectl ", "proxmox", "pct ",
		"git push", "git remote add", "printenv", " env ", "export ", "codex_api_key", "openai_api_key",
	} {
		if strings.Contains(lower, denied) {
			return false
		}
	}
	return true
}

func (t *Terminal) ensureCacheRootLocked() (string, error) {
	if t.cacheRoot != "" {
		return t.cacheRoot, nil
	}
	root, err := os.MkdirTemp("", "codex-terminal-home-*")
	if err != nil {
		return "", err
	}
	for _, sub := range []string{"home", "cache/go-build", "pkg/mod", "go", "tmp"} {
		if err := os.MkdirAll(filepath.Join(root, sub), 0o700); err != nil {
			_ = os.RemoveAll(root)
			return "", err
		}
	}
	t.cacheRoot = root
	return root, nil
}

// SanitizeToolchainPaths returns only clean absolute POSIX bin paths strictly
// inside /opt/codex-toolchains/, ignoring invalid or relative entries.
func SanitizeToolchainPaths(raw string) []string {
	var valid []string
	seen := map[string]struct{}{}
	for _, entry := range strings.FieldsFunc(raw, func(r rune) bool { return r == ':' || r == ',' }) {
		p := strings.TrimSpace(entry)
		if p == "" || strings.ContainsAny(p, "\x00\r\n") {
			continue
		}
		clean := path.Clean(p)
		if clean != p || !strings.HasPrefix(clean, "/opt/codex-toolchains/") {
			continue
		}
		if _, ok := seen[clean]; ok {
			continue
		}
		seen[clean] = struct{}{}
		valid = append(valid, clean)
	}
	return valid
}

// BuildWorkerPath returns the deterministic container PATH extended with
// sanitized read-only host toolchain bin directories.
func BuildWorkerPath(rawToolchainPaths string) string {
	parts := append([]string{"/usr/local/bin", "/usr/bin", "/bin"}, SanitizeToolchainPaths(rawToolchainPaths)...)
	return strings.Join(parts, ":")
}

const defaultToolchainHostRoot = "/opt/codex-toolchains"

// PreparePubCache prepares a writable per-attempt PUB_CACHE directory and links
// read-only shared package caches (hosted, hosted-hashes, git) when present
// under /opt/codex-toolchains/pub-cache so offline `dart pub get --offline`
// can still write active_roots without mutating host storage or pubspec.lock.
func PreparePubCache(defaultPubCache string) string {
	return preparePubCacheFrom(defaultToolchainHostRoot, defaultPubCache)
}

func preparePubCacheFrom(toolchainRoot, defaultPubCache string) string {
	if defaultPubCache == "" {
		return ""
	}
	hostPubCache := filepath.Join(toolchainRoot, "pub-cache")
	info, err := os.Stat(hostPubCache)
	if err != nil || !info.IsDir() {
		return defaultPubCache
	}
	if err := os.MkdirAll(defaultPubCache, 0o755); err != nil {
		return defaultPubCache
	}
	for _, sub := range []string{"hosted", "hosted-hashes", "git"} {
		src := filepath.Join(hostPubCache, sub)
		if _, err := os.Stat(src); err != nil {
			continue
		}
		dst := filepath.Join(defaultPubCache, sub)
		if _, err := os.Lstat(dst); os.IsNotExist(err) {
			_ = os.Symlink(src, dst)
		}
	}
	return defaultPubCache
}

// ResolveFlutterRoot returns the read-only host Flutter SDK root when mounted
// under /opt/codex-toolchains/flutter, or "" when absent.
func ResolveFlutterRoot() string {
	return resolveFlutterRootFrom(defaultToolchainHostRoot)
}

func resolveFlutterRootFrom(toolchainRoot string) string {
	candidate := filepath.Join(toolchainRoot, "flutter")
	info, err := os.Stat(candidate)
	if err != nil || !info.IsDir() {
		return ""
	}
	return candidate
}

func safeTerminalEnvironment(workspace, cacheRoot string) []string {
	homeDir := filepath.Join(cacheRoot, "home")
	cacheDir := filepath.Join(cacheRoot, "cache")
	goCache := filepath.Join(cacheDir, "go-build")
	goModCache := filepath.Join(cacheRoot, "pkg", "mod")
	goPath := filepath.Join(cacheRoot, "go")
	tmpDir := filepath.Join(cacheRoot, "tmp")
	pubCache := PreparePubCache(filepath.Join(cacheDir, "pub-cache"))
	if runtime.GOOS == "windows" {
		values := []string{
			"Path=" + os.Getenv("Path"),
			"SystemRoot=" + os.Getenv("SystemRoot"),
			"TEMP=" + os.Getenv("TEMP"),
			"TMP=" + os.Getenv("TMP"),
			"USERPROFILE=" + homeDir,
			"HOME=" + homeDir,
			"XDG_CACHE_HOME=" + cacheDir,
			"GOCACHE=" + goCache,
			"GOMODCACHE=" + goModCache,
			"GOPATH=" + goPath,
			"GOTMPDIR=" + tmpDir,
			"PUB_CACHE=" + pubCache,
			"CODEX_WORKSPACE=" + workspace,
		}
		if flutterRoot := ResolveFlutterRoot(); flutterRoot != "" {
			values = append(values, "FLUTTER_ROOT="+flutterRoot)
		}
		return appendGitIdentity(values)
	}
	values := []string{
		"PATH=" + BuildWorkerPath(os.Getenv("CODEX_TOOLCHAIN_PATHS")),
		"HOME=" + homeDir,
		"XDG_CACHE_HOME=" + cacheDir,
		"GOCACHE=" + goCache,
		"GOMODCACHE=" + goModCache,
		"GOPATH=" + goPath,
		"GOTMPDIR=" + tmpDir,
		"TMPDIR=" + tmpDir,
		"PUB_CACHE=" + pubCache,
		"LANG=C",
		"CODEX_WORKSPACE=" + workspace,
	}
	if flutterRoot := ResolveFlutterRoot(); flutterRoot != "" {
		values = append(values, "FLUTTER_ROOT="+flutterRoot)
	}
	return appendGitIdentity(values)
}

func appendGitIdentity(values []string) []string {
	for _, entry := range os.Environ() {
		name, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		switch name {
		case "GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL":
			values = append(values, entry)
		}
	}
	return values
}

type limitedBuffer struct {
	bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedBuffer) Write(data []byte) (int, error) {
	if b.limit <= 0 {
		b.truncated = len(data) > 0
		return len(data), nil
	}
	remaining := b.limit - b.Len()
	if remaining <= 0 {
		b.truncated = len(data) > 0
		return len(data), nil
	}
	if len(data) > remaining {
		_, _ = b.Buffer.Write(data[:remaining])
		b.truncated = true
		return len(data), nil
	}
	return b.Buffer.Write(data)
}

func (b *limitedBuffer) ReadFrom(reader io.Reader) (int64, error) {
	chunk := make([]byte, 32*1024)
	var total int64
	for {
		n, err := reader.Read(chunk)
		if n > 0 {
			_, _ = b.Write(chunk[:n])
			total += int64(n)
		}
		if errors.Is(err, io.EOF) {
			return total, nil
		}
		if err != nil {
			return total, err
		}
	}
}

var _ io.Writer = (*limitedBuffer)(nil)
var _ io.ReaderFrom = (*limitedBuffer)(nil)
