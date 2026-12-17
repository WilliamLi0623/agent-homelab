//go:build linux

package contractrunner

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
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

func waitForFile(t *testing.T, path string, timeout time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(path); err == nil && len(strings.TrimSpace(string(data))) > 0 {
			return strings.TrimSpace(string(data))
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", path)
	return ""
}

func assertProcessGone(t *testing.T, pid int) {
	t.Helper()
	if _, err := os.Stat(fmt.Sprintf("/proc/%d", pid)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pid %d still exists (alive or zombie) after containment exit", pid)
	}
}

func TestSlotBoundAndPrivateTempEnvironment(t *testing.T) {
	// Process-wide subreaper and umask: keep sequential.
	tmp := t.TempDir()
	state := filepath.Join(tmp, "state.json")
	body := `import fcntl, json, os, pathlib, tempfile, time
state = pathlib.Path(__import__('sys').argv[1])
lock = state.with_suffix('.lock')
def change(delta):
    with lock.open('a') as stream:
        fcntl.flock(stream, fcntl.LOCK_EX)
        record = json.loads(state.read_text()) if state.exists() else {'active': 0, 'peak': 0, 'temps': []}
        record['active'] += delta * int(__import__('sys').argv[3])
        record['peak'] = max(record['peak'], record['active'])
        if delta > 0:
            record['temps'].append(tempfile.gettempdir())
        state.write_text(json.dumps(record))
assert os.environ['HOMELAB_CI_SHARD'] == '1'
assert os.environ['TMPDIR'] == os.environ['TMP'] == os.environ['TEMP']
assert os.environ['GIT_CONFIG_GLOBAL'] == os.devnull
assert 'GIT_DIR' not in os.environ
assert os.getcwd() == __import__('sys').argv[2]
assert os.umask(0o022) == 0o022
path = pathlib.Path(tempfile.gettempdir()) / 'same-name'
with path.open('x') as stream: stream.write('synthetic')
change(1)
time.sleep(0.15)
change(-1)
`
	root := repoRoot(t)
	tasks := make([]Task, 10)
	for i := range tasks {
		slots := 1
		if i%3 == 0 {
			slots = 2
		}
		tasks[i] = Task{
			Name:    fmt.Sprintf("probe-%d", i),
			Command: []string{"python3", "-B", "-c", body, state, root, strconv.Itoa(slots)},
			Slots:   slots,
		}
	}
	t.Setenv("GIT_DIR", "/synthetic-wrong-repository")
	var out bytes.Buffer
	code, err := RunTasks(tasks, root, filepath.Join(tmp, "logs"), Options{Stdout: &out})
	if err != nil || code != 0 {
		t.Fatalf("RunTasks failed: code=%d err=%v\n%s", code, err, out.String())
	}
	var rec struct {
		Active int      `json:"active"`
		Peak   int      `json:"peak"`
		Temps  []string `json:"temps"`
	}
	raw, err := os.ReadFile(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Active != 0 || rec.Peak <= 1 || rec.Peak > MaxProcesses {
		t.Fatalf("unexpected concurrency record: %+v", rec)
	}
	uniq := map[string]bool{}
	for _, p := range rec.Temps {
		uniq[p] = true
	}
	if len(uniq) != len(tasks) {
		t.Fatalf("expected %d unique temp dirs, got %d", len(tasks), len(uniq))
	}
}

func TestFailureAndSpawnErrorReportedWithoutHidingRemainingTasks(t *testing.T) {
	tmp := t.TempDir()
	root := repoRoot(t)
	tasks := []Task{
		{Name: "missing-exe", Command: []string{filepath.Join(tmp, "absent")}, Slots: 1},
		{Name: "exit-seven", Command: []string{"python3", "-B", "-c", "print('synthetic-err'); raise SystemExit(7)"}, Slots: 1},
		{Name: "passes", Command: []string{"python3", "-B", "-c", "print('ok')"}, Slots: 1},
	}
	var out bytes.Buffer
	logDir := filepath.Join(tmp, "logs")
	code, err := RunTasks(tasks, root, logDir, Options{Stdout: &out})
	if err != nil || code != 1 {
		t.Fatalf("expected (1, nil), got (%d, %v)", code, err)
	}
	var report Report
	raw, err := os.ReadFile(filepath.Join(logDir, "results.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Tasks) != 3 || report.Tasks[0].ExitCode != 127 || report.Tasks[1].ExitCode != 7 || report.Tasks[2].ExitCode != 0 {
		t.Fatalf("unexpected results: %+v", report.Tasks)
	}
	if !strings.Contains(out.String(), "synthetic-err") {
		t.Fatalf("failed task log not printed: %s", out.String())
	}
}

func TestNormalExitReportsAndReapsDoubleForkedLeakedDescendant(t *testing.T) {
	tmp := t.TempDir()
	pidFile := filepath.Join(tmp, "leaked.pid")
	script := `import os, signal, sys, time
from pathlib import Path
if os.fork() == 0:
    os.setsid()
    if os.fork() == 0:
        signal.signal(signal.SIGTERM, signal.SIG_IGN)
        Path(sys.argv[1]).write_text(str(os.getpid()))
        time.sleep(60)
        os._exit(0)
    os._exit(0)
deadline = time.monotonic() + 5
while not Path(sys.argv[1]).exists() and time.monotonic() < deadline:
    time.sleep(0.01)
`
	var out bytes.Buffer
	code, err := RunTasks(
		[]Task{{Name: "leaker", Command: []string{"python3", "-B", "-c", script, pidFile}, Slots: 1}},
		repoRoot(t),
		filepath.Join(tmp, "logs"),
		Options{Stdout: &out, SettleWindow: 80 * time.Millisecond, TerminateGrace: 100 * time.Millisecond},
	)
	if err != nil {
		t.Fatalf("unexpected fatal error: %v", err)
	}
	if code != 1 {
		t.Fatalf("expected non-zero exit code for leaked descendant, got %d\n%s", code, out.String())
	}
	if !strings.Contains(strings.ToLower(out.String()), "leaked descendants") {
		t.Fatalf("expected leak diagnostic, got: %s", out.String())
	}
	pid, err := strconv.Atoi(strings.TrimSpace(waitForFile(t, pidFile, time.Second)))
	if err != nil {
		t.Fatal(err)
	}
	assertProcessGone(t, pid)
}

func TestShortLivedGrandchildExitingWithinSettleWindowIsReapedCleanly(t *testing.T) {
	// Models CPython's multiprocessing.resource_tracker closing ~30ms after its
	// parent task exits cleanly: must be reaped cleanly without a false leak.
	tmp := t.TempDir()
	pidFile := filepath.Join(tmp, "tracker.pid")
	script := `import os, sys, time
from pathlib import Path
if os.fork() == 0:
    os.setsid()
    Path(sys.argv[1]).write_text(str(os.getpid()))
    time.sleep(0.05)
    os._exit(0)
deadline = time.monotonic() + 5
while not Path(sys.argv[1]).exists() and time.monotonic() < deadline:
    time.sleep(0.01)
`
	var out bytes.Buffer
	code, err := RunTasks(
		[]Task{{Name: "tracker-like", Command: []string{"python3", "-B", "-c", script, pidFile}, Slots: 1}},
		repoRoot(t),
		filepath.Join(tmp, "logs"),
		Options{Stdout: &out, SettleWindow: 300 * time.Millisecond},
	)
	if err != nil || code != 0 {
		t.Fatalf("short-lived helper exiting during settle window should pass: code=%d err=%v\n%s", code, err, out.String())
	}
	pid, err := strconv.Atoi(strings.TrimSpace(waitForFile(t, pidFile, time.Second)))
	if err != nil {
		t.Fatal(err)
	}
	assertProcessGone(t, pid)
}

func TestWatchdogTimeoutReapsDetachedDescendant(t *testing.T) {
	tmp := t.TempDir()
	pidFile := filepath.Join(tmp, "slow.pid")
	script := `import os, signal, sys, time
from pathlib import Path
if os.fork() == 0:
    os.setsid()
    signal.signal(signal.SIGTERM, signal.SIG_IGN)
    Path(sys.argv[1]).write_text(str(os.getpid()))
    time.sleep(60)
    os._exit(0)
time.sleep(60)
`
	var out bytes.Buffer
	code, err := RunTasks(
		[]Task{{Name: "hung", Command: []string{"python3", "-B", "-c", script, pidFile}, Slots: 1}},
		repoRoot(t),
		filepath.Join(tmp, "logs"),
		Options{Stdout: &out, TaskTimeout: 300 * time.Millisecond, TerminateGrace: 100 * time.Millisecond},
	)
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "timeout") || code != 1 {
		t.Fatalf("expected timeout error, got code=%d err=%v", code, err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(waitForFile(t, pidFile, time.Second)))
	if err != nil {
		t.Fatal(err)
	}
	assertProcessGone(t, pid)
}

func TestSignalDirectChildRechecksParentAndStartTimeAfterPidfdOpen(t *testing.T) {
	// Spawn an unrelated grandchild bystander and verify signalDirectChild never
	// signals a non-direct child or a child with mismatched generation/parent.
	tmp := t.TempDir()
	bystanderFile := filepath.Join(tmp, "bystander.pid")
	cmd := exec.Command("python3", "-B", "-c", `import os, subprocess, sys, time
from pathlib import Path
p = subprocess.Popen([sys.executable, '-B', '-c', 'import os, sys, time; from pathlib import Path; Path(sys.argv[1]).write_text(str(os.getpid())); time.sleep(60)', sys.argv[1]])
time.sleep(60)
`, bystanderFile)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	bystanderPID, err := strconv.Atoi(waitForFile(t, bystanderFile, 5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Kill(bystanderPID, syscall.SIGKILL) }()

	origSend := pidfdSendSignalFn
	origRec := processRecordFn
	origOpen := pidfdOpenFn
	t.Cleanup(func() {
		pidfdSendSignalFn = origSend
		processRecordFn = origRec
		pidfdOpenFn = origOpen
	})

	called := 0
	pidfdSendSignalFn = func(fd int, sig unix.Signal) error {
		called++
		return origSend(fd, sig)
	}

	// 1. Non-direct child (grandchild) must never be signalled.
	rec, err := readProcessRecord(bystanderPID)
	if err != nil {
		t.Fatal(err)
	}
	signalDirectChild(bystanderPID, rec.startTime, unix.SIGTERM)
	if called != 0 {
		t.Fatalf("signalled non-direct bystander %d times", called)
	}

	// 2. Direct child with wrong start time must never be signalled.
	directRec, err := readProcessRecord(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	signalDirectChild(cmd.Process.Pid, directRec.startTime-1, unix.SIGTERM)
	if called != 0 {
		t.Fatalf("signalled direct child with wrong start time")
	}

	// 3. Parent changing at the pidfd_open boundary must abort signalling.
	pidfdOpenFn = func(pid int) (int, error) {
		fd, err := origOpen(pid)
		processRecordFn = func(int) (processMeta, error) {
			return processMeta{ppid: os.Getppid(), startTime: directRec.startTime}, nil
		}
		return fd, err
	}
	signalDirectChild(cmd.Process.Pid, directRec.startTime, unix.SIGTERM)
	if called != 0 {
		t.Fatalf("signalled child after parent changed at pidfd_open boundary")
	}
}

func TestCleanupDeadlineAndPassLimitFailClosed(t *testing.T) {
	origSend := pidfdSendSignalFn
	t.Cleanup(func() { pidfdSendSignalFn = origSend })
	pidfdSendSignalFn = func(int, unix.Signal) error { return nil }

	tmp := t.TempDir()
	ready := filepath.Join(tmp, "ready")
	script := `import os, sys, time
from pathlib import Path
if os.fork() == 0:
    os.setsid()
    Path(sys.argv[1]).write_text(str(os.getpid()))
    time.sleep(30)
    os._exit(0)
while not Path(sys.argv[1]).exists():
    time.sleep(0.01)
`
	var out bytes.Buffer
	code, err := RunTasks(
		[]Task{{Name: "stubborn", Command: []string{"python3", "-B", "-c", script, ready}, Slots: 1}},
		repoRoot(t),
		filepath.Join(tmp, "logs"),
		Options{Stdout: &out, SettleWindow: 10 * time.Millisecond, TerminateGrace: 20 * time.Millisecond, CleanupTimeout: 120 * time.Millisecond, MaxPasses: 256},
	)
	// Restore real killer and clean up the probe child immediately.
	pidfdSendSignalFn = origSend
	if pidStr, rerr := os.ReadFile(ready); rerr == nil {
		if pid, perr := strconv.Atoi(strings.TrimSpace(string(pidStr))); perr == nil {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			_, _ = stopChildren(2*time.Second, 50*time.Millisecond, 64)
		}
	}
	if err == nil || code != 1 || !strings.Contains(err.Error(), "deadline") {
		t.Fatalf("expected cleanup deadline failure, got code=%d err=%v", code, err)
	}
}

func TestUnittestShardScriptRejectsDuplicateOmitAndForeignTests(t *testing.T) {
	for _, kind := range []string{"duplicate", "omit", "foreign"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "tests", "ci")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			foreign := "import unittest\nclass Foreign(unittest.TestCase):\n    def test_foreign(self): pass\n"
			if err := os.WriteFile(filepath.Join(dir, "foreign.py"), []byte(foreign), 0o644); err != nil {
				t.Fatal(err)
			}
			body := "import unittest\nclass Probe(unittest.TestCase):\n    def test_one(self): pass\n    def test_two(self): pass\n"
			switch kind {
			case "duplicate":
				body += "def load_tests(loader, tests, pattern):\n    return unittest.TestSuite([Probe('test_one'), Probe('test_one')])\n"
			case "omit":
				body += "class Dropped(unittest.TestSuite):\n    def run(self, result, debug=False):\n        list(self)[0].run(result)\n        return result\ndef load_tests(loader, tests, pattern):\n    return Dropped([Probe('test_one'), Probe('test_two')])\n"
			case "foreign":
				body += "from foreign import Foreign\ndef load_tests(loader, tests, pattern):\n    return unittest.TestSuite([Foreign('test_foreign')])\n"
			}
			if err := os.WriteFile(filepath.Join(dir, "test_probe.py"), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			argv := UnittestCommand("python3", root, "ci", "", []string{"test_probe"})
			cmd := exec.Command(argv[0], argv[1:]...)
			if out, err := cmd.CombinedOutput(); err == nil {
				t.Fatalf("kind %s unexpectedly succeeded:\n%s", kind, string(out))
			}
		})
	}
}
