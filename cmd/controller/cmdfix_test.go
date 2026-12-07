package main

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"testing"
)

// TestMain removes every Controller variable inherited from the shell before
// any test runs. Tests then set only what they need (t.Setenv restores the
// cleared state afterwards), so an ambient value such as KUEUE_QUEUE_NAME
// cannot change an outcome; clearControllerEnvironment repeats this per test.
func TestMain(m *testing.M) {
	for _, name := range controllerEnvironmentVariables {
		_ = os.Unsetenv(name)
	}
	os.Exit(m.Run())
}

// F5: every variable the package reads is in controllerEnvironmentVariables,
// so clearControllerEnvironment keeps tests hermetic against the shell.
func TestControllerEnvironmentVariableListIsComplete(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, name := range controllerEnvironmentVariables {
		listed[name] = true
	}
	pattern := regexp.MustCompile(`"((?:PROXMOX|KUBERNETES|KUEUE|SESSION|CODEX|HOMELAB)_[A-Z0-9_]+)"`)
	var missing []string
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range pattern.FindAllStringSubmatch(string(data), -1) {
			if !listed[match[1]] {
				missing = append(missing, match[1])
			}
		}
	}
	sort.Strings(missing)
	if len(missing) != 0 {
		t.Fatalf("variables read but not cleared for tests: %v", missing)
	}
}

func TestClearControllerEnvironmentResetsAmbientValues(t *testing.T) {
	t.Setenv("KUEUE_QUEUE_NAME", "q")
	t.Setenv("CODEX_MODEL", "x")
	clearControllerEnvironment(t)
	for _, name := range controllerEnvironmentVariables {
		if os.Getenv(name) != "" {
			t.Fatalf("%s survived clearControllerEnvironment", name)
		}
	}
	// The ambient-variable regression: one stray variable must not change
	// the outcome of the standard fixture.
	t.Setenv("KUEUE_QUEUE_NAME", "q")
	setControllerEnvironment(t)
	if _, err := loadEnvironmentConfig(); err != nil {
		t.Fatalf("standard fixture under ambient KUEUE_QUEUE_NAME: %v", err)
	}
}

// F3: bearer tokens never travel over cleartext HTTP to a non-loopback host.
func TestLoadEnvironmentConfigRefusesCleartextNonLoopbackPlatformURLs(t *testing.T) {
	for _, name := range []string{"PROXMOX_BASE_URL", "KUBERNETES_BASE_URL"} {
		for _, value := range []string{"http://pve-node.example.invalid:8006", "http://192.0.2.10:6443", "HTTP://192.0.2.10", "http://localhost.example.invalid"} {
			t.Run(name+"/"+value, func(t *testing.T) {
				setControllerEnvironment(t)
				t.Setenv(name, value)
				_, err := loadEnvironmentConfig()
				if err == nil || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "https") {
					t.Fatalf("cleartext %s accepted or unnamed: %v", name, err)
				}
				if strings.Contains(err.Error(), "192.0.2.10") || strings.Contains(err.Error(), "example.invalid") {
					t.Fatalf("refusal echoed the URL: %v", err)
				}
			})
		}
	}
}

func TestLoadEnvironmentConfigAcceptsHTTPSAndLoopbackHTTP(t *testing.T) {
	for _, value := range []string{"https://pve-node.example.invalid:8006", "http://127.0.0.1:8006", "http://127.8.9.10", "http://localhost:6443", "http://LOCALHOST", "http://[::1]:8006"} {
		t.Run(value, func(t *testing.T) {
			setControllerEnvironment(t)
			t.Setenv("PROXMOX_BASE_URL", value)
			t.Setenv("KUBERNETES_BASE_URL", value)
			if _, err := loadEnvironmentConfig(); err != nil {
				t.Fatalf("%s refused: %v", value, err)
			}
		})
	}
}

// F2: the principals file meets the execution configuration's file standard,
// and the refusal names the check without the path.
func TestRequestAuthRefusesUntrustedPrincipalsFileNamingTheCheck(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("owned-file checks are Linux-only")
	}
	for name, tc := range map[string]struct {
		mutate func(t *testing.T, path string) string
		want   string
	}{
		"group-readable": {func(t *testing.T, p string) string { chmod(t, p, 0o640); return p }, "mode must be exactly 0600"},
		"group-writable": {func(t *testing.T, p string) string { chmod(t, p, 0o620); return p }, "mode must be exactly 0600"},
		"world-readable": {func(t *testing.T, p string) string { chmod(t, p, 0o644); return p }, "mode must be exactly 0600"},
		"second-link": {func(t *testing.T, p string) string {
			if err := os.Link(p, p+".second"); err != nil {
				t.Fatal(err)
			}
			return p
		}, "exactly one link"},
		"final-symlink": {func(t *testing.T, p string) string {
			link := p + ".link"
			if err := os.Symlink(p, link); err != nil {
				t.Fatal(err)
			}
			return link
		}, "final path component is a symlink"},
		"parent-symlink": {func(t *testing.T, p string) string {
			alias := filepath.Join(privateTempDir(t), "alias")
			if err := os.Symlink(filepath.Dir(p), alias); err != nil {
				t.Fatal(err)
			}
			return filepath.Join(alias, filepath.Base(p))
		}, "parent directory is a symlink"},
		"missing": {func(t *testing.T, p string) string { return p + ".missing" }, "file is missing"},
		"empty": {func(t *testing.T, p string) string {
			if err := os.WriteFile(p, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			return p
		}, "size"},
		"relative": {func(t *testing.T, p string) string { return "principals.json" }, "absolute"},
	} {
		t.Run(name, func(t *testing.T) {
			setRequestAuthTestEnvironment(t)
			path := tc.mutate(t, os.Getenv("CODEX_CONTROLLER_PRINCIPALS_FILE"))
			t.Setenv("CODEX_CONTROLLER_PRINCIPALS_FILE", path)
			_, err := requestAuthFromEnvironment()
			if err == nil {
				t.Fatal("untrusted principals file accepted")
			}
			if !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), filepath.Dir(path)) {
				t.Fatalf("refusal = %q, want check %q and no path", err, tc.want)
			}
		})
	}
}

func TestRequestAuthAcceptsPrivatePrincipalsFile(t *testing.T) {
	setRequestAuthTestEnvironment(t)
	if _, err := requestAuthFromEnvironment(); err != nil {
		t.Fatalf("0600 principals file owned by the process uid refused: %v", err)
	}
}

func TestOwnedFileRefusalReasonNamesOwner(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("owned-file checks are Linux-only")
	}
	path := filepath.Join(privateTempDir(t), "file.json")
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ownedFileRefusalReason(path, uint32(os.Geteuid())+1, 64<<10); !strings.Contains(got, "owner") {
		t.Fatalf("wrong-owner reason = %q", got)
	}
	if got := ownedFileRefusalReason(path, 0, 1); os.Geteuid() != 0 && !strings.Contains(got, "owner") {
		t.Fatalf("root-owner reason = %q", got)
	}
}

// F7: settings the Controller accepts but ignores produce a startup WARNING.
func TestStartupConfigurationWarnings(t *testing.T) {
	for name, tc := range map[string]struct {
		env        map[string]string
		bootstrap  bool
		controlled bool
		want       string
	}{
		"partial-pin-without-bootstrap":  {map[string]string{"CODEX_SESSION_THREAD_MODEL": "model-a"}, false, true, "CODEX_SESSION_THREAD_"},
		"complete-pin-without-bootstrap": {map[string]string{"CODEX_SESSION_THREAD_MODEL": "m", "CODEX_SESSION_THREAD_MODEL_PROVIDER": "p", "CODEX_SESSION_THREAD_EFFORT": "e"}, false, true, "CODEX_SESSION_THREAD_"},
		"pin-without-operator-token":     {map[string]string{"CODEX_SESSION_THREAD_MODEL": "m", "CODEX_SESSION_THREAD_MODEL_PROVIDER": "p", "CODEX_SESSION_THREAD_EFFORT": "e"}, true, true, "CODEX_SESSION_OPERATOR_TOKEN"},
		"legacy-model-group":             {map[string]string{"CODEX_MODEL": "glm-5.3-flash"}, false, true, "CODEX_MODEL"},
		"legacy-model-secret":            {map[string]string{"CODEX_MODEL_SECRET_NAME": "s"}, false, true, "CODEX_MODEL_SECRET_NAME"},
		"openai-route-in-fixed-mode":     {map[string]string{"CODEX_CONTROLLER_WORKER_MODEL": "glm-5.3-flash", "CODEX_OPENAI_ROUTE_SECRET_NAME": "s"}, false, true, "CODEX_OPENAI_ROUTE_"},
	} {
		t.Run(name, func(t *testing.T) {
			clearControllerEnvironment(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			warnings := startupConfigurationWarnings(tc.bootstrap, tc.controlled)
			joined := strings.Join(warnings, "\n")
			if len(warnings) == 0 || !strings.Contains(joined, tc.want) {
				t.Fatalf("warnings = %q, want one naming %s", warnings, tc.want)
			}
			for _, v := range tc.env {
				if len(v) > 2 && strings.Contains(joined, v) {
					t.Fatalf("warning echoed a value: %q", joined)
				}
			}
		})
	}
	clearControllerEnvironment(t)
	if warnings := startupConfigurationWarnings(true, true); len(warnings) != 0 {
		t.Fatalf("clean environment warnings = %q", warnings)
	}
	t.Setenv("CODEX_SESSION_THREAD_MODEL", "m")
	t.Setenv("CODEX_SESSION_THREAD_MODEL_PROVIDER", "p")
	t.Setenv("CODEX_SESSION_THREAD_EFFORT", "e")
	t.Setenv("CODEX_SESSION_OPERATOR_TOKEN", strings.Repeat("o", 40))
	if warnings := startupConfigurationWarnings(true, true); len(warnings) != 0 {
		t.Fatalf("consumed pin warnings = %q", warnings)
	}
}

func TestAssembledControllerLogsIgnoredSettingWarning(t *testing.T) {
	setControllerEnvironment(t)
	t.Setenv("CODEX_SESSION_THREAD_MODEL", "model-a")
	logs := captureLog(t)
	_, closeStore, err := newTestHandlerFromEnvironment(t, filepath.Join(t.TempDir(), "controller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	closeStore()
	if !strings.Contains(logs.String(), "WARNING") || !strings.Contains(logs.String(), "CODEX_SESSION_THREAD_") {
		t.Fatalf("startup log lacks the ignored-setting warning: %s", logs.String())
	}
}

func chmod(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

// privateTempDir resolves t.TempDir so a symlinked TMPDIR does not read as a
// symlinked parent to the production owned-file walk.
func privateTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}
