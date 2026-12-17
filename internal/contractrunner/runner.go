package contractrunner

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Options controls bounded execution and containment timings. Zero values use
// production defaults.
type Options struct {
	TaskTimeout    time.Duration
	TerminateGrace time.Duration
	CleanupTimeout time.Duration
	SettleWindow   time.Duration
	MaxPasses      int
	Stdout         io.Writer
}

func (o Options) withDefaults() Options {
	if o.TaskTimeout <= 0 {
		o.TaskTimeout = 35 * time.Minute
	}
	if o.TerminateGrace <= 0 {
		o.TerminateGrace = 500 * time.Millisecond
	}
	if o.CleanupTimeout <= 0 {
		o.CleanupTimeout = 10 * time.Second
	}
	if o.SettleWindow == 0 {
		o.SettleWindow = 250 * time.Millisecond
	}
	if o.MaxPasses <= 0 {
		o.MaxPasses = 256
	}
	if o.Stdout == nil {
		o.Stdout = os.Stdout
	}
	return o
}

// TaskResult records one completed contract task in results.json.
type TaskResult struct {
	Name         string  `json:"name"`
	ExitCode     int     `json:"exit_code"`
	Seconds      float64 `json:"seconds"`
	StartSeconds float64 `json:"start_seconds"`
	Log          string  `json:"log"`
}

// Report is written to <output>/results.json.
type Report struct {
	Seconds           float64      `json:"seconds"`
	Tasks             []TaskResult `json:"tasks"`
	LeakedDescendants bool         `json:"leaked_descendants"`
}

// ChildEnvironment strips inherited GIT_* variables and pins isolated temp and
// Git/Python configuration for each contract task.
func ChildEnvironment(base []string, tempDir string) []string {
	env := make([]string, 0, len(base)+8)
	for _, entry := range base {
		k, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		if strings.HasPrefix(k, "GIT_") || k == "TMPDIR" || k == "TMP" || k == "TEMP" ||
			k == "PYTHONDONTWRITEBYTECODE" || k == "HOMELAB_CI_SHARD" {
			continue
		}
		env = append(env, entry)
	}
	env = append(env,
		"TMPDIR="+tempDir,
		"TMP="+tempDir,
		"TEMP="+tempDir,
		"PYTHONDONTWRITEBYTECODE=1",
		"HOMELAB_CI_SHARD=1",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL="+os.DevNull,
	)
	return env
}

type runningTask struct {
	index   int
	task    Task
	cmd     *exec.Cmd
	pid     int
	started time.Time
	logPath string
	doneCh  chan int
}

type waitCompletion struct {
	index    int
	exitCode int
}

// RunTasks executes tasks under bounded slot concurrency and Linux subreaper
// containment. Returns exit code (0 = all passed & clean, 1 = failure/leak)
// and any fatal orchestration/cleanup error.
func RunTasks(tasks []Task, root, output string, opts Options) (int, error) {
	opts = opts.withDefaults()
	if len(tasks) == 0 {
		return 1, fmt.Errorf("invalid contract task inventory")
	}
	seenNames := map[string]bool{}
	for _, t := range tasks {
		if t.Name == "" || seenNames[t.Name] || len(t.Command) == 0 || t.Slots < 1 || t.Slots > MaxProcesses {
			return 1, fmt.Errorf("invalid contract task inventory")
		}
		seenNames[t.Name] = true
	}
	if err := os.MkdirAll(output, 0o755); err != nil {
		return 1, err
	}

	oldUmask := setUmask(0o022)
	defer setUmask(oldUmask)

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(sigCh)

	state, err := enableSubreaperFn()
	if err != nil {
		return 1, err
	}
	subreaperActive := true
	var restoreErr error
	var cleanupErr error
	leaked := false

	if err := preflightContainment(); err != nil {
		_ = restoreSubreaperFn(state)
		return 1, err
	}

	type indexedTask struct {
		index int
		task  Task
	}
	pending := make([]indexedTask, len(tasks))
	for i, t := range tasks {
		pending[i] = indexedTask{index: i, task: t}
	}

	active := map[int]*runningTask{}
	results := make(map[int]TaskResult, len(tasks))
	doneCh := make(chan waitCompletion, len(tasks))
	origin := time.Now()

	var runErr error
	var cancelledSig os.Signal

	checkSignal := func() bool {
		if cancelledSig != nil {
			return true
		}
		select {
		case s := <-sigCh:
			cancelledSig = s
			return true
		default:
			return false
		}
	}

	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()

loop:
	for len(pending) > 0 || len(active) > 0 {
		if checkSignal() {
			runErr = fmt.Errorf("contract runner cancelled by %s", cancelledSig)
			break loop
		}

		usedSlots := 0
		for _, r := range active {
			usedSlots += r.task.Slots
		}
		available := MaxProcesses - usedSlots

		remainingPending := pending[:0]
		for _, item := range pending {
			if checkSignal() {
				remainingPending = append(remainingPending, item)
				continue
			}
			if item.task.Slots > available {
				remainingPending = append(remainingPending, item)
				continue
			}
			taskDir := filepath.Join(output, strconv.Itoa(item.index+1))
			tmpDir := filepath.Join(taskDir, "tmp")
			if err := os.MkdirAll(tmpDir, 0o755); err != nil {
				runErr = err
				remainingPending = append(remainingPending, item)
				break
			}
			logPath := filepath.Join(taskDir, "output.log")
			start := time.Now()
			fmt.Fprintf(opts.Stdout, "START %s\n", item.task.Name)

			logFile, err := os.Create(logPath)
			if err != nil {
				runErr = err
				break
			}
			cmd := exec.Command(item.task.Command[0], item.task.Command[1:]...)
			cmd.Dir = root
			cmd.Env = ChildEnvironment(os.Environ(), tmpDir)
			cmd.Stdout = logFile
			cmd.Stderr = logFile
			cmd.SysProcAttr = taskSysProcAttr()

			if startErr := cmd.Start(); startErr != nil {
				fmt.Fprintf(logFile, "Could not start suite: %v\n", startErr)
				_ = logFile.Close()
				results[item.index] = reportResult(opts.Stdout, item.task.Name, 127, start, origin, logPath)
				continue
			}
			_ = logFile.Close()
			rt := &runningTask{
				index:   item.index,
				task:    item.task,
				cmd:     cmd,
				pid:     cmd.Process.Pid,
				started: start,
				logPath: logPath,
				doneCh:  make(chan int, 1),
			}
			active[item.index] = rt
			available -= item.task.Slots

			go func(r *runningTask) {
				code := waitExitCode(r.cmd.Wait())
				r.doneCh <- code
				doneCh <- waitCompletion{index: r.index, exitCode: code}
			}(rt)
		}
		pending = remainingPending
		if runErr != nil || checkSignal() {
			if runErr == nil {
				runErr = fmt.Errorf("contract runner cancelled by %s", cancelledSig)
			}
			break loop
		}
		if len(active) == 0 {
			continue
		}

		select {
		case s := <-sigCh:
			cancelledSig = s
			runErr = fmt.Errorf("contract runner cancelled by %s", s)
			break loop
		case comp := <-doneCh:
			if rt, ok := active[comp.index]; ok {
				results[comp.index] = reportResult(opts.Stdout, rt.task.Name, comp.exitCode, rt.started, origin, rt.logPath)
				delete(active, comp.index)
			}
		case <-ticker.C:
			now := time.Now()
			for _, rt := range active {
				if now.Sub(rt.started) >= opts.TaskTimeout {
					runErr = fmt.Errorf("contract task timeout: %s", rt.task.Name)
					break loop
				}
			}
		}
	}

	// If any direct tasks are still running (cancel/timeout/error), terminate
	// them and wait for their cmd.Wait goroutines before Wait4(-1) orphan reap.
	if len(active) > 0 {
		pids := make([]int, 0, len(active))
		for _, rt := range active {
			pids = append(pids, rt.pid)
		}
		signalActiveChildren(pids, opts.TerminateGrace)
		drainDeadline := time.After(opts.CleanupTimeout)
		for idx, rt := range active {
			select {
			case <-rt.doneCh:
				delete(active, idx)
			case <-drainDeadline:
				break
			}
		}
	}

	if subreaperActive {
		if runErr == nil {
			// Give short-lived helpers (e.g. CPython multiprocessing.resource_tracker)
			// a brief reap-only window to exit cleanly on EOF without flagging a leak.
			settleCleanChildren(opts.SettleWindow)
		}
		leaked, cleanupErr = stopChildren(opts.CleanupTimeout, opts.TerminateGrace, opts.MaxPasses)
		restoreErr = restoreSubreaperFn(state)
	}

	if cleanupErr != nil {
		return 1, cleanupErr
	}
	if restoreErr != nil {
		return 1, restoreErr
	}
	if runErr != nil {
		return 1, runErr
	}

	if leaked {
		fmt.Fprintln(opts.Stdout, "FAIL: leaked descendants at task exit; terminated and reaped")
	}
	ordered := make([]TaskResult, len(tasks))
	anyFailed := false
	for i := range tasks {
		ordered[i] = results[i]
		if ordered[i].ExitCode != 0 {
			anyFailed = true
		}
	}
	report := Report{
		Seconds:           time.Since(origin).Seconds(),
		Tasks:             ordered,
		LeakedDescendants: leaked,
	}
	raw, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return 1, err
	}
	reportPath := filepath.Join(output, "results.json")
	if err := os.WriteFile(reportPath, append(raw, '\n'), 0o644); err != nil {
		return 1, err
	}
	fmt.Fprintf(opts.Stdout, "Contract results: %s\n", reportPath)
	if leaked || anyFailed {
		return 1, nil
	}
	return 0, nil
}

func waitExitCode(err error) int {
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if ws, ok := exitErr.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return -int(ws.Signal())
		}
		return exitErr.ExitCode()
	}
	return 1
}

func reportResult(out io.Writer, name string, status int, start, origin time.Time, logPath string) TaskResult {
	seconds := time.Since(start).Seconds()
	label := "PASS"
	if status != 0 {
		label = "FAIL"
	}
	fmt.Fprintf(out, "%s %s: exit=%d, seconds=%.2f\n", label, name, status, seconds)
	if status != 0 {
		fmt.Fprintf(out, "::group::%s failed log\n", name)
		if data, err := os.ReadFile(logPath); err == nil {
			_, _ = out.Write(data)
			if len(data) > 0 && data[len(data)-1] != '\n' {
				fmt.Fprintln(out)
			}
		}
		fmt.Fprintln(out, "::endgroup::")
	}
	return TaskResult{
		Name:         name,
		ExitCode:     status,
		Seconds:      seconds,
		StartSeconds: start.Sub(origin).Seconds(),
		Log:          logPath,
	}
}
