package main

import (
	"encoding/base64"
	"encoding/json"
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
	store := NewStore(filepath.Join(root, "state"), []string{root}, tmux, "")
	store.host, store.workerID = "example.invalid", 3000
	return store, boundCommand(t, Command{ProtocolVersion: 1, Action: "start", RunID: "one", Harness: "codex", Worktree: work})
}
func TestReviewWorktreeSingleWriter(t *testing.T) {
	t.Parallel()
	s, c := startFixture(t, "exit 0\n")
	if _, err := s.Start(c); err != nil {
		t.Fatal(err)
	}
	c.RunID = "two"
	c = boundCommand(t, c)
	other := NewStore(s.root, s.roots, s.tmux, "")
	other.host, other.workerID = s.host, s.workerID
	if _, err := other.Start(c); err == nil {
		t.Fatal("second run acquired same worktree")
	}
}
func TestReviewRejectDotDot(t *testing.T) {
	t.Parallel()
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
	if _, err := s.Start(c); err != nil {
		t.Fatal(err)
	}
	if err := s.Worker(c.RunID, c.Harness, c.Worktree); err != nil {
		t.Fatal(err)
	}
	b, err := s.Execute(Command{ProtocolVersion: 1, Action: "tail", RunID: c.RunID})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(b, secret) || strings.Contains(b, base64.StdEncoding.EncodeToString([]byte(secret))) {
		t.Fatal("injected value exposed")
	}
}
func TestReviewLaunchFailureIsUncertain(t *testing.T) {
	t.Parallel()
	s, c := startFixture(t, "exit 1\n")
	r, err := s.Start(c)
	if err == nil || r.State != "outcome_uncertain" {
		t.Fatalf("ambiguous launch state=%q err=%v", r.State, err)
	}
	next := c
	next.RunID = "two"
	next.Request.RunID = next.RunID
	if _, err := s.Start(next); err == nil {
		t.Fatal("uncertain worktree lease released")
	}
}
func TestReviewWorkerExecFailureSettles(t *testing.T) {
	s, c := startFixture(t, "exit 0\n")
	os.MkdirAll(s.runDir(c.RunID), 0700)
	s.write(boundRecord(record{ID: c.RunID, Worktree: c.Worktree, Harness: c.Harness, Base: c.Request.Base, State: "running"}))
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
	t.Parallel()
	root := t.TempDir()
	s := NewStore(root, []string{root}, "", "")
	os.Mkdir(s.runDir("one"), 0700)
	if err := s.write(boundRecord(record{ID: "one", State: "running"})); err != nil {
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
	t.Parallel()
	s, c := startFixture(t, "exit 0\n")
	os.MkdirAll(s.runDir(c.RunID), 0700)
	s.write(boundRecord(record{ID: c.RunID, Worktree: c.Worktree, Harness: c.Harness, Base: c.Request.Base, State: "running"}))
	out, err := s.Execute(Command{ProtocolVersion: 1, Action: "reconcile", RunID: c.RunID})
	if err != nil {
		t.Fatal(err)
	}
	var r runStatus
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatal(err)
	}
	if r.State == "running" {
		t.Fatal("unproven state echoed")
	}
}
func TestReviewCollectPinsBranchAndIncludesMetadata(t *testing.T) {
	t.Parallel()
	s, c := startFixture(t, "exit 0\n")
	r, err := s.Start(c)
	if err != nil {
		t.Fatal(err)
	}
	code := 7
	r.State = "finished"
	r.Quiescent = true
	r.ResultCommit = r.Base
	r.ExitCode = &code
	if err := s.write(r); err != nil {
		t.Fatal(err)
	}
	if err := s.append(c.RunID, "harness_output"); err != nil {
		t.Fatal(err)
	}
	out, err := fixtureGit("-C", c.Worktree, "symbolic-ref", "HEAD", "refs/heads/other").CombinedOutput()
	if err != nil {
		t.Fatal(err, string(out))
	}
	if result, err := s.Execute(Command{ProtocolVersion: 1, Action: "collect", RunID: c.RunID}); err == nil || result != "" {
		t.Fatal("collection accepted a different symbolic HEAD")
	}
	// Collection must not repair the live HEAD to make an old result match.
	if got := branchGit(t, c.Worktree, "symbolic-ref", "HEAD"); got != "refs/heads/other" {
		t.Fatal("collection changed the live HEAD")
	}
	branchGit(t, c.Worktree, "symbolic-ref", "HEAD", r.Branch)
	result, err := s.Execute(Command{ProtocolVersion: 1, Action: "collect", RunID: c.RunID})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result, "harness_output") || !strings.Contains(result, "exit_code") || !strings.Contains(result, "sha256") {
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
	refs, err := fixtureGit("bundle", "list-heads", filepath.Join(s.root, payload.Bundle.Path)).CombinedOutput()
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
	s.write(boundRecord(record{ID: c.RunID, Worktree: c.Worktree, Harness: c.Harness, Base: c.Request.Base, State: "running"}))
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
	_, err := s.Execute(Command{ProtocolVersion: 1, Action: "cancel", RunID: c.RunID})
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
	if _, err := s.Start(c); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "ready")
	branchHarness(t, "echo $$ > "+shellQuote(marker)+"\nexec sleep 30")
	done := make(chan error, 1)
	go func() { done <- s.Worker(c.RunID, c.Harness, c.Worktree); close(done) }()
	p := waitW3PID(t, marker)
	t.Cleanup(func() {
		_ = killIdentity(p)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("fixture worker did not finish")
		}
	})
	// A stale terminal label is not proof. Use the real supervisor so that
	// cancellation must obtain child exhaustion before acknowledging success.
	if _, err := s.update(c.RunID, func(r *record) error { r.State = "finished"; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Execute(Command{ProtocolVersion: 1, Action: "cancel", RunID: c.RunID}); err != nil {
		t.Fatal(err)
	}
	if processAliveForTest(p.PID) {
		t.Fatal("finished record left live process")
	}
}
func TestReviewReusedPIDIsNeverSignalled(t *testing.T) {
	t.Parallel()
	s, c := startFixture(t, "exit 0\n")
	cmd := exec.Command("/bin/sleep", "30")
	cmd.Env = []string{}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Wait()
	defer cmd.Process.Kill()
	os.MkdirAll(s.runDir(c.RunID), 0700)
	if err := s.write(boundRecord(record{ID: c.RunID, Worktree: c.Worktree, Harness: c.Harness, State: "finished", ProcessGroup: cmd.Process.Pid, ProcessStart: "wrong-start", WorkerStarted: true})); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Execute(Command{ProtocolVersion: 1, Action: "cancel", RunID: c.RunID}); err == nil {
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
	if _, err := s.Start(c); err != nil {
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
	t.Parallel()
	s, c := startFixture(t, "exit 0\n")
	r, err := s.Start(c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Execute(Command{ProtocolVersion: 1, Action: "cancel", RunID: c.RunID}); err == nil {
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
	c.Request.RunID = c.RunID
	if _, err = s.Start(c); err == nil {
		t.Fatal("quiescence without custody released lease")
	}
}
func TestReviewDuplicateParametersConflict(t *testing.T) {
	t.Parallel()
	s, c := startFixture(t, "exit 0\n")
	if _, err := s.Start(c); err != nil {
		t.Fatal(err)
	}
	c.Harness = "opencode"
	c.Request.Harness = c.Harness
	if _, err := s.Start(c); err == nil {
		t.Fatal("run identity conflict accepted")
	}
}
func TestReviewStoreProcessHelper(t *testing.T) {
	t.Parallel()
	root := os.Getenv("P3_TEST_STORE")
	if root == "" {
		return
	}
	s := NewStore(root, []string{os.Getenv("P3_TEST_ROOT")}, os.Getenv("P3_TEST_TMUX"), "")
	s.host, s.workerID = "example.invalid", 3000
	_, err := s.Start(boundCommand(t, Command{ProtocolVersion: 1, Action: "start", RunID: os.Getenv("P3_TEST_ID"), Harness: "codex", Worktree: os.Getenv("P3_TEST_WORK")}))
	if err != nil {
		os.Exit(11)
	}
	os.Exit(0)
}
func TestReviewIndependentProcessLease(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	s, c := startFixture(t, "exit 0\n")
	r, err := s.Start(c)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sleep", "30")
	cmd.Env = []string{}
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
	if _, err = s.Execute(Command{ProtocolVersion: 1, Action: "cancel", RunID: c.RunID}); err == nil {
		t.Fatal("missing supervisor proof settled cancellation")
	}
	c.RunID = "replacement"
	c.Request.RunID = c.RunID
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
	if _, err := s.Start(c); err != nil {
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
	t.Parallel()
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
	c = boundCommand(t, c)
	if _, err := s.Start(c); err == nil {
		t.Fatal("completion without custody released lease")
	}
	git("update-ref", "refs/heads/run", later)
	for i := 0; i < 2; i++ {
		if result, err := s.Execute(Command{ProtocolVersion: 1, Action: "collect", RunID: "one"}); err == nil || result != "" {
			t.Fatal("collection accepted another run's branch tip")
		}
		if git("rev-parse", "refs/heads/run") != later {
			t.Fatal("collection changed another run's branch tip")
		}
	}
	// Restore only the temporary fixture to verify the immutable bundle still
	// excludes later objects once the recorded branch/result identity matches.
	git("update-ref", "refs/heads/run", own)
	for i := 0; i < 2; i++ {
		result, err := s.Execute(Command{ProtocolVersion: 1, Action: "collect", RunID: "one"})
		if err != nil {
			t.Fatal(err)
		}
		var payload struct{ Bundle struct{ Path string } }
		if err := json.Unmarshal([]byte(result), &payload); err != nil {
			t.Fatal(err)
		}
		heads, err := fixtureGit("bundle", "list-heads", filepath.Join(s.root, payload.Bundle.Path)).CombinedOutput()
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
		if err := fixtureGit("-C", dest, "fetch", "--quiet", filepath.Join(s.root, payload.Bundle.Path), "refs/heads/run").Run(); err != nil {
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
	c.Request.RunID = c.RunID
	if _, err := s.Start(c); err == nil {
		t.Fatal("unresolved result released lease")
	}
	if _, err := s.Execute(Command{ProtocolVersion: 1, Action: "collect", RunID: "one"}); err == nil {
		t.Fatal("unresolved result collected")
	}
}

func TestJSONWrappedWorkerNeverPersists(t *testing.T) {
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
	tail, err := s.Execute(Command{ProtocolVersion: 1, Action: "tail", RunID: c.RunID})
	if err != nil {
		t.Fatal(err)
	}
	encoded := base64.StdEncoding.EncodeToString([]byte(secret))
	for _, text := range []string{string(data), tail} {
		if strings.Contains(text, encoded[76:152]) {
			t.Fatal("JSON-wrapped credential suffix exposed")
		}
		if !strings.Contains(text, "harness_output") {
			t.Fatal("worker output was not counted")
		}
	}
}
