package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestW3BudgetRefusalBeforeIntent(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"runtime_seconds", "file_size_bytes"} {
		for _, value := range []int64{0, -1, 1 << 40} {
			s, c := startFixture(t, "exit 0\n")
			wire := boundWire(t, c)
			wire[field] = value
			b, _ := json.Marshal(wire)
			parsed, err := ParseCommand("start --protocol-version 1 --request " + base64.RawURLEncoding.EncodeToString(b))
			if err == nil {
				_, err = s.Start(parsed)
			}
			if err == nil {
				t.Fatalf("%s=%d admitted", field, value)
			}
			if _, err := os.Stat(s.recordPath(c.RunID)); !os.IsNotExist(err) {
				t.Fatal("invalid budget created intent")
			}
		}
	}
}

func TestW3BudgetExpirySurvivesRestart(t *testing.T) {
	s, c := startFixture(t, "exit 0\n")
	clock := time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return clock }
	r, err := s.Start(c)
	if err != nil {
		t.Fatal(err)
	}
	restarted := NewStore(s.root, s.roots, s.tmux, "")
	restarted.host, restarted.workerID = s.host, s.workerID
	restarted.now = func() time.Time { return clock }
	clock = clock.Add(time.Minute)
	observed, err := restarted.reconcile(c.RunID)
	if err != nil || observed.Created != r.Created || !observed.CancelRequested || terminal(observed.State) {
		t.Fatal("expiry must persist intent and remain UNKNOWN before admission", err)
	}
	marker := filepath.Join(t.TempDir(), "launched")
	branchHarness(t, "touch "+shellQuote(marker))
	if err := restarted.Worker(c.RunID, c.Harness, c.Worktree); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("expired late worker launched")
	}
	// A backward clock after restart cannot clear durable cancellation.
	clock = r.Created
	got, err := restarted.reconcile(c.RunID)
	if err != nil || got.State != "cancelled" || !got.Quiescent {
		t.Fatal("expiry was reset", err)
	}
}

func TestW3RunningBudgetExpires(t *testing.T) {
	s, c := startFixture(t, "exit 0\n")
	c.Request.RuntimeSeconds = 2
	if _, err := s.Start(c); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "ready")
	branchHarness(t, "echo $$ > "+shellQuote(marker)+"\nexec sleep 30")
	done := make(chan error, 1)
	go func() { done <- s.Worker(c.RunID, c.Harness, c.Worktree) }()
	p := waitW3PID(t, marker)
	select {
	case <-done:
	case <-time.After(8 * time.Second):
		t.Fatal("runtime budget did not bound worker")
	}
	if processAliveForTest(p.PID) {
		t.Fatal("expired harness survived")
	}
	r, err := s.reconcile(c.RunID)
	if err != nil || !r.CancelRequested || r.State == "finished" {
		t.Fatal("expiry reported successful completion", err)
	}
}

func TestW3HardFileBudgetInherited(t *testing.T) {
	s, c := startFixture(t, "exit 0\n")
	if _, err := s.Start(c); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	result, limit := filepath.Join(bin, "result"), filepath.Join(bin, "limit")
	script := "#!/usr/bin/python3\nimport os,resource,signal\n" +
		"assert resource.getrlimit(resource.RLIMIT_FSIZE)==(1048576,1048576)\n" +
		"try:\n resource.setrlimit(resource.RLIMIT_FSIZE,(2097152,2097152))\n raise AssertionError('raised hard limit')\nexcept ValueError:\n pass\n" +
		"if os.fork()==0:\n signal.signal(signal.SIGXFSZ,signal.SIG_IGN)\n" +
		" open(" + strconvQuote(limit) + ",'w').write('inherited')\n" +
		" try:\n  with open(" + strconvQuote(result) + ",'wb') as f: f.write(b'x'*2097152)\n except OSError:\n  pass\n os._exit(0)\n" +
		"os.wait()\n"
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	if err := s.Worker(c.RunID, c.Harness, c.Worktree); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(result)
	if err != nil || st.Size() != 1<<20 {
		t.Fatal("hard file limit was not enforced on descendant", err)
	}
	if _, err := os.Stat(limit); err != nil {
		t.Fatal("descendant did not execute", err)
	}
}

// The helper exits at a precise crash boundary, without unwinding the worker.
func TestW3SpawnCrashHelper(t *testing.T) {
	t.Parallel()
	if os.Getenv("W3_CRASH_HELPER") != "1" {
		return
	}
	s := NewStore(os.Getenv("W3_STATE"), []string{os.Getenv("W3_WORK")}, "", "")
	s.host, s.workerID = "example.invalid", 3000
	s.afterSpawn = func() { os.Exit(0) }
	_ = s.Worker("one", "codex", os.Getenv("W3_WORK"))
	os.Exit(2)
}

func TestW3SpawnCrashNeverReplaysHarness(t *testing.T) {
	s, c := startFixture(t, "exit 0\n")
	if _, err := s.Start(c); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "launched")
	branchHarness(t, "touch "+shellQuote(marker))
	cmd := exec.Command(os.Args[0], "-test.run=^TestW3SpawnCrashHelper$")
	cmd.Env = append(os.Environ(), "W3_CRASH_HELPER=1", "W3_STATE="+s.root, "W3_WORK="+c.Worktree)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("crash helper: %v %s", err, out)
	}
	r, err := s.read(c.RunID)
	if err != nil || !r.WorkerStarted || r.ProcessGroup != 0 || r.State != "outcome_uncertain" {
		t.Fatal("spawn intent was not durable before crash", err)
	}
	if err := s.Worker(c.RunID, c.Harness, c.Worktree); err == nil {
		t.Fatal("crashed admission replayed")
	}
	if _, err := s.Execute(mustVersionedRead(t, "cancel", c.RunID)); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal("unbound spawn settled", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("harness ran without durable process identity")
	}
}

func TestW3SpawnCancelBarrier(t *testing.T) {
	s, c := startFixture(t, "exit 0\n")
	if _, err := s.Start(c); err != nil {
		t.Fatal(err)
	}
	entered, resume := make(chan struct{}), make(chan struct{})
	s.beforeSpawn = func() { close(entered); <-resume }
	branchHarness(t, "exec sleep 30")
	workerDone := make(chan error, 1)
	go func() { workerDone <- s.Worker(c.RunID, c.Harness, c.Worktree) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("spawn barrier not reached")
	}
	r, err := s.read(c.RunID)
	if err != nil || !r.WorkerStarted || r.ProcessGroup != 0 {
		close(resume)
		t.Fatal("spawn intent missing at barrier", err)
	}
	cancelDone, cancelEntered := make(chan error, 1), make(chan struct{})
	go func() {
		close(cancelEntered)
		_, err := s.Execute(mustVersionedRead(t, "cancel", c.RunID))
		cancelDone <- err
	}()
	<-cancelEntered
	close(resume)
	select {
	case err := <-cancelDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("cancel blocked")
	}
	select {
	case <-workerDone:
	case <-time.After(5 * time.Second):
		t.Fatal("worker blocked")
	}
	r, err = s.reconcile(c.RunID)
	if err != nil || r.State != "cancelled" || !r.Quiescent || r.LiveProcesses != 0 {
		t.Fatal("cancel lacked terminal proof", err)
	}
}

func waitW3PID(t *testing.T, marker string) processIdentity {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		b, _ := os.ReadFile(marker)
		pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err == nil {
			p, _, _, err := processInfo(pid)
			if err == nil {
				t.Cleanup(func() { _ = killIdentity(p) })
				return p
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("explicit child readiness marker missing")
	return processIdentity{}
}

func TestW3DetachedPipeCancellationAndSupervisorLoss(t *testing.T) {
	for _, loss := range []bool{false, true} {
		t.Run(strconv.FormatBool(loss), func(t *testing.T) {
			s, c := startFixture(t, "exit 0\n")
			if _, err := s.Start(c); err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(t.TempDir(), "child-ready")
			bin := t.TempDir()
			// Child clears its environment and changes session, retaining pipes.
			child := "import os,time;open(" + strconvQuote(marker) + ",'w').write(str(os.getpid()));time.sleep(30)"
			script := "#!/usr/bin/python3\nimport os,time\nif os.fork()==0:\n os.setsid()\n os.execve('/usr/bin/python3',['python3','-c'," + strconvQuote(child) + "],{})\ntime.sleep(30)\n"
			if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
			done := make(chan error, 1)
			go func() { done <- s.Worker(c.RunID, c.Harness, c.Worktree) }()
			childID := waitW3PID(t, marker)
			r, err := s.read(c.RunID)
			if err != nil {
				t.Fatal(err)
			}
			if loss {
				// Save the other descendants for fixture cleanup before removing
				// the subreaper ancestry which the product must not invent later.
				ps, err := ownedProcesses(r)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					for _, p := range ps {
						_ = killIdentity(p)
					}
				})
				if err := signalIdentity(processIdentity{PID: r.ProcessGroup, Start: r.ProcessStart}, syscall.SIGKILL); err != nil {
					t.Fatal(err)
				}
				select {
				case <-done:
				case <-time.After(5 * time.Second):
					t.Fatal("supervisor loss blocked inherited pipes")
				}
				got, err := s.reconcile(c.RunID)
				if err != nil || got.State != "outcome_uncertain" {
					t.Fatal("live descendants after supervisor loss must remain UNKNOWN", err)
				}
			}
			_, err = s.Execute(mustVersionedRead(t, "cancel", c.RunID))
			if loss {
				if !errors.Is(err, ErrOutcomeUncertain) {
					t.Fatal("supervisor loss falsely proved quiescence", err)
				}
				got, err := s.reconcile(c.RunID)
				if err != nil || terminal(got.State) {
					t.Fatal("lost supervisor became terminal", err)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				select {
				case <-done:
				case <-time.After(5 * time.Second):
					t.Fatal("inherited pipes blocked cancellation")
				}
				if processAliveForTest(childID.PID) {
					t.Fatal("terminal cancellation left detached descendant alive")
				}
			}
		})
	}
}

func TestW3BudgetBoundToRequest(t *testing.T) {
	t.Parallel()
	s, c := startFixture(t, "exit 0\n")
	wire := boundWire(t, c)
	wire["runtime_seconds"], wire["file_size_bytes"] = 60, 1<<20
	c = wireCommand(t, wire)
	if _, err := s.Start(c); err != nil {
		t.Fatal(err)
	}
	wire["runtime_seconds"] = 61
	changed := wireCommand(t, wire)
	if changed.Request.Hash() == c.Request.Hash() {
		t.Fatal("budget absent from hash")
	}
	if _, err := s.Start(changed); err == nil {
		t.Fatal("budget changed under existing run")
	}
}

func TestW3CancelReceiptSurvivesLateWorker(t *testing.T) {
	s, c := startFixture(t, "exit 0\n")
	if _, err := s.Start(c); err != nil {
		t.Fatal(err)
	}
	out, err := s.Execute(mustVersionedRead(t, "cancel", c.RunID))
	if !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal("unacknowledged worker must remain UNKNOWN", err)
	}
	var receipt map[string]any
	if json.Unmarshal([]byte(out), &receipt) != nil || receipt["cancel_receipt"] == nil {
		t.Fatal("missing durable cancellation receipt")
	}
	restarted := NewStore(s.root, s.roots, s.tmux, "")
	restarted.host, restarted.workerID = s.host, s.workerID
	marker := filepath.Join(t.TempDir(), "launched")
	branchHarness(t, "touch "+shellQuote(marker))
	if err := restarted.Worker(c.RunID, c.Harness, c.Worktree); err != nil {
		t.Fatal(err)
	}
	out, err = restarted.Execute(mustVersionedRead(t, "status", c.RunID))
	var status map[string]any
	if err != nil || json.Unmarshal([]byte(out), &status) != nil || status["state"] != "cancelled" || status["cancel_receipt"] != receipt["cancel_receipt"] || status["quiescent"] != true {
		t.Fatal("cancellation acknowledgement lost", err, out)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("late worker ran harness")
	}
	if _, err := os.Stat(s.leasePath(c.Worktree)); err != nil {
		t.Fatal("cancel released W2 custody hold", err)
	}
}
