package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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
#include <time.h>
#include <unistd.h>

int main(int argc, char **argv) {
    if (argc != 5) return 10;
    if (strcmp(argv[4], "chain") != 0) {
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
					_ = os.WriteFile(stop, nil, 0600)
					_ = os.WriteFile(release, nil, 0600)
					// Keep the stop file present long enough for an escaped red-run
					// generation to observe it before TempDir removes the directory.
					time.Sleep(60 * time.Millisecond)
					select {
					case <-done:
					case <-time.After(15 * time.Second):
						t.Error("fixture worker did not finish during cleanup")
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
				before := chainCounterBytes(counter)
				time.Sleep(60 * time.Millisecond)
				after := chainCounterBytes(counter)
				proof, proofErr := os.ReadFile(r.ProofPath)
				boundProof := proofErr == nil && string(proof) == r.ProcessStart && r.ProcessStart != ""
				if boundProof && before != after {
					t.Errorf("supervisor certified a live fork chain: counter bytes %d -> %d", before, after)
				}
				if terminal(r.State) {
					if !boundProof || !r.Quiescent || r.LiveProcesses != 0 || before != after || cancelErr != nil {
						t.Fatalf("false terminal proof: state=%s quiescent=%v live=%d proof=%v cancel=%v counter=%d->%d", r.State, r.Quiescent, r.LiveProcesses, boundProof, cancelErr, before, after)
					}
				} else if r.State != "outcome_uncertain" || r.Quiescent || (cancelErr != nil && !errors.Is(cancelErr, ErrOutcomeUncertain)) {
					t.Fatalf("incomplete evidence did not retain UNKNOWN: state=%s quiescent=%v cancel=%v", r.State, r.Quiescent, cancelErr)
				}
				if _, err := os.Stat(s.leasePath(c.Worktree)); err != nil {
					t.Fatal("W2 custody hold was released", err)
				}
			})
		}
	}
}
