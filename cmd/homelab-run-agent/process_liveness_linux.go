package main

import (
	"errors"
	"io/fs"
	"os"
	"strconv"
	"syscall"
	"time"
)

func processAlive(p processIdentity) (bool, error) {
	// Exiting threads can disappear during a census. Retry observations only;
	// each attempt must independently prove the whole group's state. Persistent
	// gaps and permission/parse failures still fail closed.
	for attempt := 0; ; attempt++ {
		alive, err := processAliveIn(os.DirFS("/proc"), p)
		if attempt == 2 || (!errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ESRCH) && !errors.Is(err, ErrOutcomeUncertain)) {
			return alive, err
		}
		time.Sleep(time.Millisecond)
	}
}

func terminalTask(state byte) bool { return state == 'Z' || state == 'X' || state == 'x' }

// A zombie main thread does not establish termination of its thread group.
// Only a complete, stable task census with every task terminal proves that.
// proc is supplied explicitly for offline fault tests; production always reads
// the kernel's /proc. Missing/unreadable tasks during a scan are uncertainty,
// not evidence of exit. A vanished or reused process identity is already gone.
func processAliveIn(proc fs.FS, p processIdentity) (bool, error) {
	base := strconv.Itoa(p.PID)
	read := func(path string, pid int) (processIdentity, byte, error) {
		b, err := fs.ReadFile(proc, path+"/stat")
		if err != nil {
			return processIdentity{}, 0, err
		}
		current, _, state, err := parseProcessInfo(b, pid)
		return current, state, err
	}
	current, state, err := read(base, p.PID)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if current.Start != p.Start {
		return false, nil
	}
	if !terminalTask(state) {
		return true, nil
	}
	tasks, err := fs.ReadDir(proc, base+"/task")
	if err != nil {
		return false, err
	}
	if len(tasks) == 0 {
		return false, ErrOutcomeUncertain
	}
	leaderSeen := false
	for _, task := range tasks {
		tid, err := strconv.Atoi(task.Name())
		if err != nil || tid <= 0 || !task.IsDir() {
			return false, ErrOutcomeUncertain
		}
		thread, state, err := read(base+"/task/"+task.Name(), tid)
		if err != nil {
			return false, err
		}
		if tid == p.PID {
			if thread.Start != p.Start {
				return false, ErrOutcomeUncertain
			}
			leaderSeen = true
		}
		if !terminalTask(state) {
			return true, nil
		}
	}
	if !leaderSeen {
		return false, ErrOutcomeUncertain
	}
	// A thread could have created another task after the first census, then
	// exited before its stat was read. Do not omit that new live task.
	again, err := fs.ReadDir(proc, base+"/task")
	if err != nil {
		return false, err
	}
	if len(again) != len(tasks) {
		return false, ErrOutcomeUncertain
	}
	for i := range tasks {
		if again[i].Name() != tasks[i].Name() {
			return false, ErrOutcomeUncertain
		}
	}
	current, state, err = read(base, p.PID)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return current.Start == p.Start && !terminalTask(state), nil
}
