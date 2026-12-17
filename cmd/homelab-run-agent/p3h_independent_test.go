package main

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Adopted from the independent P3H review probes. Record variable names only;
// every credential supplied to a fake transport or harness is synthetic.
var p3hSecretNames = []string{
	"OPENAI_API_KEY", "CODEX_API_KEY", "ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN",
	"OPENCODE_SERVER_PASSWORD", "GIT_CONFIG_PARAMETERS", "GIT_CONFIG_VALUE_0",
	"GIT_AUTH_HEADER", "LC_TOKEN_FILE", "LC_mixed_SeCrEt", "LC_PRIVATE_KEY",
	"BUILD_CREDENTIAL", "UNRELATED_VALUE", "LC_SESSION_COOKIE", "LC_BEARER", "LC_JWT",
}

func p3hRecorder(file, kind, after string) string {
	return "#!/usr/bin/python3\nimport os,sys,json\nwith open(" + strconv.Quote(file) + ",'a') as f: f.write(json.dumps({'kind':" + strconv.Quote(kind) + ",'names':sorted(os.environ)})+'\\n')\n" + after
}
func p3hRead(t *testing.T, p string) map[string][]map[string]bool {
	t.Helper()
	data, e := os.ReadFile(p)
	if e != nil {
		t.Fatal(e)
	}
	result := map[string][]map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var v struct {
			Kind  string
			Names []string
		}
		if e = json.Unmarshal([]byte(line), &v); e != nil {
			t.Fatal(e)
		}
		m := map[string]bool{}
		for _, n := range v.Names {
			m[n] = true
		}
		result[v.Kind] = append(result[v.Kind], m)
	}
	return result
}
func TestP3HIndependentLifecycleEnvironments(t *testing.T) {
	for _, h := range []string{"codex", "claude-code", "opencode"} {
		t.Run(h, func(t *testing.T) {
			s, c := startFixture(t, "exit 0\n")
			_, fresh := startFixture(t, "exit 0\n")
			c.Harness = h
			c.Request.Harness = h
			realGit, err := exec.LookPath("git")
			if err != nil {
				t.Fatal(err)
			}
			for _, n := range p3hSecretNames {
				t.Setenv(n, "synthetic-p3h-only")
			}
			t.Setenv("LC_ALL", "C")
			t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
			t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")
			bin := t.TempDir()
			log := filepath.Join(bin, "names.jsonl")
			scripts := map[string]string{
				filepath.Join(bin, "git"):         p3hRecorder(log, "git", "os.execv("+strconv.Quote(realGit)+", ['git']+sys.argv[1:])\n"),
				s.tmux:                            p3hRecorder(log, "transport", ""),
				filepath.Join(bin, s.binaries[h]): p3hRecorder(log, "harness", ""),
			}
			for path, script := range scripts {
				if e := os.WriteFile(path, []byte(script), 0700); e != nil {
					t.Fatal(e)
				}
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			_, e := s.Execute(c)
			if e != nil {
				t.Fatal(e)
			}
			check := func(stage string, wantGit int) {
				t.Helper()
				calls := p3hRead(t, log)
				if len(calls["git"]) != wantGit {
					t.Fatalf("%s Git call count=%d expected=%d", stage, len(calls["git"]), wantGit)
				}
				selected := map[string]bool{}
				switch h {
				case "codex":
					selected["OPENAI_API_KEY"] = true
					selected["CODEX_API_KEY"] = true
				case "claude-code":
					selected["ANTHROPIC_API_KEY"] = true
					selected["CLAUDE_CODE_OAUTH_TOKEN"] = true
				case "opencode":
					selected["OPENCODE_SERVER_PASSWORD"] = true
				}
				for kind, cs := range calls {
					for _, names := range cs {
						for _, n := range p3hSecretNames {
							want := kind != "git" && selected[n]
							if names[n] != want {
								t.Errorf("%s %s credential routing for %s", stage, kind, n)
							}
						}
						if !names["PATH"] {
							t.Errorf("%s missing PATH", kind)
						}
					}
				}
			}
			check("start", 2)
			if _, e = s.Execute(Command{ProtocolVersion: 1, Action: "status", RunID: c.RunID}); e != nil {
				t.Fatal(e)
			}
			check("status-started", 2)
			if e = s.Worker(c.RunID, h, c.Worktree); e != nil {
				t.Fatal(e)
			}
			check("completion", 6)
			for _, verb := range []string{"status", "reconcile", "tail"} {
				if _, e = s.Execute(Command{ProtocolVersion: 1, Action: verb, RunID: c.RunID}); e != nil {
					t.Fatal(verb, e)
				}
				check(verb, 6)
			}
			if _, e = s.Execute(Command{ProtocolVersion: 1, Action: "collect", RunID: c.RunID}); e != nil {
				t.Fatal(e)
			}
			check("collect", 21)
			if _, e = s.Execute(Command{ProtocolVersion: 1, Action: "cancel", RunID: c.RunID}); e != nil {
				t.Fatal(e)
			}
			check("cancel-finished", 21)
			// Cancel a live supervised harness, confirming status/cancel introduce no helpers.
			s.roots = append(s.roots, fresh.Worktree)
			c.Worktree = fresh.Worktree
			c.Request = fresh.Request
			c.Request.Harness = h
			c.RunID = "live"
			c.Request.RunID = c.RunID
			scripts[filepath.Join(bin, s.binaries[h])] = p3hRecorder(log, "harness", "import time\ntime.sleep(30)\n")
			if e = os.WriteFile(filepath.Join(bin, s.binaries[h]), []byte(scripts[filepath.Join(bin, s.binaries[h])]), 0700); e != nil {
				t.Fatal(e)
			}
			if _, e = s.Start(c); e != nil {
				t.Fatal(e)
			}
			done := make(chan error, 1)
			go func() { done <- s.Worker(c.RunID, h, c.Worktree) }()
			deadline := time.Now().Add(5 * time.Second)
			for {
				r, e := s.read(c.RunID)
				if e == nil && r.WorkerStarted {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("worker launch timeout")
				}
				time.Sleep(10 * time.Millisecond)
			}
			if _, e = s.Execute(Command{ProtocolVersion: 1, Action: "status", RunID: c.RunID}); e != nil {
				t.Fatal(e)
			}
			if _, e = s.Execute(Command{ProtocolVersion: 1, Action: "cancel", RunID: c.RunID}); e != nil {
				t.Fatal(e)
			}
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("cancel did not quiesce")
			}
			check("cancel-live", 24)
		})
	}
}
func TestP3HCredentialShapedLocaleFailClosed(t *testing.T) {
	names := []string{"LC_SESSION_COOKIE", "LC_BEARER", "LC_JWT", "LC_APIKEY", "LC_ACCESS_TOKEN"}
	for _, n := range names {
		t.Setenv(n, "synthetic-p3h-only")
	}
	p := filepath.Join(t.TempDir(), "names")
	helper := filepath.Join(t.TempDir(), "helper")
	if e := os.WriteFile(helper, []byte(p3hRecorder(p, "helper", "")), 0700); e != nil {
		t.Fatal(e)
	}
	if _, e := external(helper, nil); e != nil {
		t.Fatal(e)
	}
	for _, m := range p3hRead(t, p)["helper"] {
		for _, n := range names {
			if m[n] {
				t.Errorf("credential-shaped variable reached generic helper: %s", n)
			}
		}
	}
}
func TestP3HUncertainNeverReplayIndependent(t *testing.T) {
	t.Parallel()
	s, c := startFixture(t, "exit 1\n")
	_, e := s.Start(c)
	if !errors.Is(e, ErrOutcomeUncertain) {
		t.Fatal("expected uncertain launch")
	}
	r, e := s.Start(c)
	if e != nil || r.State != "outcome_uncertain" {
		t.Fatal("uncertain duplicate rejected or changed")
	}
	if _, e = s.Execute(Command{ProtocolVersion: 1, Action: "reconcile", RunID: c.RunID}); e != nil {
		t.Fatal(e)
	}
	c.RunID = "other"
	c.Request.RunID = c.RunID
	if _, e = s.Start(c); e == nil {
		t.Fatal("uncertain lease released")
	}
}
func TestP3HCollectIgnoresAmbientRepositorySelection(t *testing.T) {
	s, c := startFixture(t, "exit 0\n")
	git := func(args ...string) string {
		t.Helper()
		out, e := fixtureGit(append([]string{"-C", c.Worktree}, args...)...).CombinedOutput()
		if e != nil {
			t.Fatal(e)
		}
		return strings.TrimSpace(string(out))
	}
	base := git("rev-parse", "HEAD")
	if e := os.WriteFile(filepath.Join(c.Worktree, "own.txt"), []byte("own\n"), 0600); e != nil {
		t.Fatal(e)
	}
	git("add", "own.txt")
	git("commit", "--quiet", "-m", "run result")
	own := git("rev-parse", "HEAD")
	if e := os.WriteFile(filepath.Join(c.Worktree, "later.txt"), []byte("later\n"), 0600); e != nil {
		t.Fatal(e)
	}
	git("add", "later.txt")
	git("commit", "--quiet", "-m", "later result")
	later := git("rev-parse", "HEAD")
	if e := os.MkdirAll(s.runDir(c.RunID), 0700); e != nil {
		t.Fatal(e)
	}
	code := 0
	if e := s.write(boundRecord(record{ID: c.RunID, Harness: c.Harness, Worktree: c.Worktree, Branch: "refs/heads/run", Base: base, ResultCommit: own, State: "finished", ExitCode: &code, Quiescent: true, Created: time.Now().UTC()})); e != nil {
		t.Fatal(e)
	}
	t.Setenv("GIT_DIR", filepath.Join(c.Worktree, ".git"))
	t.Setenv("GIT_WORK_TREE", c.Worktree)
	_, collectErr := s.Execute(Command{ProtocolVersion: 1, Action: "collect", RunID: c.RunID})
	if got := git("rev-parse", "refs/heads/run"); got != later {
		t.Error("collect changed the live worktree branch to the earlier run commit")
	}
	if got := git("config", "--local", "core.bare"); got != "false" {
		t.Error("collect changed the live repository to bare")
	}
	if collectErr != nil {
		t.Log("collect rejected GIT_DIR/GIT_WORK_TREE; no branch or bare-setting mutation observed")
	}
	t.Setenv("GIT_WORK_TREE", "")
	if _, e := s.Execute(Command{ProtocolVersion: 1, Action: "collect", RunID: c.RunID}); e != nil {
		t.Log("collect also rejects GIT_DIR with empty GIT_WORK_TREE")
	}
	if got := git("rev-parse", "refs/heads/run"); got != later {
		t.Error("collect with empty GIT_WORK_TREE changed live branch")
	}
	if got := git("config", "--local", "core.bare"); got != "false" {
		t.Error("collect with empty GIT_WORK_TREE changed repository to bare")
	}
}
