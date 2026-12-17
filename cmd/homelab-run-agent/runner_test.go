package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseOriginalCommandAllowlist(t *testing.T) {
	t.Parallel()
	_, c := startFixture(t, "exit 0\n")
	_ = wireCommand(t, boundWire(t, c))
	for _, action := range []string{"status", "tail", "cancel", "collect", "reconcile"} {
		mustVersionedRead(t, action, c.RunID)
	}

	for _, command := range []string{"", "start; id", "unknown --run-id x", "status --run-id x --binary /tmp/fake", "start --run-id x --worktree /work/repo --harness codex extra"} {
		if _, err := ParseCommand(command); err == nil {
			t.Errorf("ParseCommand(%q) unexpectedly succeeded", command)
		}
	}
}

func TestShellQuotePreventsExpansionOfPathFields(t *testing.T) {
	t.Parallel()
	value := "folder with spaces; $(touch marker) 'quoted'"
	quoted := shellQuote(value)
	if quoted != "'folder with spaces; $(touch marker) '\"'\"'quoted'\"'\"''" {
		t.Fatal("shell quoting did not preserve literal input")
	}
}

func TestRootAndSymlinkEscapeRejected(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	inside := filepath.Join(root, "repo")
	outside := t.TempDir()
	if err := os.Mkdir(inside, 0700); err != nil {
		t.Fatal(err)
	}
	if got, err := ValidateWorktree(inside, []string{root}); err != nil || got != inside {
		t.Fatalf("inside: %q %v", got, err)
	}
	if _, err := ValidateWorktree(outside, []string{root}); err == nil {
		t.Fatal("outside root accepted")
	}
	link := filepath.Join(root, "escape")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateWorktree(link, []string{root}); err == nil {
		t.Fatal("symlink escape accepted")
	}
}

func TestRunEnvironmentIsolated(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	store := NewStore(root, []string{root}, "", "")
	first, err := store.runEnvironment("one", filepath.Join(root, "repo"), nil)
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.runEnvironment("two", filepath.Join(root, "repo"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if first["HOME"] == second["HOME"] || first["CODEX_HOME"] == second["CODEX_HOME"] {
		t.Fatal("runs share private directories")
	}
}

func TestWorkerCountsOutputAndExit(t *testing.T) {
	root := t.TempDir()
	bin := t.TempDir()
	fake := filepath.Join(bin, "codex")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nprintf 'token=hidden\\n'\nprintf 'partial'\nexit 7\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	store := NewStore(root, []string{root}, "", "")
	work := filepath.Join(root, "repo")
	if err := os.Mkdir(work, 0700); err != nil {
		t.Fatal(err)
	}
	gitFixture(t, work)
	if err := os.Mkdir(store.runDir("run"), 0700); err != nil {
		t.Fatal(err)
	}
	base := branchGit(t, work, "rev-parse", "HEAD")
	if err := store.write(boundRecord(record{ID: "run", Worktree: work, Harness: "codex", State: "running", Branch: "refs/heads/run", Base: base})); err != nil {
		t.Fatal(err)
	}
	store.host, store.workerID = "example.invalid", 3000
	if err := store.Worker("run", "codex", work); err == nil {
		t.Fatal("nonzero fake exit was lost")
	}
	r, err := store.read("run")
	if err != nil || r.State != "finished" || r.ExitCode == nil || *r.ExitCode != 7 {
		t.Fatalf("record=%+v err=%v", r, err)
	}
	events, err := os.ReadFile(filepath.Join(store.runDir("run"), "events.ndjson"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(events), "hidden") || strings.Contains(string(events), "partial") || !strings.Contains(string(events), "harness_output") {
		t.Fatalf("unexpected event output: %s", events)
	}
}

func TestDuplicateRunIDNeverStartsAnotherWorker(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	work := filepath.Join(root, "repo")
	if err := os.Mkdir(work, 0700); err != nil {
		t.Fatal(err)
	}
	gitFixture(t, work)
	marker := filepath.Join(root, "calls")
	tmux := filepath.Join(root, "fake-tmux")
	script := "#!/bin/sh\nprintf x >> '" + marker + "'\n"
	if err := os.WriteFile(tmux, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	store := NewStore(filepath.Join(root, "state"), []string{root}, tmux, "")
	store.host, store.workerID = "example.invalid", 3000
	command := boundCommand(t, Command{ProtocolVersion: 1, Action: "start", RunID: "same", Worktree: work, Harness: "codex"})
	if _, err := store.Start(command); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Start(command); err != nil {
		t.Fatal(err)
	}
	calls, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if string(calls) != "x" {
		t.Fatalf("tmux start count=%d", len(calls))
	}
}

func TestCancelKillsAndVerifiesWorkerProcessGroup(t *testing.T) {
	root := t.TempDir()
	bin := t.TempDir()
	work := filepath.Join(root, "repo")
	if err := os.Mkdir(work, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\n/bin/sleep 30 &\nwait\n"), 0700); err != nil {
		t.Fatal(err)
	}
	tmux := filepath.Join(root, "fake-tmux")
	if err := os.WriteFile(tmux, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	store := NewStore(filepath.Join(root, "state"), []string{root}, tmux, "")
	if err := os.MkdirAll(store.runDir("cancel"), 0700); err != nil {
		t.Fatal(err)
	}
	gitFixture(t, work)
	store.host, store.workerID = "example.invalid", 3000
	if err := store.write(boundRecord(record{Base: branchGit(t, work, "rev-parse", "HEAD"), ID: "cancel", Worktree: work, Harness: "codex", Session: "hra-cancel", State: "running"})); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- store.Worker("cancel", "codex", work) }()
	deadline := time.Now().Add(3 * time.Second)
	var r record
	for time.Now().Before(deadline) {
		r, _ = store.read("cancel")
		if r.ProcessGroup > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if r.ProcessGroup == 0 {
		t.Fatal("worker did not publish its process group")
	}
	if _, err := store.Execute(Command{ProtocolVersion: 1, Action: "cancel", RunID: "cancel"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("worker did not stop")
	}
	if processGroupExists(r.ProcessGroup) {
		t.Fatalf("process group %d remains after cancel", r.ProcessGroup)
	}
}
