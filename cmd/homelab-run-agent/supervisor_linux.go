package main

import (
	"context"
	"errors"
	"golang.org/x/sys/unix"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"time"

	"github.com/WilliamLi0623/codex-homelab/internal/runcontract"
)

// The private supervisor is a subreaper so setsid/double-fork descendants remain
// underneath a per-run process identity even when they clear their environment.
// This argv mode is never accepted by the SSH command parser. init also lets
// native test executables exercise the exact supervisor used in production.
func init() {
	if len(os.Args) < 3 || os.Args[1] != "__supervisor" {
		return
	}
	os.Exit(supervise())
}

func supervise() int {
	if len(os.Args) < 5 {
		return 125
	}
	deadlineNS, err := strconv.ParseInt(os.Args[3], 10, 64)
	fileBytes, fileErr := strconv.ParseInt(os.Args[4], 10, 64)
	deadline := time.Unix(0, deadlineNS)
	remaining := time.Until(deadline)
	if err != nil || fileErr != nil || remaining <= 0 ||
		remaining > time.Duration(runcontract.MaxRuntimeSeconds)*time.Second ||
		(runcontract.Budget{RuntimeSeconds: 1, FileSizeBytes: fileBytes}).Validate() != nil {
		return 125
	}
	allowed := map[string]string{"codex": "codex", "claude": "claude-code", "opencode": "opencode"}
	harness, ok := allowed[os.Args[2]]
	if !ok {
		return 125
	}
	_, _, errno := syscall.RawSyscall6(syscall.SYS_PRCTL, 36, 1, 0, 0, 0, 0) // PR_SET_CHILD_SUBREAPER
	if errno != 0 {
		return 125
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	admission := os.NewFile(3, "admission")
	if admission == nil {
		return 125
	}
	defer admission.Close()
	ready := make(chan bool, 1)
	go func() {
		var b [1]byte
		n, e := admission.Read(b[:])
		ready <- e == nil && n == 1 && b[0] == 1
	}()
	select {
	case ok := <-ready:
		if !ok {
			return 125
		}
	case <-ctx.Done():
		return 125
	}
	_ = admission.Close()
	// A hard inherited file limit cannot be raised by an unprivileged harness.
	// This does not claim cgroup, aggregate disk, CPU or memory confinement.
	limit := syscall.Rlimit{Cur: uint64(fileBytes), Max: uint64(fileBytes)}
	if syscall.Setrlimit(syscall.RLIMIT_FSIZE, &limit) != nil {
		return 125
	}
	cmd := exec.CommandContext(ctx, os.Args[2], os.Args[5:]...)
	cmd.Env = selectedEnvironment(harness, os.Environ(), true)
	cmd.Stdin = nil
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	code := 0
	if err := cmd.Run(); err != nil {
		code = 125
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		}
	}
	self, _, _, err := processInfo(os.Getpid())
	if err != nil {
		os.Exit(125)
	}
	r := record{ProcessGroup: self.PID, ProcessStart: self.Start}
	cleanupDeadline := time.Now().Add(3 * time.Second)
	for {
		ps, err := ownedProcesses(r)
		if err != nil {
			os.Exit(125)
		}
		remaining := false
		for _, p := range ps {
			if p.PID == self.PID {
				continue
			}
			remaining = true
			if killIdentity(p) != nil {
				os.Exit(125)
			}
		}
		// Adopted descendants must be reaped as well as killed.
		for {
			var status syscall.WaitStatus
			pid, e := syscall.Wait4(-1, &status, syscall.WNOHANG, nil)
			if e != nil || pid <= 0 {
				break
			}
		}
		if !remaining {
			break
		}
		if time.Now().After(cleanupDeadline) {
			os.Exit(125)
		}
		time.Sleep(10 * time.Millisecond)
	}
	proof := os.Getenv("HOMELAB_RUN_PROOF")
	if proof == "" || atomicFile(proof, []byte(self.Start)) != nil {
		os.Exit(125)
	}
	if code < 0 {
		code = 128
	}
	return code
}

// A pidfd closes the race between checking start ticks and signalling a PID.
// Kernels without pidfds fail closed rather than falling back to bare numbers.
func signalIdentity(p processIdentity, signal syscall.Signal) error {
	fd, e := unix.PidfdOpen(p.PID, 0)
	if errors.Is(e, syscall.ESRCH) {
		return nil
	}
	if e != nil {
		return e
	}
	defer unix.Close(fd)
	current, _, _, e := processInfo(p.PID)
	if errors.Is(e, os.ErrNotExist) {
		return nil
	}
	if e != nil {
		return e
	}
	// A zombie leader can still have live threads. The pidfd addresses the
	// entire pinned thread group, including when its main thread has exited.
	if current.Start != p.Start {
		return nil
	}
	e = unix.PidfdSendSignal(fd, signal, nil, 0)
	if errors.Is(e, syscall.ESRCH) {
		return nil
	}
	return e
}
