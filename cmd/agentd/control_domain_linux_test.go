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
