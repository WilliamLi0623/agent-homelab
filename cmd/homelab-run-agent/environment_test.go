package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

var environmentProbeSecrets = []string{
	"OPENAI_API_KEY", "CODEX_API_KEY", "ANTHROPIC_API_KEY",
	"CLAUDE_CODE_OAUTH_TOKEN", "OPENCODE_SERVER_PASSWORD",
	"BUILD_TOKEN", "SERVICE_KEY", "SERVICE_PASSWORD", "APP_SECRET",
	"GIT_ACCESS_TOKEN", "GIT_PRIVATE_KEY", "GIT_PASSWORD", "GIT_SECRET",
	"LC_ACCESS_TOKEN", "LC_PRIVATE_KEY", "LC_PASSWORD", "LC_SECRET",
	"LC_TOKEN_FILE", "LC_CREDENTIALS", "LC_AUTH", "LC_api_key",
	"LC_SESSION_COOKIE", "LC_BEARER", "LC_JWT",
}

var environmentProbeUnknownLocales = []string{
	"LC_", "LC_UNRECOGNIZED", "LC_ALL_EXTRA", "LC_ctype",
}

var environmentProbeLocales = []string{
	"LC_ALL", "LC_CTYPE", "LC_COLLATE", "LC_MESSAGES", "LC_MONETARY",
	"LC_NUMERIC", "LC_TIME", "LC_PAPER", "LC_NAME", "LC_ADDRESS",
	"LC_TELEPHONE", "LC_MEASUREMENT", "LC_IDENTIFICATION",
}

// Record names only, even when a negative control inherits synthetic secrets.
func environmentRecorder(path string) string {
	return "#!/usr/bin/python3\nimport json, os, sys\nwith open(" + strconv.Quote(path) + ", 'a') as f:\n json.dump(sorted(os.environ), f)\n f.write('\\n')\n"
}

func readEnvironmentNames(t *testing.T, path string) []map[string]bool {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var calls []map[string]bool
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var names []string
		if err := json.Unmarshal([]byte(line), &names); err != nil {
			t.Fatal("invalid environment name record")
		}
		seen := make(map[string]bool)
		for _, name := range names {
			seen[name] = true
		}
		calls = append(calls, seen)
	}
	return calls
}

// Adapted from the independent P3G probe: exercise every Git helper through
// Start, the actual worker/supervisor, and collect, for each selected provider.
func TestP3GCredentialsDoNotReachGit(t *testing.T) {
	for _, harness := range []string{"codex", "claude-code", "opencode"} {
		t.Run(harness, func(t *testing.T) {
			s, c := startFixture(t, "exit 0\n")
			c.Harness = harness
			c.Request.Harness = harness
			realGit, err := exec.LookPath("git")
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range environmentProbeSecrets {
				t.Setenv(name, "synthetic-p3env-value")
			}
			for _, name := range environmentProbeUnknownLocales {
				t.Setenv(name, "synthetic-p3env-value")
			}
			// Unknown Git variables must not pass a blanket GIT_* allowlist.
			t.Setenv("GIT_UNRECOGNIZED", "synthetic-p3env-value")
			t.Setenv("UNRELATED_SETTING", "synthetic-p3env-value")
			ordinary := map[string]string{
				"HOME": t.TempDir(), "LANG": "C", "LANGUAGE": "C",
				"TZ": "UTC", "TMPDIR": t.TempDir(),
				"GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_SYSTEM": "/dev/null",
				"GIT_TERMINAL_PROMPT": "0", "GIT_OPTIONAL_LOCKS": "0",
			}
			for _, name := range environmentProbeLocales {
				ordinary[name] = "C"
			}
			for name, value := range ordinary {
				t.Setenv(name, value)
			}
			bin := t.TempDir()
			gitNames := filepath.Join(bin, "git-names")
			tmuxNames := filepath.Join(bin, "tmux-names")
			harnessNames := filepath.Join(bin, "harness-names")
			for path, script := range map[string]string{
				filepath.Join(bin, "git"):               environmentRecorder(gitNames) + "os.execv(" + strconv.Quote(realGit) + ", ['git'] + sys.argv[1:])\n",
				s.tmux:                                  environmentRecorder(tmuxNames),
				filepath.Join(bin, s.binaries[harness]): environmentRecorder(harnessNames),
			} {
				if err := os.WriteFile(path, []byte(script), 0700); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			ordinary["PATH"] = os.Getenv("PATH")

			checked := 0
			checkGit := func(stage string, wantCalls int) {
				t.Helper()
				calls := readEnvironmentNames(t, gitNames)
				if len(calls)-checked != wantCalls {
					t.Fatalf("%s: got %d Git calls, want %d", stage, len(calls)-checked, wantCalls)
				}
				for i, names := range calls[checked:] {
					for _, name := range append(append([]string{}, environmentProbeSecrets...), "GIT_UNRECOGNIZED", "UNRELATED_SETTING") {
						if names[name] {
							t.Errorf("%s Git call %d inherited %s", stage, i+1, name)
						}
					}
					for _, name := range environmentProbeUnknownLocales {
						if names[name] {
							t.Errorf("%s Git call %d inherited %s", stage, i+1, name)
						}
					}
					for name := range ordinary {
						// The seven independent-custody Git checks use a fixed
						// minimal environment, with no inherited locale/temp settings.
						if stage == "collect" && i >= 8 && name != "PATH" && name != "HOME" && name != "LANG" && !strings.HasPrefix(name, "GIT_") {
							continue
						}
						if !names[name] {
							t.Errorf("%s Git call %d missing %s", stage, i+1, name)
						}
					}
				}
				checked = len(calls)
			}
			if _, err := s.Start(c); err != nil {
				t.Fatal(err)
			}
			checkGit("start", 2)
			if err := s.Worker(c.RunID, harness, c.Worktree); err != nil {
				t.Fatal(err)
			}
			checkGit("completion", 4)
			if _, err := s.Execute(Command{ProtocolVersion: 1, Action: "collect", RunID: c.RunID}); err != nil {
				t.Fatal(err)
			}
			checkGit("collect", 15)

			selected := map[string][]string{
				"codex":       {"OPENAI_API_KEY", "CODEX_API_KEY"},
				"claude-code": {"ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN"},
				"opencode":    {"OPENCODE_SERVER_PASSWORD"},
			}
			wanted := make(map[string]bool)
			for _, name := range selected[harness] {
				wanted[name] = true
			}
			for _, path := range []string{tmuxNames, harnessNames} {
				calls := readEnvironmentNames(t, path)
				if len(calls) != 1 {
					t.Fatal("expected one selected-harness transport call")
				}
				for _, name := range environmentProbeSecrets {
					if calls[0][name] != wanted[name] {
						t.Errorf("%s: incorrect selected credential routing for %s", filepath.Base(path), name)
					}
				}
			}
		})
	}
}

func TestExternalHelperEnvironment(t *testing.T) {
	for _, mode := range []string{"inherited", "explicit", "empty", "filtered-empty"} {
		t.Run(mode, func(t *testing.T) {
			bin := t.TempDir()
			marker := filepath.Join(bin, "names")
			helper := filepath.Join(bin, "helper")
			if err := os.WriteFile(helper, []byte(environmentRecorder(marker)), 0700); err != nil {
				t.Fatal(err)
			}
			ordinary := []string{"PATH", "HOME", "LANG", "LC_ALL", "TZ", "TMPDIR", "GIT_DIR", "GIT_WORK_TREE"}
			blocked := append(append([]string{}, environmentProbeSecrets...), "GIT_UNRECOGNIZED", "GIT_CONFIG_PARAMETERS", "GIT_CONFIG_VALUE_0", "UNRELATED_SETTING")
			blocked = append(blocked, environmentProbeUnknownLocales...)
			var env []string
			for _, name := range append(append([]string{}, ordinary...), blocked...) {
				t.Setenv(name, "synthetic-p3env-value")
				if mode == "explicit" {
					env = append(env, name+"=synthetic-p3env-value")
				}
			}
			if mode == "empty" {
				env = []string{}
			}
			if mode == "filtered-empty" {
				for _, name := range blocked {
					env = append(env, name+"=synthetic-p3env-value")
				}
			}
			if _, err := external(helper, env); err != nil {
				t.Fatal(err)
			}
			names := readEnvironmentNames(t, marker)[0]
			for _, name := range blocked {
				if names[name] {
					t.Errorf("helper inherited %s", name)
				}
			}
			for _, name := range ordinary {
				if names[name] != (mode == "inherited" || mode == "explicit") {
					t.Errorf("incorrect ordinary variable presence: %s", name)
				}
			}
		})
	}
}

func TestExternalHelperLocaleCategories(t *testing.T) {
	for _, mode := range []string{"inherited", "explicit"} {
		t.Run(mode, func(t *testing.T) {
			marker := filepath.Join(t.TempDir(), "names")
			helper := filepath.Join(t.TempDir(), "helper")
			if err := os.WriteFile(helper, []byte(environmentRecorder(marker)), 0700); err != nil {
				t.Fatal(err)
			}
			var env []string
			for _, name := range environmentProbeLocales {
				t.Setenv(name, "C")
				if mode == "explicit" {
					env = append(env, name+"=C")
				}
			}
			// Prefix extensions and case variants are not locale categories.
			var blocked []string
			for _, name := range environmentProbeLocales {
				blocked = append(blocked, name+"_EXTRA", strings.ToLower(name))
			}
			for _, name := range blocked {
				t.Setenv(name, "synthetic-p3env-value")
				if mode == "explicit" {
					env = append(env, name+"=synthetic-p3env-value")
				}
			}
			if _, err := external(helper, env); err != nil {
				t.Fatal(err)
			}
			names := readEnvironmentNames(t, marker)[0]
			for _, name := range environmentProbeLocales {
				if !names[name] {
					t.Errorf("helper missing locale category: %s", name)
				}
			}
			for _, name := range blocked {
				if names[name] {
					t.Errorf("helper inherited unknown locale name: %s", name)
				}
			}
		})
	}
}

func TestExternalTransportRejectsImplicitEnvironment(t *testing.T) {
	t.Parallel()
	marker := filepath.Join(t.TempDir(), "names")
	helper := filepath.Join(t.TempDir(), "helper")
	if err := os.WriteFile(helper, []byte(environmentRecorder(marker)), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := externalWithEnvironment(helper, nil); err == nil {
		t.Fatal("transport accepted an implicit environment")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("transport ran without an explicit environment")
	}
}

func TestExternalGitRepositoryEnvironment(t *testing.T) {
	work := t.TempDir()
	gitFixture(t, work)
	t.Setenv("GIT_DIR", filepath.Join(work, ".git"))
	t.Setenv("GIT_WORK_TREE", work)
	for _, query := range []struct{ flag, want string }{
		{"--absolute-git-dir", filepath.Join(work, ".git")},
		{"--show-toplevel", work},
	} {
		out, err := external("git", nil, "rev-parse", query.flag)
		if err != nil || strings.TrimSpace(out) != query.want {
			t.Fatalf("Git repository environment was not preserved for %s: %v", query.flag, err)
		}
	}
}
