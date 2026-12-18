//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// A production worker runs directly as PID 1 in its own Kubernetes container
// PID namespace. Shared/host PID workers have a different PID and must not use
// namespace-wide termination. Verify /proc is the same namespace view before
// enumerating; a host /proc bind mount is never accepted.
func workerProcessDomain() ([]int, error) {
	if os.Getpid() != 1 {
		return nil, errControl
	}
	self, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		return nil, errControl
	}
	pid, _, _, err := parseDomainStat(string(self))
	if err != nil || pid != 1 {
		return nil, errControl
	}
	a, err := os.Stat("/proc/self/ns/pid")
	if err != nil {
		return nil, errControl
	}
	b, err := os.Stat("/proc/1/ns/pid")
	if err != nil || !os.SameFile(a, b) {
		return nil, errControl
	}
	a, err = os.Stat("/proc/self/exe")
	if err != nil {
		return nil, errControl
	}
	b, err = os.Stat("/proc/1/exe")
	if err != nil || !os.SameFile(a, b) {
		return nil, errControl
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, errControl
	}
	var pids []int
	for _, entry := range entries {
		pid, e := strconv.Atoi(entry.Name())
		if e == nil && pid > 1 {
			pids = append(pids, pid)
		}
	}
	return pids, nil
}

func parseDomainStat(raw string) (int, byte, string, error) {
	left := strings.IndexByte(raw, '(')
	right := strings.LastIndexByte(raw, ')')
	if left < 1 || right <= left {
		return 0, 0, "", errControl
	}
	pid, e := strconv.Atoi(strings.TrimSpace(raw[:left]))
	fields := strings.Fields(raw[right+1:])
	// After comm: state is field3 and starttime field22 (offset19).
	if e != nil || pid < 1 || len(fields) < 20 || len(fields[0]) != 1 {
		return 0, 0, "", errControl
	}
	if _, e = strconv.ParseUint(fields[19], 10, 64); e != nil {
		return 0, 0, "", errControl
	}
	return pid, fields[0][0], fields[19], nil
}

func isProcessGone(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ESRCH)
}

// killDomainProcess binds a numeric observation to a pidfd and checks the birth
// identity again before signalling, so a recycled PID is not acted on.
func killDomainProcess(pid int) (bool, error) {
	if pid <= 1 || pid == os.Getpid() {
		return false, errControl
	}
	path := filepath.Join("/proc", strconv.Itoa(pid), "stat")
	raw, err := os.ReadFile(path)
	if isProcessGone(err) {
		return false, nil
	}
	if err != nil {
		return false, errControl
	}
	got, _, birth, err := parseDomainStat(string(raw))
	if err != nil || got != pid {
		return false, errControl
	}
	fd, err := unix.PidfdOpen(pid, 0)
	if isProcessGone(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("open owned process identity: %w", err)
	}
	defer unix.Close(fd)
	again, err := os.ReadFile(path)
	if isProcessGone(err) {
		return false, nil
	}
	if err != nil {
		return false, errControl
	}
	got, _, current, err := parseDomainStat(string(again))
	if err != nil || got != pid || current != birth {
		return false, errControl
	}
	// The leader can be Z while a sibling still runs. A readable pidfd proves
	// the entire pinned thread group exited; leader state alone proves nothing.
	poll := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	if _, err = unix.Poll(poll, 0); err != nil {
		if isProcessGone(err) {
			return false, nil
		}
		return false, err
	}
	if poll[0].Revents&(unix.POLLERR|unix.POLLNVAL) != 0 {
		return false, errControl
	}
	if poll[0].Revents&(unix.POLLIN|unix.POLLHUP) != 0 {
		return false, nil
	}
	if err = unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0); err != nil && !isProcessGone(err) {
		return false, fmt.Errorf("stop owned process: %w", err)
	}
	return true, nil
}

func quiesceWorkerDomain(ctx context.Context, workDone <-chan struct{}) error {
	return quiesceProcessDomain(ctx, workDone, workerProcessDomain)
}

// census is unexported and injected only by local ownership-specific tests.
// Production always uses the PID-1/proc-namespace guard above.
func quiesceProcessDomain(ctx context.Context, workDone <-chan struct{}, census func() ([]int, error)) error {
	var reap func() (bool, error)
	if os.Getpid() == 1 {
		reap = reapDomainChildren
	}
	return quiesceDomain(ctx, workDone, census, reap)
}

// Only PID 1 reaps production children, after application Wait calls drain.
// Tests inject an isolated reaper; a missing reaper is never used by production.
func quiesceDomain(ctx context.Context, workDone <-chan struct{}, census func() ([]int, error), reap func() (bool, error)) error {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	quietBefore := false
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		pids, err := census()
		if err != nil {
			return err
		}
		live := false
		for _, pid := range pids {
			running, err := killDomainProcess(pid)
			if err != nil {
				return err
			}
			live = live || running
		}
		completed := false
		select {
		case <-workDone:
			completed = true
		default:
		}
		quiet := completed && !live
		if completed && reap != nil {
			exhausted, err := reap()
			if err != nil {
				return err
			}
			quiet = quiet && exhausted
		}
		if quiet && quietBefore {
			return nil
		}
		quietBefore = quiet
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func reapDomainChildren() (bool, error) {
	// Bound the batch so exit churn cannot bypass the stop deadline. WALL also
	// covers clone children that use an exit signal other than SIGCHLD.
	for n := 0; n < 4096; n++ {
		var status unix.WaitStatus
		pid, err := unix.Wait4(-1, &status, unix.WNOHANG|unix.WALL, nil)
		switch {
		case errors.Is(err, unix.EINTR):
			continue
		case errors.Is(err, unix.ECHILD):
			return true, nil
		case err != nil:
			return false, err
		case pid == 0:
			return false, nil
		case pid < 0:
			return false, errControl
		}
	}
	return false, nil
}
