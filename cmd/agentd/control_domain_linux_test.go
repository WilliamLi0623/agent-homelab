//go:build linux

package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestWorkerDomainProcessHelper(t *testing.T) {
	role := os.Getenv("R5_WORKER_DOMAIN_HELPER")
	if role == "" {
		return
	}
	if role == "namespace" {
		if os.Getpid() != 1 {
			t.Fatal("not namespace PID1")
		}
		if _, err := workerProcessDomain(); err != nil {
			t.Fatal(err)
		}
		f := newControlFixture(t)
		backend := &domainControlBackend{entered: make(chan struct{})}
		f.server.cfg.factory = func(context.Context, wp.TurnRequest) (controlBackend, error) { return backend, nil }
		f.server.cfg.quiesce = quiesceWorkerDomain
		startDone := make(chan *httptest.ResponseRecorder, 1)
		go func() { startDone <- f.call(t, "POST", "/v1/start", f.request, nil) }()
		select {
		case <-backend.entered:
		case <-time.After(3 * time.Second):
			t.Fatal("worker command did not start")
		}
		q := stopFor(f, 1)
		if w := f.call(t, "POST", "/v1/stop", q, nil); w.Code != 202 {
			t.Fatal(w.Code)
		}
		if result := waitStop(t, f, q); result.State != wp.StopQuiescent {
			t.Fatal("production namespace stop did not prove quiescence")
		}
		if result := receipt(t, <-startDone); result.State != wp.Cancelled {
			t.Fatal("cancelled command produced success")
		}
		if domainAlive(backend.cmd.Process.Pid) {
			t.Fatal("production stop left tool process alive")
		}
		return
	}
	if role == "descendant" {
		for {
			time.Sleep(time.Hour)
		}
	}
	if role != "parent" {
		t.Fatal("unknown helper role")
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(binary, "-test.run=^TestWorkerDomainProcessHelper$")
	cmd.Env = []string{"PATH=/usr/bin:/bin", "R5_WORKER_DOMAIN_HELPER=descendant"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	fmt.Println(cmd.Process.Pid)
	_ = cmd.Wait()
}

func domainBirth(t *testing.T, pid int) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		t.Fatal(err)
	}
	_, _, birth, err := parseDomainStat(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	return birth
}
func domainAlive(pid int) bool {
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return false
	}
	_, state, _, err := parseDomainStat(string(raw))
	return err == nil && state != 'Z' && state != 'X'
}

func TestStopActualOwnedParentAndDetachedDescendantViaPidfds(t *testing.T) {
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(binary, "-test.run=^TestWorkerDomainProcessHelper$")
	cmd.Env = []string{"PATH=/usr/bin:/bin", "R5_WORKER_DOMAIN_HELPER=parent"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(pipe).ReadString('\n')
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatal(err)
	}
	descendant, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatal(err)
	}
	// Every PID eligible for this local test was explicitly spawned by us.
	// Preserve birth identity so no reused PID is ever added to this census.
	owned := map[int]string{cmd.Process.Pid: domainBirth(t, cmd.Process.Pid), descendant: domainBirth(t, descendant)}
	t.Cleanup(func() {
		for pid, birth := range owned {
			raw, e := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
			if e == nil {
				_, _, current, e := parseDomainStat(string(raw))
				if e == nil && current == birth {
					_, _ = killDomainProcess(pid)
				}
			}
		}
	})
	if session, err := unix.Getsid(descendant); err != nil || session != descendant {
		t.Fatalf("descendant did not escape original process group: sid=%d err=%v", session, err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	census := func() ([]int, error) {
		var out []int
		for pid, birth := range owned {
			raw, e := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
			if errors.Is(e, os.ErrNotExist) {
				continue
			}
			if e != nil {
				return nil, e
			}
			got, _, current, e := parseDomainStat(string(raw))
			if e != nil || got != pid || current != birth {
				return nil, errControl
			}
			out = append(out, pid)
		}
		return out, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err = quiesceProcessDomain(ctx, done, census); err != nil {
		t.Fatal(err)
	}
	if domainAlive(cmd.Process.Pid) || domainAlive(descendant) {
		t.Fatal("QUIESCENT while an owned process still executes")
	}
}

func TestStopUnverifiedHostDomainCannotSignalLiveChild(t *testing.T) {
	if os.Getpid() == 1 {
		t.Skip("guard test expects a normal non-PID1 test process")
	}
	cmd := exec.Command("/bin/sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	done := make(chan struct{})
	close(done)
	if err := quiesceWorkerDomain(context.Background(), done); err == nil {
		t.Fatal("host/shared PID namespace claimed quiescence")
	}
	if !domainAlive(cmd.Process.Pid) {
		t.Fatal("unverified domain signalled a child")
	}
}
func TestStopCannotAcknowledgeBeforeWorkGoroutinesDrain(t *testing.T) {
	done := make(chan struct{})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if err := quiesceProcessDomain(ctx, done, func() ([]int, error) { return nil, nil }); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("active work was called quiescent: %v", err)
	}
}
func TestStopProductionPrivatePIDNamespace(t *testing.T) {
	unshare, err := exec.LookPath("unshare")
	if err != nil {
		t.Skip("unshare unavailable; production PID-namespace integration not exercised")
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, unshare, "--user", "--map-root-user", "--pid", "--fork", "--mount-proc", binary, "-test.run=^TestWorkerDomainProcessHelper$")
	cmd.Env = []string{"PATH=/usr/bin:/bin", "R5_WORKER_DOMAIN_HELPER=namespace"}
	output, err := cmd.CombinedOutput()
	if err != nil {
		if strings.Contains(string(output), "Operation not permitted") || strings.Contains(string(output), "Permission denied") {
			t.Skip("kernel denies private namespace creation; real PID1 integration remains pending")
		}
		t.Fatalf("namespace helper: %v %s", err, output)
	}
}

// The command deliberately ignores the work context and escapes the worker's
// process group; only the verified whole PID domain can terminate it.
type domainControlBackend struct {
	entered chan struct{}
	cmd     *exec.Cmd
}

func (b *domainControlBackend) Run(context.Context, string) (string, string, error) {
	b.cmd = exec.Command("/bin/sleep", "30")
	b.cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := b.cmd.Start(); err != nil {
		return "", "", err
	}
	close(b.entered)
	_ = b.cmd.Wait()
	return "", "", errOutcomeUnknown
}
func (*domainControlBackend) Close() error { return nil }

func TestStopReviewZombieLeaderMustTerminateSibling(t *testing.T) {
	cc, err := exec.LookPath("cc")
	if err != nil {
		t.Fatal("native thread-group regression requires a C compiler")
	}
	dir := t.TempDir()
	source, binary := filepath.Join(dir, "thread.c"), filepath.Join(dir, "thread")
	code := `
#define _GNU_SOURCE
#include <pthread.h>
#include <stdio.h>
#include <sys/syscall.h>
#include <unistd.h>
static pthread_barrier_t ready;
static void *sibling(void *unused) {
    printf("%ld\n", syscall(SYS_gettid)); fflush(stdout);
    pthread_barrier_wait(&ready);
    for (;;) pause();
    return NULL;
}
int main(void) {
    pthread_t thread;
    if (pthread_barrier_init(&ready, NULL, 2)) return 2;
    if (pthread_create(&thread, NULL, sibling, NULL)) return 3;
    pthread_barrier_wait(&ready);
    syscall(SYS_exit, 0);
    return 4;
}`
	if err = os.WriteFile(source, []byte(code), 0600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(cc, "-pthread", "-o", binary, source).CombinedOutput(); err != nil {
		t.Fatalf("compile: %v %s", err, out)
	}
	cmd := exec.Command(binary)
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	line, err := bufio.NewReader(pipe).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	tid, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	// This oracle inspects the sibling TID, independently of leader liveness.
	siblingLive := func() bool {
		raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/task/%d/stat", pid, tid))
		if errors.Is(err, os.ErrNotExist) {
			return false
		}
		if err != nil {
			t.Fatal(err)
		}
		i := strings.LastIndex(string(raw), ") ")
		if i < 0 || len(raw) <= i+2 {
			t.Fatal("invalid task record")
		}
		return raw[i+2] != 'Z' && raw[i+2] != 'X'
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		raw, e := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if e != nil {
			t.Fatal(e)
		}
		_, state, _, e := parseDomainStat(string(raw))
		if e == nil && state == 'Z' && siblingLive() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("fixture did not reach zombie leader/live sibling")
		}
		time.Sleep(time.Millisecond)
	}
	birth := domainBirth(t, pid)
	f := newControlFixture(t)
	f.server.cfg.quiesce = func(ctx context.Context, done <-chan struct{}) error {
		return quiesceProcessDomain(ctx, done, func() ([]int, error) {
			raw, e := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
			if errors.Is(e, os.ErrNotExist) {
				return nil, nil
			}
			if e != nil {
				return nil, e
			}
			got, _, current, e := parseDomainStat(string(raw))
			if e != nil || got != pid || current != birth {
				return nil, errControl
			}
			return []int{pid}, nil
		})
	}
	q := stopFor(f, 0)
	if w := f.call(t, "POST", "/v1/stop", q, nil); w.Code != 202 {
		t.Fatal(w.Code)
	}
	got := waitStop(t, f, q)
	if got.State != wp.StopQuiescent || siblingLive() {
		t.Fatalf("receipt=%s sibling_live=%v", got.State, siblingLive())
	}
}

func TestStopReviewRequiresAffirmativeChildExhaustion(t *testing.T) {
	for _, mode := range []string{"live-child", "wait-error", "control"} {
		t.Run(mode, func(t *testing.T) {
			f := newControlFixture(t)
			f.server.cfg.stopTimeout = 50 * time.Millisecond
			f.server.cfg.quiesce = func(ctx context.Context, done <-chan struct{}) error {
				return quiesceDomain(ctx, done, func() ([]int, error) { return nil, nil }, func() (bool, error) {
					if mode == "wait-error" {
						return false, unix.EINVAL
					}
					return mode == "control", nil
				})
			}
			q := stopFor(f, 0)
			f.call(t, "POST", "/v1/stop", q, nil)
			got := waitStop(t, f, q)
			if (got.State == wp.StopQuiescent) != (mode == "control") {
				t.Fatal(got.State)
			}
		})
	}
	calls := 0
	observations := []bool{false, true, false, true, true}
	done := make(chan struct{})
	close(done)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := quiesceDomain(ctx, done, func() ([]int, error) { return nil, nil }, func() (bool, error) {
		if calls >= len(observations) {
			return false, errControl
		}
		v := observations[calls]
		calls++
		return v, nil
	})
	if err != nil || calls != len(observations) {
		t.Fatalf("unstable exhaustion accepted calls=%d err=%v", calls, err)
	}
}
func TestStopReviewKernelChildExhaustion(t *testing.T) {
	if os.Getenv("R5_REAP_PROBE") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestStopReviewKernelChildExhaustion$", "-test.v")
		cmd.Env = append(os.Environ(), "R5_REAP_PROBE=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("isolated reaper: %v %s", err, out)
		}
		return
	}
	child := exec.Command("/bin/sleep", "30")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer child.Wait()
	defer child.Process.Kill()
	if exhausted, err := reapDomainChildren(); err != nil || exhausted {
		t.Fatalf("live child exhaustion=%v err=%v", exhausted, err)
	}
	done := make(chan struct{})
	close(done)
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	err := quiesceDomain(ctx, done, func() ([]int, error) { return nil, nil }, reapDomainChildren)
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("missed child acknowledged", err)
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel = context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err = quiesceDomain(ctx, done, func() ([]int, error) { return nil, nil }, reapDomainChildren); err != nil {
		t.Fatal(err)
	}
}
