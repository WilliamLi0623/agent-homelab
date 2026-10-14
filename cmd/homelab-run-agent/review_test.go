package main

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// fixtureGit ignores host Git configuration and repository-selection variables.
func fixtureGit(args ...string) *exec.Cmd {
	cmd := exec.Command("git", args...)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "LC_ALL=C",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
	}
	return cmd
}

func gitFixture(t *testing.T, work string) {
	t.Helper()
	git := func(args ...string) {
		t.Helper()
		if out, err := fixtureGit(append([]string{"-C", work}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git fixture: %v %s", err, out)
		}
	}
	git("-c", "init.defaultBranch=run", "-c", "init.templateDir=", "init", "--quiet")
	for _, config := range [][2]string{
		{"user.name", "Fixture"}, {"user.email", "fixture@example.invalid"},
		{"commit.gpgsign", "false"}, {"core.hooksPath", "/dev/null"},
	} {
		git("config", "--local", config[0], config[1])
	}
	if err := os.WriteFile(filepath.Join(work, "fixture.txt"), []byte("fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "fixture.txt")
	git("commit", "--quiet", "-m", "fixture base")
	git("update-ref", "refs/heads/run", "HEAD")
	git("symbolic-ref", "HEAD", "refs/heads/run")
}
func startFixture(t *testing.T, tmuxScript string) (*Store, Command) {
	t.Helper()
	root := t.TempDir()
	work := filepath.Join(root, "repo")
	if err := os.Mkdir(work, 0700); err != nil {
		t.Fatal(err)
	}
	gitFixture(t, work)
	tmux := filepath.Join(root, "tmux")
	if err := os.WriteFile(tmux, []byte("#!/bin/sh\n"+tmuxScript), 0700); err != nil {
		t.Fatal(err)
	}
	return NewStore(filepath.Join(root, "state"), []string{root}, tmux, ""), Command{Action: "start", RunID: "one", Harness: "codex", Worktree: work}
}
func TestReviewWorktreeSingleWriter(t *testing.T) {
	s, c := startFixture(t, "exit 0\n")
	if _, err := s.Start(c); err != nil {
		t.Fatal(err)
	}
	c.RunID = "two"
	other := NewStore(s.root, s.roots, s.tmux, "")
	if _, err := other.Start(c); err == nil {
		t.Fatal("second run acquired same worktree")
	}
}
func TestReviewRejectDotDot(t *testing.T) {
	root := t.TempDir()
	work := filepath.Join(root, "repo")
	os.Mkdir(work, 0700)
	if _, err := ValidateWorktree(work+"/../repo", []string{root}); err == nil {
		t.Fatal("explicit traversal accepted")
	}
}
func TestReviewInjectedCredentialNotInLog(t *testing.T) {
	s, c := startFixture(t, "exit 0\n")
	secret := "synthetic-unlabelled-value/with+encoding="
	t.Setenv("OPENAI_API_KEY", secret)
	bin := t.TempDir()
	os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\nprintf '%s\\n' \"$OPENAI_API_KEY\"\nprintf '%s\\n' '"+base64.StdEncoding.EncodeToString([]byte(secret))+"'\n"), 0700)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	os.MkdirAll(s.runDir(c.RunID), 0700)
	s.write(record{ID: c.RunID, Worktree: c.Worktree, Harness: c.Harness, State: "running"})
	if err := s.Worker(c.RunID, c.Harness, c.Worktree); err != nil {
		t.Fatal(err)
	}
	b, err := s.Execute(Command{Action: "tail", RunID: c.RunID})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(b, secret) || strings.Contains(b, base64.StdEncoding.EncodeToString([]byte(secret))) {
		t.Fatal("injected value exposed")
	}
}
func TestReviewLaunchFailureIsUncertain(t *testing.T) {
	s, c := startFixture(t, "exit 1\n")
	r, err := s.Start(c)
	if err == nil || r.State != "outcome_uncertain" {
		t.Fatalf("ambiguous launch state=%q err=%v", r.State, err)
	}
	if _, err := s.Start(Command{Action: "start", RunID: "two", Worktree: c.Worktree, Harness: c.Harness}); err == nil {
		t.Fatal("uncertain worktree lease released")
	}
}
func TestReviewWorkerExecFailureSettles(t *testing.T) {
	s, c := startFixture(t, "exit 0\n")
	os.MkdirAll(s.runDir(c.RunID), 0700)
	s.write(record{ID: c.RunID, Worktree: c.Worktree, Harness: c.Harness, State: "running"})
	t.Setenv("PATH", t.TempDir())
	if err := s.Worker(c.RunID, c.Harness, c.Worktree); err == nil {
		t.Fatal("missing binary succeeded")
	}
	r, _ := s.read(c.RunID)
	if r.State != "failed" {
		t.Fatalf("setup failure left %s", r.State)
	}
}
func TestReviewIndependentWriters(t *testing.T) {
	root := t.TempDir()
	s := NewStore(root, []string{root}, "", "")
	os.Mkdir(s.runDir("one"), 0700)
	if err := s.write(record{ID: "one", State: "running"}); err != nil {
		t.Fatal(err)
	}
	// Independent stores must not be able to erase a terminal record using a stale snapshot.
	stale, _ := s.read("one")
	terminal := stale
	terminal.State = "cancelled"
	other := NewStore(root, []string{root}, "", "")
	if err := other.write(terminal); err != nil {
		t.Fatal(err)
	}
	if err := s.write(stale); err == nil {
		t.Fatal("stale writer overwrote terminal state")
	}
	var wg sync.WaitGroup
	errs := make(chan error, 100)
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); r, _ := other.read("one"); errs <- other.write(r) }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil && strings.Contains(err.Error(), "no such file") {
			t.Fatal("shared temporary file race")
		}
	}
	r, _ := s.read("one")
	if r.State != "cancelled" {
		t.Fatal("terminal state lost")
	}
}
func TestReviewStatusDoesNotEchoUnprovenRunning(t *testing.T) {
	s, c := startFixture(t, "exit 0\n")
	os.MkdirAll(s.runDir(c.RunID), 0700)
	s.write(record{ID: c.RunID, Worktree: c.Worktree, Harness: c.Harness, State: "running"})
	out, err := s.Execute(Command{Action: "reconcile", RunID: c.RunID})
	if err != nil {
		t.Fatal(err)
	}
	var r record
	json.Unmarshal([]byte(out), &r)
	if r.State == "running" {
		t.Fatal("unproven state echoed")
	}
}
func TestReviewCollectPinsBranchAndIncludesMetadata(t *testing.T) {
	s, c := startFixture(t, "exit 0\n")
	r, err := s.Start(c)
	if err != nil {
		t.Fatal(err)
	}
	code := 7
	r.State = "finished"
	r.ResultCommit = r.Base
	r.ExitCode = &code
	if err := s.write(r); err != nil {
		t.Fatal(err)
	}
	if err := s.append(c.RunID, "output", "event-marker"); err != nil {
		t.Fatal(err)
	}
	out, err := fixtureGit("-C", c.Worktree, "symbolic-ref", "HEAD", "refs/heads/other").CombinedOutput()
	if err != nil {
		t.Fatal(err, string(out))
	}
	result, err := s.Execute(Command{Action: "collect", RunID: c.RunID})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result, "event-marker") || !strings.Contains(result, "exit_code") || !strings.Contains(result, "sha256") {
		t.Fatal("collection omitted events, exit or artifact metadata")
	}
	var payload struct {
		Bundle struct {
			Path string `json:"path"`
		}
	}
	if err := json.Unmarshal([]byte(result), &payload); err != nil {
		t.Fatal(err)
	}
	refs, err := fixtureGit("bundle", "list-heads", payload.Bundle.Path).CombinedOutput()
	if err != nil || !strings.Contains(string(refs), "refs/heads/run") {
		t.Fatalf("pinned branch absent: %v %s", err, refs)
	}
}
func TestReviewCancelDoesNotLeaveDetachedDescendant(t *testing.T) {
	s, c := startFixture(t, "exit 0\n")
	bin := t.TempDir()
	marker := filepath.Join(s.root, "child")
	os.MkdirAll(s.root, 0700)
	script := "#!/usr/bin/python3\nimport os,time\np=os.fork()\nif p==0:\n os.setsid()\n open(" + strconvQuote(marker) + ",'w').write(str(os.getpid()))\n time.sleep(30)\nelse:\n time.sleep(30)\n"
	os.WriteFile(filepath.Join(bin, "codex"), []byte(script), 0700)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	os.MkdirAll(s.runDir(c.RunID), 0700)
	s.write(record{ID: c.RunID, Worktree: c.Worktree, Harness: c.Harness, State: "running"})
	done := make(chan error, 1)
	go func() { done <- s.Worker(c.RunID, c.Harness, c.Worktree) }()
	var pid int
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		b, _ := os.ReadFile(marker)
		if len(b) > 0 {
			json.Unmarshal(b, &pid)
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if pid == 0 {
		t.Fatal("detached child did not start")
	}
	defer syscall.Kill(pid, syscall.SIGKILL)
	if syscall.Kill(pid, 0) != nil {
		t.Fatal("fixture child not alive")
	}
	_, err := s.Execute(Command{Action: "cancel", RunID: c.RunID})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(4 * time.Second):
		t.Fatal("worker blocked on inherited stdout")
	}
	if processAliveForTest(pid) {
		t.Fatal("cancel left detached child alive")
	}
}
func strconvQuote(s string) string { b, _ := json.Marshal(s); return string(b) }
func processAliveForTest(pid int) bool {
	b, err := os.ReadFile(filepath.Join("/proc", strings.Trim(strconvQuote(pidString(pid)), "\""), "stat"))
	return err == nil && !strings.Contains(string(b), ") Z ")
}
func pidString(pid int) string { b, _ := json.Marshal(pid); return string(b) }

func TestReviewFinishedCancelStillKillsGroup(t *testing.T) {
	s, c := startFixture(t, "exit 0\n")
	cmd := exec.Command("/bin/sleep", "30")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Wait()
	defer cmd.Process.Kill()
	p, _, _, err := processInfo(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(s.runDir(c.RunID), 0700)
	if err = s.write(record{ID: c.RunID, Worktree: c.Worktree, Harness: c.Harness, State: "finished", ProcessGroup: p.PID, ProcessStart: p.Start, WorkerStarted: true}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Execute(Command{Action: "cancel", RunID: c.RunID}); err != nil {
		t.Fatal(err)
	}
	if processAliveForTest(p.PID) {
		t.Fatal("finished record left live process")
	}
}
func TestReviewReusedPIDIsNeverSignalled(t *testing.T) {
	s, c := startFixture(t, "exit 0\n")
	cmd := exec.Command("/bin/sleep", "30")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Wait()
	defer cmd.Process.Kill()
	os.MkdirAll(s.runDir(c.RunID), 0700)
	if err := s.write(record{ID: c.RunID, Worktree: c.Worktree, Harness: c.Harness, State: "finished", ProcessGroup: cmd.Process.Pid, ProcessStart: "wrong-start", WorkerStarted: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Execute(Command{Action: "cancel", RunID: c.RunID}); err == nil {
		t.Fatal("reused identity without quiescence proof settled")
	}
	if !processAliveForTest(cmd.Process.Pid) {
		t.Fatal("unrelated reused process killed")
	}
}
func TestReviewOutputPipeDoesNotHangAfterParentExit(t *testing.T) {
	s, c := startFixture(t, "exit 0\n")
	bin := t.TempDir()
	marker := filepath.Join(s.root, "detached")
	childCode := "import os,time;open(" + strconvQuote(marker) + ",'w').write(str(os.getpid()));time.sleep(30)"
	script := "#!/usr/bin/python3\nimport os,time\np=os.fork()\nif p==0:\n os.setsid()\n os.execve('/usr/bin/python3',['python3','-c'," + strconvQuote(childCode) + "],{})\nelse:\n time.sleep(.2)\n"
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	os.MkdirAll(s.runDir(c.RunID), 0700)
	if err := s.write(record{ID: c.RunID, Worktree: c.Worktree, Harness: c.Harness, State: "running"}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.Worker(c.RunID, c.Harness, c.Worktree) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("inherited output descriptor blocked completion")
	}
	b, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	var pid int
	if err = json.Unmarshal(b, &pid); err != nil {
		t.Fatal(err)
	}
	if processAliveForTest(pid) {
		syscall.Kill(pid, syscall.SIGKILL)
		t.Fatal("environment-free detached child survived")
	}
}
func TestReviewCancelBeforeWorkerCannotLaunch(t *testing.T) {
	s, c := startFixture(t, "exit 0\n")
	r, err := s.Start(c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Execute(Command{Action: "cancel", RunID: c.RunID}); err == nil {
		t.Fatal("unacknowledged launch settled")
	}
	if err = s.Worker(c.RunID, c.Harness, c.Worktree); err != nil {
		t.Fatal(err)
	}
	r, err = s.read(c.RunID)
	if err != nil || r.State != "cancelled" {
		t.Fatalf("cancelled worker acknowledgement: %+v %v", r, err)
	}
	c.RunID = "replacement"
	if _, err = s.Start(c); err != nil {
		t.Fatal("quiescent lease not released", err)
	}
}
func TestReviewDuplicateParametersConflict(t *testing.T) {
	s, c := startFixture(t, "exit 0\n")
	if _, err := s.Start(c); err != nil {
		t.Fatal(err)
	}
	c.Harness = "opencode"
	if _, err := s.Start(c); err == nil {
		t.Fatal("run identity conflict accepted")
	}
}
func TestReviewStoreProcessHelper(t *testing.T) {
	root := os.Getenv("P3_TEST_STORE")
	if root == "" {
		return
	}
	s := NewStore(root, []string{os.Getenv("P3_TEST_ROOT")}, os.Getenv("P3_TEST_TMUX"), "")
	_, err := s.Start(Command{Action: "start", RunID: os.Getenv("P3_TEST_ID"), Harness: "codex", Worktree: os.Getenv("P3_TEST_WORK")})
	if err != nil {
		os.Exit(11)
	}
	os.Exit(0)
}
func TestReviewIndependentProcessLease(t *testing.T) {
	s, c := startFixture(t, "exit 0\n")
	start := func(id string) *exec.Cmd {
		cmd := exec.Command(os.Args[0], "-test.run=^TestReviewStoreProcessHelper$")
		cmd.Env = append(os.Environ(), "P3_TEST_STORE="+s.root, "P3_TEST_ROOT="+s.roots[0], "P3_TEST_WORK="+c.Worktree, "P3_TEST_ID="+id, "P3_TEST_TMUX="+s.tmux)
		return cmd
	}
	one, two := start("one"), start("two")
	if err := one.Start(); err != nil {
		t.Fatal(err)
	}
	if err := two.Start(); err != nil {
		t.Fatal(err)
	}
	e1, e2 := one.Wait(), two.Wait()
	if (e1 == nil) == (e2 == nil) {
		t.Fatalf("exactly one independent process must acquire lease: %v %v", e1, e2)
	}
}

func TestReviewUnexpectedSupervisorDeathRemainsUncertain(t *testing.T) {
	s, c := startFixture(t, "exit 0\n")
	r, err := s.Start(c)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sleep", "30")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p, _, _, err := processInfo(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	r.ProcessGroup = p.PID
	r.ProcessStart = p.Start
	r.WorkerStarted = true
	r.State = "running"
	if err = s.write(r); err != nil {
		t.Fatal(err)
	}
	cmd.Process.Kill()
	cmd.Wait()
	if _, err = s.Execute(Command{Action: "cancel", RunID: c.RunID}); err == nil {
		t.Fatal("missing supervisor proof settled cancellation")
	}
	c.RunID = "replacement"
	if _, err = s.Start(c); err == nil {
		t.Fatal("uncertain lease released")
	}
}
func TestReviewTruncationCannotExposeCredential(t *testing.T) {
	s, c := startFixture(t, "exit 0\n")
	secret := "synthetic-truncation-credential"
	t.Setenv("OPENAI_API_KEY", secret)
	bin := t.TempDir()
	script := "#!/usr/bin/python3\nimport os\nprint('x'*" + pidString(maxLine-8) + "+os.environ['OPENAI_API_KEY'])\n"
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	os.MkdirAll(s.runDir(c.RunID), 0700)
	if err := s.write(record{ID: c.RunID, Worktree: c.Worktree, Harness: c.Harness, State: "running"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Worker(c.RunID, c.Harness, c.Worktree); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(s.runDir(c.RunID), "events.ndjson"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), secret[:8]) {
		t.Fatal("credential prefix survived truncation")
	}
}
func TestReviewExternalOutputIsBounded(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "fake")
	if err := os.WriteFile(bin, []byte("#!/usr/bin/python3\nprint('x'*1048576)\n"), 0700); err != nil {
		t.Fatal(err)
	}
	out, err := external(bin, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) > maxLine {
		t.Fatal("external output unbounded")
	}
}

func TestFreshWrappedCredentialNeverLogged(t *testing.T) {
	s, c := startFixture(t, "exit 0\n")
	secret := strings.Repeat("inert-synthetic/credential+", 12)
	t.Setenv("OPENAI_API_KEY", secret)
	if err := os.MkdirAll(s.runDir(c.RunID), 0700); err != nil {
		t.Fatal(err)
	}
	if err := s.write(record{ID: c.RunID, Harness: c.Harness}); err != nil {
		t.Fatal(err)
	}
	var percent strings.Builder
	for _, c := range []byte(secret) {
		fmt.Fprintf(&percent, "%%%02X", c)
	}
	forms := []string{percent.String(), strings.ToLower(percent.String()), secret, base64.StdEncoding.EncodeToString([]byte(secret)), url.QueryEscape(secret), url.PathEscape(secret)}
	for _, form := range forms {
		sink := &lineSink{s: s, id: c.RunID}
		var wrapped strings.Builder
		for i := 0; i < len(form); i += 76 {
			end := i + 76
			if end > len(form) {
				end = len(form)
			}
			wrapped.WriteString(form[i:end])
			wrapped.WriteString("\r\n \t")
		}
		output := "ordinary output\n" + wrapped.String() + "\nend marker\n"
		for i := 0; i < len(output); i += 7 {
			end := i + 7
			if end > len(output) {
				end = len(output)
			}
			if _, err := sink.Write([]byte(output[i:end])); err != nil {
				t.Fatal(err)
			}
		}
		sink.flush()
		b, err := os.ReadFile(filepath.Join(s.runDir(c.RunID), "events.ndjson"))
		if err != nil {
			t.Fatal(err)
		}
		// Check the second line, which the old per-line redactor cannot recognize.
		if strings.Contains(string(b), form[76:152]) {
			t.Fatal("wrapped credential suffix persisted")
		}
		tail, err := s.Execute(Command{Action: "tail", RunID: c.RunID})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(tail, form[76:152]) {
			t.Fatal("wrapped credential suffix returned")
		}
		if !strings.Contains(string(b), "ordinary output") || !strings.Contains(string(b), "end marker") {
			t.Fatal("ordinary output lost")
		}
	}
}

func TestFreshCollectNeverReturnsAnotherRunsTip(t *testing.T) {
	s, c := startFixture(t, "exit 0\n")
	git := func(args ...string) string {
		t.Helper()
		out, err := fixtureGit(append([]string{"-C", c.Worktree}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git fixture: %v", err)
		}
		return strings.TrimSpace(string(out))
	}
	base := git("rev-parse", "HEAD")
	git("commit", "--quiet", "--allow-empty", "-m", "own result")
	own := git("rev-parse", "HEAD")
	git("commit", "--quiet", "--allow-empty", "-m", "later result")
	later := git("rev-parse", "HEAD")
	git("update-ref", "refs/heads/run", base)
	if _, err := s.Start(c); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	// Mutate only this temporary fixture, using immutable existing objects.
	script := "#!/bin/sh\n/usr/bin/git -C '" + c.Worktree + "' update-ref refs/heads/run " + own + "\n"
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	if err := s.Worker(c.RunID, c.Harness, c.Worktree); err != nil {
		t.Fatal(err)
	}
	r, err := s.read(c.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if r.ResultCommit != own {
		t.Fatal("completion did not record its own HEAD")
	}
	r.ResultCommit = later
	if err := s.write(r); err == nil {
		t.Fatal("completed identity could be overwritten")
	}
	c.RunID = "two"
	if _, err := s.Start(c); err != nil {
		t.Fatal("completed lease not released", err)
	}
	git("update-ref", "refs/heads/run", later)
	for i := 0; i < 2; i++ {
		result, err := s.Execute(Command{Action: "collect", RunID: "one"})
		if err != nil {
			t.Fatal(err)
		}
		var payload struct{ Bundle struct{ Path string } }
		if err := json.Unmarshal([]byte(result), &payload); err != nil {
			t.Fatal(err)
		}
		heads, err := fixtureGit("bundle", "list-heads", payload.Bundle.Path).CombinedOutput()
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(heads), own+" refs/heads/run") || strings.Contains(string(heads), later) {
			t.Fatal("collection exported another run's tip")
		}
		dest := filepath.Join(t.TempDir(), "import")
		if err := fixtureGit("-c", "init.defaultBranch=run", "-c", "init.templateDir=", "init", "--bare", "--quiet", dest).Run(); err != nil {
			t.Fatal(err)
		}
		if err := fixtureGit("-C", dest, "fetch", "--quiet", c.Worktree, base).Run(); err != nil {
			t.Fatal(err)
		}
		if err := fixtureGit("-C", dest, "fetch", "--quiet", payload.Bundle.Path, "refs/heads/run").Run(); err != nil {
			t.Fatal(err)
		}
		if err := fixtureGit("-C", dest, "cat-file", "-e", later+"^{commit}").Run(); err == nil {
			t.Fatal("later commit object exported")
		}
	}
}

func TestFreshWrappedCredentialWorkerOutput(t *testing.T) {
	s, c := startFixture(t, "exit 0\n")
	secret := strings.Repeat("inert-worker-credential/", 12)
	t.Setenv("OPENAI_API_KEY", secret)
	if _, err := s.Start(c); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	script := "#!/usr/bin/python3\nimport os,base64,sys\nsys.stdout.buffer.write(base64.encodebytes(os.environ['OPENAI_API_KEY'].encode()))\n"
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	if err := s.Worker(c.RunID, c.Harness, c.Worktree); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(s.runDir(c.RunID), "events.ndjson"))
	if err != nil {
		t.Fatal(err)
	}
	encoded := base64.StdEncoding.EncodeToString([]byte(secret))
	if strings.Contains(string(b), encoded[76:152]) {
		t.Fatal("worker persisted MIME credential suffix")
	}
}

func TestFreshCompletionWithoutHEADRetainsLease(t *testing.T) {
	s, c := startFixture(t, "exit 0\n")
	if _, err := s.Start(c); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	script := "#!/bin/sh\n/usr/bin/git -C '" + c.Worktree + "' update-ref -d refs/heads/run\n"
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	if err := s.Worker(c.RunID, c.Harness, c.Worktree); err == nil {
		t.Fatal("missing HEAD settled completion")
	}
	r, err := s.read(c.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if r.State != "outcome_uncertain" || r.ResultCommit != "" {
		t.Fatal("missing identity did not remain uncertain")
	}
	c.RunID = "two"
	if _, err := s.Start(c); err == nil {
		t.Fatal("unresolved result released lease")
	}
	if _, err := s.Execute(Command{Action: "collect", RunID: "one"}); err == nil {
		t.Fatal("unresolved result collected")
	}
}

func TestFreshCredentialPrefixOverlap(t *testing.T) {
	s, c := startFixture(t, "exit 0\n")
	short := "inert-shared-credential"
	long := short + "-private-suffix"
	t.Setenv("OPENAI_API_KEY", short)
	t.Setenv("CODEX_API_KEY", long)
	if err := os.MkdirAll(s.runDir(c.RunID), 0700); err != nil {
		t.Fatal(err)
	}
	if err := s.write(record{ID: c.RunID, Harness: c.Harness}); err != nil {
		t.Fatal(err)
	}
	sink := &lineSink{s: s, id: c.RunID}
	for _, text := range []string{long, short, " marker\n"} {
		if _, err := sink.Write([]byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	sink.flush()
	b, err := os.ReadFile(filepath.Join(s.runDir(c.RunID), "events.ndjson"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "private-suffix") || strings.Contains(string(b), short) {
		t.Fatal("overlapping credential suffix exposed")
	}
}

func TestCanonicalCredentialEncodingMatrix(t *testing.T) {
	secret := strings.Repeat("Q9z-inert/credential+\"'\\\t", 9) + "Z7!"
	t.Setenv("OPENAI_API_KEY", secret)
	var percent strings.Builder
	for _, b := range []byte(secret) {
		fmt.Fprintf(&percent, "%%%02X", b)
	}
	j, _ := json.Marshal(secret)
	forms := map[string]string{
		"raw": secret, "std": base64.StdEncoding.EncodeToString([]byte(secret)),
		"url":    base64.URLEncoding.EncodeToString([]byte(secret)),
		"rawstd": base64.RawStdEncoding.EncodeToString([]byte(secret)),
		"rawurl": base64.RawURLEncoding.EncodeToString([]byte(secret)),
		"hex":    hex.EncodeToString([]byte(secret)), "upperhex": strings.ToUpper(hex.EncodeToString([]byte(secret))),
		"percent": percent.String(), "lowerpercent": strings.ToLower(percent.String()),
		"query": url.QueryEscape(secret), "path": url.PathEscape(secret),
		"json": string(j[1 : len(j)-1]), "shell": "'" + strings.ReplaceAll(secret, "'", "'\\''") + "'",
	}
	for name, form := range forms {
		t.Run(name+"/eof-prefix", func(t *testing.T) {
			s := NewStore(t.TempDir(), nil, "", "")
			if err := os.MkdirAll(s.runDir("one"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := s.write(record{ID: "one", Harness: "codex"}); err != nil {
				t.Fatal(err)
			}
			sink := &lineSink{s: s, id: "one"}
			prefix := form[:len(form)/2]
			for i, b := range []byte(prefix) {
				if i > 0 && i%17 == 0 {
					if _, err := sink.Write([]byte(`\r\n`)); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := sink.Write([]byte{b}); err != nil {
					t.Fatal(err)
				}
			}
			sink.flush()
			data, err := os.ReadFile(filepath.Join(s.runDir("one"), "events.ndjson"))
			if err != nil {
				t.Fatal(err)
			}
			var e struct{ Text string }
			if err := json.Unmarshal(data, &e); err != nil {
				t.Fatal(err)
			}
			if e.Text != "[REDACTED]" {
				t.Fatal("EOF credential prefix was released")
			}
		})
		for _, width := range []int{0, 64, 76} {
			for _, noise := range []string{"\n", "\r\n", `\n`, `\r\n`, "'\"\\\n+\t"} {
				for _, chunk := range []int{1, 4096} {
					t.Run(fmt.Sprintf("%s/%d/%q/%d", name, width, noise, chunk), func(t *testing.T) {
						root := t.TempDir()
						s := NewStore(root, nil, "", "")
						c := Command{RunID: "one", Harness: "codex"}
						if err := os.MkdirAll(s.runDir(c.RunID), 0700); err != nil {
							t.Fatal(err)
						}
						if err := s.write(record{ID: c.RunID, Harness: c.Harness}); err != nil {
							t.Fatal(err)
						}
						var wrapped strings.Builder
						for i, b := range []byte(form) {
							if width > 0 && i > 0 && i%width == 0 {
								wrapped.WriteString(noise)
							}
							wrapped.WriteByte(b)
						}
						sink := &lineSink{s: s, id: c.RunID}
						output := "ordinary Q9z text!\n" + wrapped.String() + "\nend marker!\n"
						for i := 0; i < len(output); i += chunk {
							end := i + chunk
							if end > len(output) {
								end = len(output)
							}
							if _, err := sink.Write([]byte(output[i:end])); err != nil {
								t.Fatal(err)
							}
						}
						sink.flush()
						data, err := os.ReadFile(filepath.Join(s.runDir(c.RunID), "events.ndjson"))
						if err != nil {
							t.Fatal(err)
						}
						var texts []string
						for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
							var e struct {
								Text string `json:"text"`
							}
							if err := json.Unmarshal([]byte(line), &e); err != nil {
								t.Fatal(err)
							}
							texts = append(texts, e.Text)
						}
						joined := strings.Join(texts, "\n")
						const before = "ordinary Q9z text!\n"
						const after = "\nend marker!"
						middle := strings.TrimSuffix(strings.TrimPrefix(joined, before), after)
						if name == "shell" {
							middle = strings.Trim(strings.ReplaceAll(middle, noise, ""), "'\r\n")
						}
						if !strings.HasPrefix(joined, before) || !strings.HasSuffix(joined, after) || middle != "[REDACTED]" {
							t.Fatalf("credential span leaked or ordinary output changed: middle length=%d, markers=%d, prefix=%t, suffix=%t", len(middle), strings.Count(middle, "[REDACTED]"), strings.HasPrefix(joined, before), strings.HasSuffix(joined, after))
						}
						t.Setenv("OPENAI_API_KEY", "")
						tail, err := s.Execute(Command{Action: "tail", RunID: c.RunID})
						if err != nil {
							t.Fatal(err)
						}
						if tail != string(data) {
							t.Fatal("tail differs from persisted redacted events")
						}
						t.Setenv("OPENAI_API_KEY", secret)
					})
				}
			}
		}
	}
}

func TestCanonicalCredentialPendingAndNoiseWindow(t *testing.T) {
	secret := "Q9z-inert-credential-Z7!"
	t.Setenv("OPENAI_API_KEY", secret)
	for _, input := range []string{
		"Q9z-inert" + `\n`,
		"Q9z" + strings.Repeat(`\r\n\t`, maxLine) + "-inert-credential-Z7!",
		"Q9z" + strings.Repeat("'\"\\\n+\t", maxLine) + "-inert-credential-Z7!",
	} {
		s := NewStore(t.TempDir(), nil, "", "")
		if err := os.MkdirAll(s.runDir("one"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := s.write(record{ID: "one", Harness: "codex"}); err != nil {
			t.Fatal(err)
		}
		sink := &lineSink{s: s, id: "one"}
		for _, b := range []byte(input) {
			if _, err := sink.Write([]byte{b}); err != nil {
				t.Fatal(err)
			}
			if len(sink.pending) > sink.window {
				t.Fatal("raw matcher window exceeded bound")
			}
		}
		sink.flush()
		data, err := os.ReadFile(filepath.Join(s.runDir("one"), "events.ndjson"))
		if err != nil {
			t.Fatal(err)
		}
		var e struct{ Text string }
		if err := json.Unmarshal(data, &e); err != nil {
			t.Fatal(err)
		}
		if e.Text != "[REDACTED]" {
			t.Fatal("pending or noise-heavy credential leaked")
		}
	}
}

func TestCanonicalJSONWrappedWorkerNeverPersists(t *testing.T) {
	s, c := startFixture(t, "exit 0\n")
	secret := strings.Repeat("inert-json-worker/credential+", 12)
	t.Setenv("OPENAI_API_KEY", secret)
	if _, err := s.Start(c); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	script := "#!/usr/bin/python3\nimport os,base64,json,sys\nvalue=json.dumps({'type':'message','content':base64.encodebytes(os.environ['OPENAI_API_KEY'].encode()).decode()})+'\\n'\nfor b in value.encode():\n sys.stdout.buffer.write(bytes([b]))\n sys.stdout.buffer.flush()\n"
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	if err := s.Worker(c.RunID, c.Harness, c.Worktree); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENAI_API_KEY", "")
	data, err := os.ReadFile(filepath.Join(s.runDir(c.RunID), "events.ndjson"))
	if err != nil {
		t.Fatal(err)
	}
	tail, err := s.Execute(Command{Action: "tail", RunID: c.RunID})
	if err != nil {
		t.Fatal(err)
	}
	encoded := base64.StdEncoding.EncodeToString([]byte(secret))
	for _, text := range []string{string(data), tail} {
		if strings.Contains(text, encoded[76:152]) {
			t.Fatal("JSON-wrapped credential suffix exposed")
		}
		if !strings.Contains(text, "[REDACTED]") {
			t.Fatal("worker credential was not masked")
		}
	}
}

func TestCanonicalCredentialOrdinaryQuotedEOF(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "Q9z-inert-credential-Z7!")
	s := NewStore(t.TempDir(), nil, "", "")
	if err := os.MkdirAll(s.runDir("one"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := s.write(record{ID: "one", Harness: "codex"}); err != nil {
		t.Fatal(err)
	}
	sink := &lineSink{s: s, id: "one"}
	const ordinary = `ordinary Q9z text! "'`
	if _, err := sink.Write([]byte(ordinary)); err != nil {
		t.Fatal(err)
	}
	sink.flush()
	data, err := os.ReadFile(filepath.Join(s.runDir("one"), "events.ndjson"))
	if err != nil {
		t.Fatal(err)
	}
	var e struct{ Text string }
	if err := json.Unmarshal(data, &e); err != nil {
		t.Fatal(err)
	}
	if e.Text != ordinary {
		t.Fatal("ordinary suffix outside credential span was masked")
	}
}
