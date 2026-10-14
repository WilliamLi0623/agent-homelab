package main

import (
	"context"
	"errors"
	"golang.org/x/sys/unix"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// The private supervisor is a subreaper so setsid/double-fork descendants remain
// underneath a per-run process identity even when they clear their environment.
// This argv mode is never accepted by the SSH command parser. init also lets
// native test executables exercise the exact supervisor used in production.
func init() {
	if len(os.Args) < 3 || os.Args[1] != "__supervisor" {
		return
	}
	allowed := map[string]string{"codex": "codex", "claude": "claude-code", "opencode": "opencode"}
	harness, ok := allowed[os.Args[2]]
	if !ok {
		os.Exit(2)
	}
	_, _, errno := syscall.RawSyscall6(syscall.SYS_PRCTL, 36, 1, 0, 0, 0, 0) // PR_SET_CHILD_SUBREAPER
	if errno != 0 {
		os.Exit(125)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 24*time.Hour)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[2], os.Args[3:]...)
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
	deadline := time.Now().Add(3 * time.Second)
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
		if time.Now().After(deadline) {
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
	os.Exit(code)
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
	current, _, state, e := processInfo(p.PID)
	if errors.Is(e, os.ErrNotExist) {
		return nil
	}
	if e != nil {
		return e
	}
	if state == 'Z' || current.Start != p.Start {
		return nil
	}
	e = unix.PidfdSendSignal(fd, signal, nil, 0)
	if errors.Is(e, syscall.ESRCH) {
		return nil
	}
	return e
}
