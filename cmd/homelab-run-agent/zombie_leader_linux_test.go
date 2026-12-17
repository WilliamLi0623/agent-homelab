package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// SYS_exit exits only the calling thread. The group leader becomes a zombie
// while the pthread remains live. The detached variant also removes the token
// and process-group shortcuts, leaving the supervisor's subreaper ancestry.
const zombieLeaderSource = `
#define _GNU_SOURCE
#include <pthread.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/syscall.h>
#include <unistd.h>

static pthread_barrier_t ready;
static const char *marker;

static void *live_thread(void *unused) {
    FILE *f = fopen(marker, "w");
    if (!f) _exit(10);
    fprintf(f, "%d %ld\n", getpid(), syscall(SYS_gettid));
    if (fclose(f)) _exit(11);
    pthread_barrier_wait(&ready);
    for (;;) pause();
    return NULL;
}

int main(int argc, char **argv) {
    if (argc != 4) return 12;
    marker = argv[1];
    if (strcmp(argv[3], "detached") == 0) {
        pid_t child = fork();
        if (child < 0) return 13;
        if (child > 0) {
            while (access(argv[2], F_OK) != 0) usleep(1000);
            return 0;
        }
        if (setsid() < 0 || clearenv() != 0) return 14;
    }
    pthread_t thread;
    if (pthread_barrier_init(&ready, NULL, 2) != 0) return 15;
    if (pthread_create(&thread, NULL, live_thread, NULL) != 0) return 16;
    pthread_barrier_wait(&ready);
    syscall(SYS_exit, 0);
    return 17;
}
`

func buildZombieLeader(t *testing.T) string {
	t.Helper()
	cc, err := exec.LookPath("cc")
	if err != nil {
		t.Fatal("native zombie-leader regression requires a C compiler")
	}
	dir := t.TempDir()
	source, binary := filepath.Join(dir, "zombie.c"), filepath.Join(dir, "zombie")
	if err := os.WriteFile(source, []byte(zombieLeaderSource), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(cc, "-pthread", "-o", binary, source)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "TMPDIR=" + os.Getenv("TMPDIR"), "LANG=C"}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("compile native fixture: %v %s", err, out)
	}
	return binary
}

// Read the actual task, independently of the product's leader-based helpers.
func zombieTaskLive(t *testing.T, pid, tid int) bool {
	t.Helper()
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/task/%d/stat", pid, tid))
	if os.IsNotExist(err) {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	i := strings.LastIndex(string(b), ") ")
	if i < 0 || len(b) <= i+2 {
		t.Fatal("invalid task stat")
	}
	return b[i+2] != 'Z' && b[i+2] != 'X'
}

func waitZombieLeader(t *testing.T, marker string) (processIdentity, int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		b, _ := os.ReadFile(marker)
		var pid, tid int
		if n, _ := fmt.Sscanf(string(b), "%d %d", &pid, &tid); n == 2 {
			p, _, state, err := processInfo(pid)
			if err == nil && state == 'Z' && zombieTaskLive(t, pid, tid) {
				t.Log("precondition: zombie group leader with a live pthread")
				return p, tid
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("fixture did not reach zombie-leader/live-thread barrier")
	return processIdentity{}, 0
}

func TestW3ZombieLeaderLifecycle(t *testing.T) {
	binary := buildZombieLeader(t)
	for _, mode := range []string{"cancel", "cancel-detached", "supervisor-cleanup", "worker-budget", "supervisor-budget"} {
		t.Run(mode, func(t *testing.T) {
			s, c := startFixture(t, "exit 0\n")
			if strings.HasSuffix(mode, "budget") {
				c.Request.RuntimeSeconds = 4
			}
			if _, err := s.Start(c); err != nil {
				t.Fatal(err)
			}
			// Separate the two deadline paths: expire the worker first, or leave
			// its clock behind so only the private supervisor enforces expiry.
			if mode == "worker-budget" {
				s.now = func() time.Time { return time.Now().Add(2 * time.Second) }
			} else if mode == "supervisor-budget" {
				s.now = func() time.Time { return time.Now().Add(-time.Hour) }
			}
			dir := t.TempDir()
			marker, release := filepath.Join(dir, "ready"), filepath.Join(dir, "release")
			kind := "detached"
			if mode == "cancel" {
				kind = "direct"
			}
			branchHarness(t, "exec "+shellQuote(binary)+" "+shellQuote(marker)+" "+shellQuote(release)+" "+kind)
			done := make(chan error, 1)
			// Cleanup deliberately avoids the product's signal/liveness helpers,
			// so the failing pre-fix run cannot strand the synthetic pthread.
			t.Cleanup(func() {
				b, _ := os.ReadFile(marker)
				var pid, tid int
				if n, _ := fmt.Sscanf(string(b), "%d %d", &pid, &tid); n == 2 && zombieTaskLive(t, pid, tid) {
					_ = syscall.Kill(pid, syscall.SIGKILL)
				}
				_ = os.WriteFile(release, nil, 0600)
				select {
				case <-done:
				case <-time.After(6 * time.Second):
					t.Error("fixture worker did not exit during cleanup")
				}
			})
			go func() { done <- s.Worker(c.RunID, c.Harness, c.Worktree); close(done) }()
			p, tid := waitZombieLeader(t, marker)
			r, err := s.read(c.RunID)
			if err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "cancel", "cancel-detached":
				_, err = s.Execute(mustVersionedRead(t, "cancel", c.RunID))
				if err != nil {
					t.Errorf("cancel: %v", err)
				}
			case "supervisor-cleanup":
				if err := os.WriteFile(release, nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case workerErr := <-done:
				t.Logf("worker result: %v", workerErr)
			case <-time.After(10 * time.Second):
				t.Fatal("worker did not finish within cleanup/budget bound")
			}
			if zombieTaskLive(t, p.PID, tid) {
				t.Error("terminal quiescence left a descendant pthread alive")
			}
			if mode == "supervisor-cleanup" || mode == "supervisor-budget" {
				proof, err := os.ReadFile(r.ProofPath)
				if err != nil || string(proof) != r.ProcessStart {
					t.Error("supervisor did not publish its bound cleanup proof", err)
				}
			}
			// Restore wall time for readback after testing supervisor-only expiry.
			s.now = nil
			got, err := s.reconcile(c.RunID)
			if err != nil || !terminal(got.State) || !got.Quiescent || got.LiveProcesses != 0 {
				t.Fatalf("missing terminal proof: state=%s quiescent=%v live=%d err=%v", got.State, got.Quiescent, got.LiveProcesses, err)
			}
			if strings.HasPrefix(mode, "cancel") || mode == "worker-budget" {
				if got.State != "cancelled" || got.CancelReceipt != c.Request.CancellationReceipt() {
					t.Error("cancellation lost its bound receipt")
				}
			}
			if mode == "supervisor-budget" && (got.ExitCode == nil || *got.ExitCode == 0) {
				t.Error("supervisor expiry reported a successful harness exit")
			}
			if _, err := os.Stat(s.leasePath(c.Worktree)); err != nil {
				t.Fatal("W2 custody hold was released", err)
			}
		})
	}
}

func TestW3ZombieLeaderSignalIdentity(t *testing.T) {
	t.Parallel()
	binary := buildZombieLeader(t)
	dir := t.TempDir()
	marker := filepath.Join(dir, "ready")
	cmd := exec.Command(binary, marker, filepath.Join(dir, "release"), "direct")
	cmd.Env = []string{}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	p, tid := waitZombieLeader(t, marker)
	wrong := p
	wrong.Start += "0"
	if err := signalIdentity(wrong, syscall.SIGKILL); err != nil || !zombieTaskLive(t, p.PID, tid) {
		t.Fatal("mismatched pinned identity signalled the thread group", err)
	}
	if err := killIdentity(p); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for zombieTaskLive(t, p.PID, tid) && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if zombieTaskLive(t, p.PID, tid) {
		t.Fatal("pinned signal skipped a live thread behind zombie leader " + strconv.Itoa(p.PID))
	}
}
