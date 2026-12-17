package main

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func TestW3SupervisorCensusRequiresExhaustion(t *testing.T) {
	t.Parallel()
	// An empty /proc scan may miss a replacing child. Even a later ECHILD
	// observation cannot make a previous incomplete scan into a stable census.
	observations := []bool{false, true, false, true, true}
	calls := 0
	err := cleanupSupervisor(record{}, time.Now().Add(time.Second), func(record) ([]processIdentity, error) {
		return nil, nil
	}, func() (bool, error) {
		if calls >= len(observations) {
			return false, errors.New("unexpected extra reap")
		}
		exhausted := observations[calls]
		calls++
		return exhausted, nil
	})
	if err != nil || calls != len(observations) {
		t.Fatalf("incomplete census accepted: reap calls=%d err=%v", calls, err)
	}
	for _, failure := range []string{"children-remain", "census-error", "wait-error"} {
		t.Run(failure, func(t *testing.T) {
			err := cleanupSupervisor(record{}, time.Now().Add(40*time.Millisecond), func(record) ([]processIdentity, error) {
				if failure == "census-error" {
					return nil, os.ErrPermission
				}
				return nil, nil
			}, func() (bool, error) {
				if failure == "wait-error" {
					return false, syscall.EINVAL
				}
				return false, nil
			})
			if err == nil {
				t.Fatal("incomplete child-exhaustion evidence accepted")
			}
		})
	}
}

// Isolate wait4 from any subprocesses owned by the surrounding test suite.
func TestW3SubreaperExhaustion(t *testing.T) {
	t.Parallel()
	cmd := exec.Command(os.Args[0], "-test.run=^TestW3SubreaperExhaustionHelper$", "-test.v")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "TMPDIR=" + os.Getenv("TMPDIR"), "W3_REAP_HELPER=1"}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("child-exhaustion probe: %v\n%s", err, out)
	}
}

func TestW3SubreaperExhaustionHelper(t *testing.T) {
	t.Parallel()
	if os.Getenv("W3_REAP_HELPER") != "1" {
		return
	}
	child := exec.Command("/bin/sleep", "30")
	child.Env = []string{}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer child.Wait()
	defer child.Process.Kill()
	if exhausted, err := reapChildren(); err != nil || exhausted {
		t.Fatalf("wait4 with a live child reported exhaustion: exhausted=%v err=%v", exhausted, err)
	}
	// Deterministically model a census that omitted that still-live child.
	emptyScan := func(record) ([]processIdentity, error) { return nil, nil }
	if err := cleanupSupervisor(record{}, time.Now().Add(40*time.Millisecond), emptyScan, reapChildren); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatalf("missed live child did not retain UNKNOWN: %v", err)
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := cleanupSupervisor(record{}, time.Now().Add(time.Second), emptyScan, reapChildren); err != nil {
		t.Fatal("could not establish ECHILD after reaping", err)
	}
}

func TestW3CancelWaitsForSupervisorProof(t *testing.T) {
	s, c := startFixture(t, "exit 0\n")
	if _, err := s.Start(c); err != nil {
		t.Fatal(err)
	}
	marker := s.root + "/ready"
	branchHarness(t, "echo $$ > "+shellQuote(marker)+"\nexec sleep 30")
	done := make(chan error, 1)
	go func() { done <- s.Worker(c.RunID, c.Harness, c.Worktree); close(done) }()
	child := waitW3PID(t, marker)
	r, err := s.read(c.RunID)
	if err != nil {
		t.Fatal(err)
	}
	supervisor := processIdentity{PID: r.ProcessGroup, Start: r.ProcessStart}
	t.Cleanup(func() {
		_ = signalIdentity(supervisor, syscall.SIGCONT)
		_ = killIdentity(child)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("fixture worker did not finish")
		}
	})
	if err := signalIdentity(supervisor, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	// The descendant can be killed, but the paused subreaper cannot yet reap
	// it. An empty live-process census must not let cancellation kill the
	// supervisor and replace its authoritative exhaustion evidence.
	if _, err := s.Execute(mustVersionedRead(t, "cancel", c.RunID)); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal("cancellation accepted before subreaper exhaustion", err)
	}
	r, err = s.read(c.RunID)
	if err != nil || r.State != "outcome_uncertain" || r.Quiescent || r.CancelReceipt != c.Request.CancellationReceipt() {
		t.Fatalf("missing proof did not persist UNKNOWN: state=%s quiescent=%v err=%v", r.State, r.Quiescent, err)
	}
	if _, err := os.Stat(r.ProofPath); !os.IsNotExist(err) {
		t.Fatal("paused supervisor wrote a proof", err)
	}
	if err := signalIdentity(supervisor, syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("resumed subreaper did not finish cleanup")
	}
	r, err = s.reconcile(c.RunID)
	if err != nil || r.State != "cancelled" || !r.Quiescent || r.LiveProcesses != 0 {
		t.Fatal("authoritative readback did not acknowledge cancellation", err)
	}
}
