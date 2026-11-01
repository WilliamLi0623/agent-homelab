//go:build linux && (amd64 || arm64)

package execenv

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"reflect"
	"runtime"
	"syscall"
	"testing"
	"time"
)

func nativeChildEnv() []string {
	return []string{
		"EXECENV_TEST_MODE=native-child", "LANG=C",
		"HOMELAB_OPS_MCP_PVE_TOKEN=synthetic-native-secret",
	}
}

// Only the test executable has these modes. In particular, the prepare probe
// runs without starting testing's goroutines, just like a standalone launcher.
func TestMain(m *testing.M) {
	switch os.Getenv("EXECENV_TEST_MODE") {
	case "prepare":
		os.Exit(prepareProbe())
	case "core":
		os.Exit(coreProbe())
	case "fallback-enosys", "fallback-einval":
		os.Exit(descriptorFallbackProbe())
	case "native-exec":
		runtime.LockOSThread()
		if PrepareProcess() != nil {
			os.Exit(29)
		}
		executable, err := os.Executable()
		if err != nil {
			os.Exit(30)
		}
		f, err := os.Open(executable)
		if err != nil {
			os.Exit(31)
		}
		flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, f.Fd(), syscall.F_GETFD, 0)
		if errno != 0 || flags&syscall.FD_CLOEXEC == 0 {
			os.Exit(32)
		}
		// Also prove that an inherited descriptor is absent after real exec.
		flags, _, errno = syscall.Syscall(syscall.SYS_FCNTL, 200, syscall.F_GETFD, 0)
		if errno != 0 || flags&syscall.FD_CLOEXEC == 0 {
			os.Exit(36)
		}
		_ = (NativeSystem{}).Execveat(int(f.Fd()), []string{"homelab-ops-mcp"}, nativeChildEnv())
		os.Exit(33)
	case "native-child":
		if !reflect.DeepEqual(os.Args, []string{"homelab-ops-mcp"}) || !reflect.DeepEqual(os.Environ(), nativeChildEnv()) {
			os.Exit(34) // Never print argv or environment values, even on failure.
		}
		_, _, errno := syscall.Syscall(syscall.SYS_FCNTL, 200, syscall.F_GETFD, 0)
		if errno != syscall.EBADF {
			os.Exit(35)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func prepareProbe() int {
	runtime.LockOSThread()
	flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, 1, syscall.F_GETFL, 0)
	if errno != 0 || (flags&syscall.O_NONBLOCK != 0) != (os.Getenv("EXECENV_TEST_NONBLOCKING") == "1") {
		return 15
	}
	if PrepareProcess() != nil {
		return 10
	}
	root, err := os.Open(os.Getenv("EXECENV_TEST_ROOT"))
	if err != nil {
		return 11
	}
	tree, err := NewTree(root, uint32(os.Getuid()))
	if err != nil {
		return 12
	}
	defer tree.Close()
	f, data, err := tree.OpenFile("/trusted/input", FilePolicy{UID: uint32(os.Getuid()), GID: uint32(os.Getgid()), Mode: 0600, MaxBytes: 64})
	if err != nil {
		return 13
	}
	defer f.Close()
	if string(data) != "synthetic" {
		return 14
	}
	// Continue scheduling after descriptor reuse by the file walker. Closing
	// an already initialized poller used to cause a runtime fatal here.
	done := make(chan struct{})
	go func() {
		time.Sleep(100 * time.Millisecond)
		close(done)
	}()
	runtime.Gosched()
	<-done
	return 0
}

func coreProbe() int {
	runtime.LockOSThread()
	var limit syscall.Rlimit
	if syscall.Getrlimit(syscall.RLIMIT_CORE, &limit) != nil || limit.Max == 0 {
		return 20
	}
	limit.Cur = limit.Max
	if syscall.Setrlimit(syscall.RLIMIT_CORE, &limit) != nil {
		return 21
	}
	const prSetDumpable, prGetDumpable = 4, 3
	if _, _, errno := syscall.RawSyscall6(syscall.SYS_PRCTL, prSetDumpable, 1, 0, 0, 0, 0); errno != 0 {
		return 22
	}
	if PrepareProcess() != nil {
		return 23
	}
	if syscall.Getrlimit(syscall.RLIMIT_CORE, &limit) != nil || limit.Cur != 0 || limit.Max != 0 {
		return 24
	}
	value, _, errno := syscall.RawSyscall6(syscall.SYS_PRCTL, prGetDumpable, 0, 0, 0, 0, 0)
	if errno != 0 || value != 0 {
		return 25
	}
	return 0
}

func probeCommand(t *testing.T, mode string) *exec.Cmd {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, executable)
	cmd.Env = []string{"EXECENV_TEST_MODE=" + mode}
	return cmd
}

func TestPrepareProcessNonblockingStdout(t *testing.T) {
	_, dir, _ := fixture(t)
	for _, nonblocking := range []bool{false, true} {
		t.Run(map[bool]string{false: "blocking", true: "nonblocking"}[nonblocking], func(t *testing.T) {
			var fds [2]int
			if err := syscall.Pipe2(fds[:], syscall.O_CLOEXEC); err != nil {
				t.Fatal(err)
			}
			read := os.NewFile(uintptr(fds[0]), "probe-read")
			// NewFile preserves caller-selected O_NONBLOCK even when exec.Cmd
			// calls Fd; os.Pipe's Fd method would make the writer blocking.
			if err := syscall.SetNonblock(fds[1], nonblocking); err != nil {
				read.Close()
				syscall.Close(fds[1])
				t.Fatal(err)
			}
			write := os.NewFile(uintptr(fds[1]), "probe-write")
			defer read.Close()
			defer write.Close()
			cmd := probeCommand(t, "prepare")
			cmd.Env = append(cmd.Env, "EXECENV_TEST_ROOT="+dir)
			if nonblocking {
				cmd.Env = append(cmd.Env, "EXECENV_TEST_NONBLOCKING=1")
			}
			cmd.Stdout = write
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			if err := cmd.Run(); err != nil || stderr.Len() != 0 {
				t.Fatalf("preparation/file walk/scheduling failed: %v (stderr bytes: %d; netpoll fatal: %t)", err, stderr.Len(), bytes.Contains(stderr.Bytes(), []byte("runtime: netpoll failed")))
			}
			if err := write.Close(); err != nil {
				t.Fatal(err)
			}
			if stdout, err := io.ReadAll(read); err != nil || len(stdout) != 0 {
				t.Fatal("preparation probe produced stdout")
			}
		})
	}
}

func TestPrepareProcessCoreDumps(t *testing.T) {
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_CORE, &limit); err != nil {
		t.Fatal(err)
	}
	if limit.Max == 0 {
		t.Skip("inherited hard core limit is already zero; cannot exercise lowering it")
	}
	cmd := probeCommand(t, "core")
	if output, err := cmd.CombinedOutput(); err != nil || len(output) != 0 {
		t.Fatalf("core-dump preparation failed: %v", err)
	}
}

func TestNativeExecveat(t *testing.T) {
	if os.Getuid() == 0 || os.Geteuid() == 0 {
		t.Skip("native serialization probe must run as an unprivileged user")
	}
	file, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	cmd := probeCommand(t, "native-exec")
	cmd.Env = append(cmd.Env, "INHERITED_SYNTHETIC=must-not-survive")
	cmd.ExtraFiles = make([]*os.File, 198)
	cmd.ExtraFiles[197] = file
	if output, err := cmd.CombinedOutput(); err != nil || len(output) != 0 {
		t.Fatalf("native argv/envp/descriptor boundary failed: %v", err)
	}
}

func descriptorFallbackProbe() int {
	flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, 200, syscall.F_GETFD, 0)
	if errno != 0 || flags&syscall.FD_CLOEXEC != 0 {
		return 40
	}
	// Already-open descriptors can be above a subsequently lowered soft limit.
	var limit syscall.Rlimit
	if syscall.Getrlimit(syscall.RLIMIT_NOFILE, &limit) != nil {
		return 41
	}
	limit.Cur = 64
	if syscall.Setrlimit(syscall.RLIMIT_NOFILE, &limit) != nil {
		return 42
	}
	wantErr := syscall.ENOSYS
	if os.Getenv("EXECENV_TEST_MODE") == "fallback-einval" {
		wantErr = syscall.EINVAL
	}
	calls := 0
	err := markInheritedDescriptors(func(first, last, flags uintptr) syscall.Errno {
		calls++
		if first != 3 || last != uintptr(^uint32(0)) || flags != 4 {
			os.Exit(43)
		}
		return wantErr
	}, os.ReadDir)
	if err != nil || calls != 1 {
		return 44
	}
	flags, _, errno = syscall.Syscall(syscall.SYS_FCNTL, 200, syscall.F_GETFD, 0)
	if errno != 0 || flags&syscall.FD_CLOEXEC == 0 {
		return 45
	}
	time.Sleep(10 * time.Millisecond)
	return 0
}

func TestDescriptorFallback(t *testing.T) {
	file, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	for _, mode := range []string{"fallback-enosys", "fallback-einval"} {
		t.Run(mode, func(t *testing.T) {
			cmd := probeCommand(t, mode)
			cmd.ExtraFiles = make([]*os.File, 198)
			cmd.ExtraFiles[197] = file
			if output, err := cmd.CombinedOutput(); err != nil || len(output) != 0 {
				t.Fatalf("descriptor fallback failed: %v", err)
			}
		})
	}
}

func TestDescriptorRefusals(t *testing.T) {
	for _, errno := range []syscall.Errno{syscall.EPERM, syscall.ENOSYS, syscall.EINVAL} {
		reads := 0
		err := markInheritedDescriptors(func(uintptr, uintptr, uintptr) syscall.Errno { return errno }, func(path string) ([]os.DirEntry, error) {
			reads++
			if path != "/proc/self/fd" {
				t.Fatal("unexpected descriptor enumeration path")
			}
			return nil, os.ErrPermission
		})
		if err != ErrProcess || (errno == syscall.EPERM && reads != 0) || (errno != syscall.EPERM && reads != 1) {
			t.Fatal("descriptor preparation did not fail closed")
		}
	}
}
