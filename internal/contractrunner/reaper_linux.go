//go:build linux

package contractrunner

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

type processMeta struct {
	ppid      int
	startTime uint64
}

type subreaperState struct {
	previous int
}

// Hooks allow deterministic fault-injection in containment tests.
var (
	processRecordFn    = readProcessRecord
	directChildrenFn   = listDirectChildren
	pidfdOpenFn        = func(pid int) (int, error) { return unix.PidfdOpen(pid, 0) }
	pidfdSendSignalFn  = func(fd int, sig unix.Signal) error { return unix.PidfdSendSignal(fd, sig, nil, 0) }
	enableSubreaperFn  = enableLinuxSubreaper
	restoreSubreaperFn = restoreLinuxSubreaper
)

func setUmask(mask int) int {
	return syscall.Umask(mask)
}

func taskSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}

func enableLinuxSubreaper() (subreaperState, error) {
	var prev int32
	if err := unix.Prctl(unix.PR_GET_CHILD_SUBREAPER, uintptr(unsafe.Pointer(&prev)), 0, 0, 0); err != nil {
		return subreaperState{}, fmt.Errorf("cannot read child subreaper state: %w", err)
	}
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		return subreaperState{}, fmt.Errorf("cannot enable contract child subreaper: %w", err)
	}
	return subreaperState{previous: int(prev)}, nil
}

func restoreLinuxSubreaper(state subreaperState) error {
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, uintptr(state.previous), 0, 0, 0); err != nil {
		return fmt.Errorf("cannot restore child subreaper state: %w", err)
	}
	return nil
}

func preflightContainment() error {
	if _, err := directChildrenFn(); err != nil {
		return fmt.Errorf("contract subreaper requires accessible /proc: %w", err)
	}
	fd, err := pidfdOpenFn(os.Getpid())
	if err != nil {
		return fmt.Errorf("contract subreaper requires pidfd support: %w", err)
	}
	_ = unix.Close(fd)
	return nil
}

func readProcessRecord(pid int) (processMeta, error) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return processMeta{}, err
	}
	text := string(raw)
	idx := strings.LastIndexByte(text, ')')
	if idx < 0 || idx+1 >= len(text) {
		return processMeta{}, fmt.Errorf("malformed /proc/%d/stat", pid)
	}
	fields := strings.Fields(text[idx+1:])
	if len(fields) < 20 {
		return processMeta{}, fmt.Errorf("short /proc/%d/stat", pid)
	}
	ppid, err := strconv.Atoi(fields[1])
	if err != nil {
		return processMeta{}, err
	}
	started, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		return processMeta{}, err
	}
	return processMeta{ppid: ppid, startTime: started}, nil
}

// listDirectChildren reads only /proc/<self>/task/*/children, never joining
// external ancestor trees across /proc.
func listDirectChildren() (map[int]uint64, error) {
	parent := os.Getpid()
	taskDir := fmt.Sprintf("/proc/%d/task", parent)
	entries, err := os.ReadDir(taskDir)
	if err != nil {
		return nil, err
	}
	found := map[int]uint64{}
	for _, entry := range entries {
		raw, err := os.ReadFile(filepath.Join(taskDir, entry.Name(), "children"))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
				continue
			}
			return nil, err
		}
		for _, tok := range strings.Fields(string(raw)) {
			pid, err := strconv.Atoi(tok)
			if err != nil {
				continue
			}
			rec, err := processRecordFn(pid)
			if err != nil {
				continue
			}
			if rec.ppid == parent {
				found[pid] = rec.startTime
			}
		}
	}
	return found, nil
}

func hasLiveThreads(pid int) bool {
	taskDir := fmt.Sprintf("/proc/%d/task", pid)
	entries, err := os.ReadDir(taskDir)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		raw, err := os.ReadFile(filepath.Join(taskDir, entry.Name(), "stat"))
		if err != nil {
			continue
		}
		text := string(raw)
		idx := strings.LastIndexByte(text, ')')
		if idx < 0 || idx+1 >= len(text) {
			continue
		}
		fields := strings.Fields(text[idx+1:])
		if len(fields) == 0 {
			continue
		}
		state := fields[0]
		if state != "Z" && state != "X" && state != "x" {
			return true
		}
	}
	return false
}

// signalDirectChild pins the child with pidfd_open and rechecks both current
// direct parent AND process start time immediately before signalling.
func signalDirectChild(pid int, started uint64, sig unix.Signal) {
	fd, err := pidfdOpenFn(pid)
	if err != nil {
		return
	}
	defer unix.Close(fd)
	rec, err := processRecordFn(pid)
	if err != nil {
		return
	}
	if rec.ppid == os.Getpid() && rec.startTime == started {
		_ = pidfdSendSignalFn(fd, sig)
	}
}

func reapNonBlocking() (noChildren bool) {
	for {
		var ws unix.WaitStatus
		pid, err := unix.Wait4(-1, &ws, unix.WNOHANG, nil)
		if errors.Is(err, syscall.ECHILD) {
			return true
		}
		if err != nil || pid <= 0 {
			return false
		}
	}
}

// settleCleanChildren reaps naturally exiting short-lived grandchildren (such
// as CPython's multiprocessing.resource_tracker closing on pipe EOF) for up to
// settleWindow without sending any signals. Any genuinely leaked descendant
// stays alive past settleWindow and is caught by stopChildren.
func settleCleanChildren(settleWindow time.Duration) {
	if settleWindow <= 0 {
		return
	}
	deadline := time.Now().Add(settleWindow)
	for {
		noChildren := reapNonBlocking()
		remaining, err := directChildrenFn()
		if err == nil && len(remaining) == 0 && noChildren {
			return
		}
		if time.Now().After(deadline) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// signalKnownPIDs terminates active direct children (used on cancel/timeout so
// cmd.Wait goroutines unblock cleanly before Wait4(-1) orphan reaping begins).
func signalActiveChildren(pids []int, grace time.Duration) {
	children, err := directChildrenFn()
	if err != nil {
		return
	}
	targets := map[int]uint64{}
	for _, pid := range pids {
		if started, ok := children[pid]; ok {
			targets[pid] = started
		}
	}
	for pid, started := range targets {
		signalDirectChild(pid, started, unix.SIGTERM)
	}
	deadline := time.Now().Add(grace)
	for time.Now().Before(deadline) {
		anyAlive := false
		for pid := range targets {
			if hasLiveThreads(pid) {
				anyAlive = true
				break
			}
		}
		if !anyAlive {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	for pid, started := range targets {
		signalDirectChild(pid, started, unix.SIGKILL)
	}
}

// stopChildren drains successive direct-child generations after all cmd.Wait
// goroutines have exited. Returns (leaked, err).
func stopChildren(cleanupTimeout, terminateGrace time.Duration, maxPasses int) (bool, error) {
	leaked := false
	deadline := time.Now().Add(cleanupTimeout)
	checkDeadline := func() error {
		if !time.Now().Before(deadline) {
			return fmt.Errorf("contract cleanup incomplete: deadline expired; children may remain")
		}
		return nil
	}

	for pass := 0; pass < maxPasses; pass++ {
		if err := checkDeadline(); err != nil {
			return leaked, err
		}
		remaining, err := directChildrenFn()
		if err != nil {
			return leaked, err
		}
		for pid := range remaining {
			if hasLiveThreads(pid) {
				leaked = true
			}
		}
		for pid, started := range remaining {
			if err := checkDeadline(); err != nil {
				return leaked, err
			}
			signalDirectChild(pid, started, unix.SIGTERM)
		}
		graceEnd := time.Now().Add(terminateGrace)
		if deadline.Before(graceEnd) {
			graceEnd = deadline
		}
		for time.Now().Before(graceEnd) {
			anyAlive := false
			for pid := range remaining {
				if hasLiveThreads(pid) {
					anyAlive = true
					break
				}
			}
			if !anyAlive {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		for pid, started := range remaining {
			if err := checkDeadline(); err != nil {
				return leaked, err
			}
			signalDirectChild(pid, started, unix.SIGKILL)
		}
		noChildren := false
		for {
			if err := checkDeadline(); err != nil {
				return leaked, err
			}
			var ws unix.WaitStatus
			pid, err := unix.Wait4(-1, &ws, unix.WNOHANG, nil)
			if errors.Is(err, syscall.ECHILD) {
				noChildren = true
				break
			}
			if err != nil || pid <= 0 {
				break
			}
		}
		if len(remaining) == 0 && noChildren {
			return leaked, nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return leaked, fmt.Errorf("contract cleanup incomplete: pass limit exceeded; children may remain")
}
