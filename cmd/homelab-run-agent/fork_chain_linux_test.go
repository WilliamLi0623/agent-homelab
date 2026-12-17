package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// Adapted from the independent W3 review's fork-chain reproduction. Each
// generation writes a counter, forks its replacement and exits. Re-exec with an
// empty environment and setsid remove both discovery shortcuts. The chain is
// bounded and has an independent stop file so even the red run cleans itself up.
const forkChainSource = `
#define _GNU_SOURCE
#include <fcntl.h>
#include <stdlib.h>
#include <string.h>
#include <sys/file.h>
#include <time.h>
#include <unistd.h>

int main(int argc, char **argv) {
    if (argc != 5) return 10;
    if (strcmp(argv[4], "chain") != 0) {
        // Keep this open file description across exec and every fork. Only the
        // last generation's exit releases the lock; the counter's first write
        // proves that acquisition happened before any generation could write.
        int lifetime = open(argv[1], O_WRONLY | O_CREAT | O_APPEND, 0600);
        if (lifetime < 0 || flock(lifetime, LOCK_EX) != 0) return 18;
        pid_t child = fork();
        if (child < 0) return 11;
        if (child > 0) {
            while (access(argv[2], F_OK) != 0) usleep(1000);
            return 0;
        }
        if (setsid() < 0) return 12;
        char *args[] = {argv[0], argv[1], argv[2], argv[3], "chain", NULL};
        char *env[] = {NULL};
        execve(argv[0], args, env);
        return 13;
    }
    struct timespec start, now;
    clock_gettime(CLOCK_MONOTONIC, &start);
    unsigned long counter = 0;
    for (;;) {
        clock_gettime(CLOCK_MONOTONIC, &now);
        if (now.tv_sec - start.tv_sec >= 20 || access(argv[3], F_OK) == 0) _exit(0);
        int fd = open(argv[1], O_WRONLY | O_CREAT | O_APPEND, 0600);
        if (fd < 0) _exit(14);
        ++counter;
        if (write(fd, &counter, sizeof(counter)) != sizeof(counter)) _exit(15);
        close(fd);
        usleep(200);
        pid_t child = fork();
        if (child < 0) _exit(16);
        if (child > 0) _exit(0);
        if (setsid() < 0) _exit(17);
    }
}
`

func buildForkChain(t *testing.T) string {
	t.Helper()
	cc, err := exec.LookPath("cc")
	if err != nil {
		t.Fatal("native fork-chain regression requires a C compiler")
	}
	dir := t.TempDir()
	source, binary := filepath.Join(dir, "chain.c"), filepath.Join(dir, "chain")
	if err := os.WriteFile(source, []byte(forkChainSource), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(cc, "-o", binary, source)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "TMPDIR=" + os.Getenv("TMPDIR"), "LANG=C"}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("compile native fixture: %v %s", err, out)
	}
	return binary
}

func chainCounterBytes(path string) int64 {
	st, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return st.Size()
}

func TestW3ForkChainQuiescence(t *testing.T) {
	binary := buildForkChain(t)
	for _, mode := range []string{"supervisor-cleanup", "cancel", "worker-budget", "supervisor-budget"} {
		// Repetition exercises different fork/exit interleavings in real /proc.
		for attempt := 0; attempt < 3; attempt++ {
			t.Run(fmt.Sprintf("%s/%d", mode, attempt), func(t *testing.T) {
				s, c := startFixture(t, "exit 0\n")
				if mode == "worker-budget" || mode == "supervisor-budget" {
					c.Request.RuntimeSeconds = 4
				}
				if _, err := s.Start(c); err != nil {
					t.Fatal(err)
				}
				if mode == "worker-budget" {
					s.now = func() time.Time { return time.Now().Add(2 * time.Second) }
				} else if mode == "supervisor-budget" {
					s.now = func() time.Time { return time.Now().Add(-time.Hour) }
				}
				dir := t.TempDir()
				counter, release, stop := filepath.Join(dir, "counter"), filepath.Join(dir, "release"), filepath.Join(dir, "stop")
				branchHarness(t, "exec "+shellQuote(binary)+" "+shellQuote(counter)+" "+shellQuote(release)+" "+shellQuote(stop)+" parent")
				done := make(chan error, 1)
				t.Cleanup(func() {
					for _, path := range []string{stop, release} {
						if err := os.WriteFile(path, nil, 0600); err != nil {
							t.Error(err)
						}
					}
					if err := waitForkChainWriters(s, c.RunID, done, counter, 15*time.Second); err != nil {
						t.Error(err)
					}
				})
				go func() { done <- s.Worker(c.RunID, c.Harness, c.Worktree); close(done) }()
				deadline := time.Now().Add(time.Second)
				for chainCounterBytes(counter) < 32 && time.Now().Before(deadline) {
					time.Sleep(time.Millisecond)
				}
				if chainCounterBytes(counter) < 32 {
					t.Fatal("fixture did not reach replacing-child barrier")
				}
				var cancelErr error
				if mode == "cancel" {
					_, cancelErr = s.Execute(mustVersionedRead(t, "cancel", c.RunID))
				} else if mode == "supervisor-cleanup" {
					if err := os.WriteFile(release, nil, 0600); err != nil {
						t.Fatal(err)
					}
				}
				select {
				case workerErr := <-done:
					t.Logf("worker result: %v", workerErr)
				case <-time.After(15 * time.Second):
					t.Fatal("worker exceeded budget and cleanup bound")
				}
				s.now = nil
				// Preserve the reviewer's real post-completion cancel reproduction.
				if mode == "supervisor-cleanup" {
					_, cancelErr = s.Execute(mustVersionedRead(t, "cancel", c.RunID))
				}
				r, err := s.reconcile(c.RunID)
				if err != nil {
					t.Fatal(err)
				}
				if err := checkForkChainQuiescence(r, cancelErr, func() bool {
					proof, err := os.ReadFile(r.ProofPath)
					return err == nil && string(proof) == r.ProcessStart && r.ProcessStart != ""
				}, func() int64 { return chainCounterBytes(counter) }, func() { time.Sleep(60 * time.Millisecond) }); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(s.leasePath(c.Worktree)); err != nil {
					t.Fatal("W2 custody hold was released", err)
				}
			})
		}
	}
}

func waitForkChainWriters(s *Store, id string, done <-chan error, counter string, timeout time.Duration) error {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	select {
	case <-done:
	case <-deadline.C:
		return fmt.Errorf("fixture worker did not finish: %w", context.DeadlineExceeded)
	}
	r, err := s.read(id)
	if err != nil {
		return err
	}
	if !r.WorkerStarted || (r.ProcessGroup == 0 && r.Quiescent) {
		return nil // No supervisor was spawned, and the worker can no longer launch one.
	}
	if r.ProcessGroup <= 0 || r.ProcessStart == "" || r.ProofPath == "" {
		return errors.New("fixture supervisor identity missing during cleanup")
	}
	// UNKNOWN can return before the supervisor's atomicFile(proof), which creates
	// .transaction-* and then renames it in the run directory. Join the worker
	// above, then require the pinned supervisor's exit and either its bound
	// child-exhaustion proof or the fixture's independent lifetime lock. A failed
	// supervisor can legitimately exit without proof and leave UNKNOWN behind.
	// This is teardown only: it must not reconcile away the oracle's UNKNOWN.
	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()
	for {
		alive, err := processAlive(processIdentity{PID: r.ProcessGroup, Start: r.ProcessStart})
		if err == nil && !alive {
			proof, err := readBounded(r.ProofPath, 256)
			if err == nil && string(proof) == r.ProcessStart {
				return nil
			}
			if forkChainExited(counter) {
				return nil
			}
		}
		select {
		case <-poll.C:
		case <-deadline.C:
			return fmt.Errorf("fixture supervisor or fork chain did not finish: %w", context.DeadlineExceeded)
		}
	}
}

func forkChainExited(counter string) bool {
	f, err := os.Open(counter)
	if err != nil {
		return false
	}
	defer f.Close()
	// An empty/missing counter has not acknowledged the initial lock acquisition.
	// Never mistake a not-yet-started chain for one that has finished.
	st, err := f.Stat()
	if err != nil || st.Size() == 0 {
		return false
	}
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil
}

func TestW3ForkChainCleanupWaitsForSupervisor(t *testing.T) {
	s, c := startFixture(t, "exit 0\n")
	c.Request.RuntimeSeconds = 4
	if _, err := s.Start(c); err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return time.Now().Add(2 * time.Second) }
	marker := filepath.Join(s.root, "ready")
	branchHarness(t, "echo $$ > "+shellQuote(marker)+"\nexec sleep 30")
	done := make(chan error, 1)
	var supervisor processIdentity
	t.Cleanup(func() {
		if supervisor.PID != 0 {
			if err := signalIdentity(supervisor, syscall.SIGCONT); err != nil {
				t.Error(err)
			}
		}
		// Also keep the failing-first run from leaving its paused writer behind.
		if r, err := s.read(c.RunID); err == nil && r.ProcessGroup != 0 {
			if err := quiesce(r); err != nil {
				t.Error("fixture supervisor did not quiesce", err)
			}
		}
		if err := waitForkChainWriters(s, c.RunID, done, "", 15*time.Second); err != nil {
			t.Error(err)
		}
	})
	go func() { done <- s.Worker(c.RunID, c.Harness, c.Worktree); close(done) }()
	waitW3PID(t, marker)
	r, err := s.read(c.RunID)
	if err != nil {
		t.Fatal(err)
	}
	supervisor = processIdentity{PID: r.ProcessGroup, Start: r.ProcessStart}
	if err := signalIdentity(supervisor, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, ErrOutcomeUncertain) {
			t.Fatal("paused supervisor did not leave the worker UNKNOWN", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("worker exceeded budget and cleanup bound")
	}
	r, err = s.read(c.RunID)
	if err != nil || r.State != "outcome_uncertain" || r.Quiescent {
		t.Fatal("incomplete supervisor evidence did not retain UNKNOWN", err)
	}
	if _, err := os.Stat(r.ProofPath); !os.IsNotExist(err) {
		t.Fatal("paused supervisor already published proof", err)
	}
	// Worker completion cannot allow TempDir removal while the real supervisor
	// still has its final atomicFile(proof) write ahead of it. SIGSTOP makes this
	// interleaving deterministic; the short bound tests refusal, not scheduling.
	if err := waitForkChainWriters(s, c.RunID, done, "", 100*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Error("cleanup accepted a pending supervisor proof write", err)
	}
	if err := signalIdentity(supervisor, syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	if err := waitForkChainWriters(s, c.RunID, done, "", 15*time.Second); err != nil {
		t.Fatal(err)
	}
	proof, err := os.ReadFile(r.ProofPath)
	if err != nil || string(proof) != r.ProcessStart {
		t.Fatal("cleanup returned before the supervisor published its bound proof", err)
	}
	if alive, err := processAlive(supervisor); err != nil || alive {
		t.Fatal("cleanup returned before the supervisor exited", err)
	}
	r, err = s.read(c.RunID)
	if err != nil || r.State != "outcome_uncertain" || r.Quiescent {
		t.Fatal("fixture cleanup changed the observed UNKNOWN result", err)
	}
}

func TestW3ForkChainCleanupRequiresEveryWriter(t *testing.T) {
	t.Parallel()
	self, _, _, err := processInfo(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	for _, pending := range []string{"worker", "supervisor", "unbound-proof"} {
		t.Run(pending, func(t *testing.T) {
			s, c := startFixture(t, "exit 0\n")
			if _, err := s.Start(c); err != nil {
				t.Fatal(err)
			}
			// A synthetic record pins this live test process; no worker is launched.
			r, err := s.update(c.RunID, func(r *record) error {
				r.WorkerStarted = true
				r.ProcessGroup, r.ProcessStart = self.PID, self.Start
				r.ProofPath = filepath.Join(s.runDir(c.RunID), "fixture-proof")
				if pending != "supervisor" {
					r.ProcessStart += "0" // This pinned identity is already absent.
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			proof := r.ProcessStart
			if pending == "unbound-proof" {
				proof = self.Start
			}
			if err := os.WriteFile(r.ProofPath, []byte(proof), 0600); err != nil {
				t.Fatal(err)
			}
			done := make(chan error)
			if pending != "worker" {
				close(done)
			}
			if err := waitForkChainWriters(s, c.RunID, done, "", 50*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatal("cleanup accepted incomplete writer evidence", err)
			}
		})
	}
}

func TestW3ForkChainCleanupWithoutProof(t *testing.T) {
	t.Parallel()
	binary := buildForkChain(t)
	s, c := startFixture(t, "exit 0\n")
	if _, err := s.Start(c); err != nil {
		t.Fatal(err)
	}
	self, _, _, err := processInfo(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	// Model a supervisor that exited without proof, while a real detached chain
	// remains. No worker is launched for this synthetic UNKNOWN record.
	r, err := s.update(c.RunID, func(r *record) error {
		r.State, r.WorkerStarted = "outcome_uncertain", true
		r.ProcessGroup, r.ProcessStart = self.PID, self.Start+"0"
		r.ProofPath = filepath.Join(s.runDir(c.RunID), "absent-proof")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	counter, release, stop := filepath.Join(dir, "counter"), filepath.Join(dir, "release"), filepath.Join(dir, "stop")
	cmd := exec.Command(binary, counter, release, stop, "parent")
	cmd.Env = []string{}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait(); close(done) }()
	t.Cleanup(func() {
		for _, path := range []string{stop, release} {
			if err := os.WriteFile(path, nil, 0600); err != nil {
				t.Error(err)
			}
		}
		if err := waitForkChainWriters(s, c.RunID, done, counter, 15*time.Second); err != nil {
			t.Error(err)
		}
	})
	ready := time.NewTicker(time.Millisecond)
	defer ready.Stop()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for chainCounterBytes(counter) < 32 {
		select {
		case <-ready.C:
		case <-deadline.C:
			t.Fatal("fixture did not reach replacing-child barrier")
		}
	}
	if err := os.WriteFile(release, nil, 0600); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("fixture parent did not exit")
	}
	// The parent is reaped: the lock must survive re-exec and replacing forks in
	// the detached generations, not just the original parent's lifetime.
	if err := waitForkChainWriters(s, c.RunID, done, counter, 100*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("cleanup accepted a live detached chain without proof", err)
	}
	if err := os.WriteFile(stop, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := waitForkChainWriters(s, c.RunID, done, counter, 15*time.Second); err != nil {
		t.Fatal("cleanup required proof after every fixture writer exited", err)
	}
	if _, err := os.Stat(r.ProofPath); !os.IsNotExist(err) {
		t.Fatal("fixture invented supervisor proof", err)
	}
	r, err = s.read(c.RunID)
	if err != nil || r.State != "outcome_uncertain" || r.Quiescent {
		t.Fatal("fixture cleanup changed UNKNOWN without supervisor proof", err)
	}
}

func checkForkChainQuiescence(r record, cancelErr error, readProof func() bool, counter func() int64, wait func()) error {
	// Observe proof before measuring activity: the worker can return UNKNOWN
	// while its supervisor is still cleaning up. Growth before that supervisor
	// publishes proof says nothing about activity after certified quiescence.
	boundProof := readProof()
	if terminal(r.State) {
		if !boundProof || !r.Quiescent || r.LiveProcesses != 0 || cancelErr != nil {
			return fmt.Errorf("false terminal proof: state=%s quiescent=%v live=%d proof=%v cancel=%v", r.State, r.Quiescent, r.LiveProcesses, boundProof, cancelErr)
		}
	} else if r.State != "outcome_uncertain" || r.Quiescent || (cancelErr != nil && !errors.Is(cancelErr, ErrOutcomeUncertain)) {
		return fmt.Errorf("incomplete evidence did not retain UNKNOWN: state=%s quiescent=%v cancel=%v", r.State, r.Quiescent, cancelErr)
	}
	if !boundProof {
		return nil // UNKNOWN is checked above; cleanup may still make progress.
	}
	before := counter()
	wait()
	after := counter()
	if before != after {
		return fmt.Errorf("supervisor certified a live fork chain: counter bytes %d -> %d", before, after)
	}
	return nil
}

func TestW3ForkChainObservationOrder(t *testing.T) {
	t.Parallel()
	for _, hasProof := range []bool{false, true} {
		t.Run(fmt.Sprintf("proof=%v", hasProof), func(t *testing.T) {
			var order string
			var count int64 = 32
			proof := hasProof
			err := checkForkChainQuiescence(record{State: "outcome_uncertain"}, ErrOutcomeUncertain, func() bool {
				order += "proof;"
				return proof
			}, func() int64 {
				order += "counter;"
				return count
			}, func() {
				order += "wait;"
				if !proof {
					// Cleanup finishes during the interval. All growth is BEFORE
					// proof, and UNKNOWN was the correct earlier observation.
					count++
					proof = true
				}
			})
			want := "proof;"
			if hasProof {
				want += "counter;wait;counter;"
			}
			if err != nil || order != want {
				t.Fatalf("oracle counted pre-proof activity: order=%s want=%s err=%v", order, want, err)
			}
		})
	}
}

func TestW3ForkChainObservationRejectsFalseProof(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		r         record
		proof     bool
		grow      bool
		cancelErr error
	}{
		{"growth-after-proof", record{State: "outcome_uncertain"}, true, true, ErrOutcomeUncertain},
		{"terminal-growth", record{State: "cancelled", Quiescent: true}, true, true, nil},
		{"terminal-without-proof", record{State: "cancelled", Quiescent: true}, false, false, nil},
		{"terminal-not-quiescent", record{State: "cancelled"}, true, false, nil},
		{"terminal-live-process", record{State: "cancelled", Quiescent: true, LiveProcesses: 1}, true, false, nil},
		{"terminal-cancel-error", record{State: "cancelled", Quiescent: true}, true, false, ErrOutcomeUncertain},
		{"unknown-quiescent", record{State: "outcome_uncertain", Quiescent: true}, false, false, nil},
		{"not-unknown", record{State: "running"}, false, false, nil},
		{"unexpected-cancel-error", record{State: "outcome_uncertain"}, false, false, os.ErrPermission},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var count int64 = 32
			err := checkForkChainQuiescence(tc.r, tc.cancelErr, func() bool { return tc.proof }, func() int64 { return count }, func() {
				if tc.grow {
					count++
				}
			})
			if err == nil {
				t.Fatal("oracle accepted incomplete evidence or post-proof counter growth")
			}
		})
	}
}
