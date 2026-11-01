//go:build linux && (amd64 || arm64)

package execenv

import (
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"syscall"
	"unsafe"
)

// NativeSystem uses only standard-library syscalls. The static launcher locks
// its OS thread from preparation through exec. Credential setters use Go's
// process-wide wrappers, so runtime threads cannot retain the old identity.
type NativeSystem struct{}

func (NativeSystem) Setgroups(g []int) error     { return syscall.Setgroups(g) }
func (NativeSystem) Setresgid(r, e, s int) error { return syscall.Setresgid(r, e, s) }
func (NativeSystem) Setresuid(r, e, s int) error { return syscall.Setresuid(r, e, s) }
func getres(trap uintptr) (int, int, int, error) {
	var r, e, s uint32
	_, _, errno := syscall.RawSyscall(trap, uintptr(unsafe.Pointer(&r)), uintptr(unsafe.Pointer(&e)), uintptr(unsafe.Pointer(&s)))
	if errno != 0 {
		return 0, 0, 0, ErrPrivilege
	}
	return int(r), int(e), int(s), nil
}
func (NativeSystem) Getresgid() (int, int, int, error) { return getres(syscall.SYS_GETRESGID) }
func (NativeSystem) Getresuid() (int, int, int, error) { return getres(syscall.SYS_GETRESUID) }
func (NativeSystem) Getgroups() ([]int, error)         { return syscall.Getgroups() }
func (NativeSystem) NoNewPrivileges() error {
	const prSetNoNewPrivs = 38
	_, _, e := syscall.AllThreadsSyscall6(syscall.SYS_PRCTL, prSetNoNewPrivs, 1, 0, 0, 0, 0)
	if e != 0 {
		return ErrPrivilege
	}
	const prGetNoNewPrivs = 39
	r, _, e := syscall.RawSyscall6(syscall.SYS_PRCTL, prGetNoNewPrivs, 0, 0, 0, 0, 0)
	if e != 0 || r != 1 {
		return ErrPrivilege
	}
	return nil
}
func (NativeSystem) Capabilities() ([3]uint64, error) {
	// Linux capability ABI v3: two 32-bit words per capability set.
	header := struct {
		Version uint32
		PID     int32
	}{Version: 0x20080522}
	data := [2]struct{ Effective, Permitted, Inheritable uint32 }{}
	_, _, e := syscall.RawSyscall(syscall.SYS_CAPGET, uintptr(unsafe.Pointer(&header)), uintptr(unsafe.Pointer(&data)), 0)
	if e != 0 {
		return [3]uint64{}, ErrPrivilege
	}
	caps := [3]uint64{uint64(data[0].Effective) | uint64(data[1].Effective)<<32, uint64(data[0].Permitted) | uint64(data[1].Permitted)<<32, uint64(data[0].Inheritable) | uint64(data[1].Inheritable)<<32}
	// Ambient capabilities must be a subset of permitted AND inheritable;
	// both being zero therefore also proves the ambient set is empty.
	return caps, nil
}
func (NativeSystem) Execveat(fd int, argv, env []string) error {
	a, err := syscall.SlicePtrFromStrings(argv)
	if err != nil {
		return ErrExec
	}
	e, err := syscall.SlicePtrFromStrings(env)
	if err != nil {
		return ErrExec
	}
	empty := [1]byte{0}
	// Exec preserves the signal mask. Clear it on this locked thread, after
	// Go's thread-coordinated credential operations have finished.
	var mask uint64
	const sigSetMask = 2
	_, _, errno := syscall.RawSyscall6(syscall.SYS_RT_SIGPROCMASK, sigSetMask, uintptr(unsafe.Pointer(&mask)), 0, 8, 0, 0)
	if errno != 0 {
		return ErrExec
	}
	const atEmptyPath = 0x1000
	_, _, errno = syscall.RawSyscall6(execveatNumber, uintptr(fd), uintptr(unsafe.Pointer(&empty[0])), uintptr(unsafe.Pointer(&a[0])), uintptr(unsafe.Pointer(&e[0])), atEmptyPath, 0)
	runtime.KeepAlive(a)
	runtime.KeepAlive(e)
	runtime.KeepAlive(empty)
	return ErrExec
}

// Mark, rather than close, descriptors: Go may already own an epoll/eventfd
// pair when inherited stdio is nonblocking. Nothing above stderr survives exec.
func markInheritedDescriptors(closeRange func(uintptr, uintptr, uintptr) syscall.Errno, readDir func(string) ([]os.DirEntry, error)) error {
	const closeRangeCloexec = 4
	e := closeRange(3, uintptr(^uint32(0)), closeRangeCloexec)
	if e == 0 {
		return nil
	}
	if e != syscall.ENOSYS && e != syscall.EINVAL {
		return ErrProcess
	}
	// Old kernels may lack the syscall or its CLOEXEC flag. Enumerate the
	// actual open set, independent of RLIMIT_NOFILE; never close a live fd.
	entries, err := readDir("/proc/self/fd")
	if err != nil {
		return ErrProcess
	}
	for _, entry := range entries {
		fd, err := strconv.ParseUint(entry.Name(), 10, 32)
		if err != nil {
			return ErrProcess
		}
		if fd < 3 {
			continue
		}
		_, _, e := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_SETFD, syscall.FD_CLOEXEC)
		// ReadDir's own descriptor, or a runtime descriptor, may have closed.
		// The launcher starts no goroutines; new Go runtime fds use CLOEXEC.
		if e != 0 && e != syscall.EBADF {
			return ErrProcess
		}
	}
	return nil
}

// PrepareProcess is only called in the standalone launcher, after argument
// classification. Never call it inside a hosting service or a unit-test runner.
func PrepareProcess() error {
	if markInheritedDescriptors(func(first, last, flags uintptr) syscall.Errno {
		const closeRange = 436
		_, _, e := syscall.RawSyscall(closeRange, first, last, flags)
		return e
	}, os.ReadDir) != nil {
		return ErrProcess
	}
	// Disable core dumps before any configuration (including the token) is read.
	if syscall.Setrlimit(syscall.RLIMIT_CORE, &syscall.Rlimit{Cur: 0, Max: 0}) != nil {
		return ErrProcess
	}
	const prSetDumpable = 4
	_, _, e := syscall.RawSyscall6(syscall.SYS_PRCTL, prSetDumpable, 0, 0, 0, 0, 0)
	if e != 0 {
		return ErrProcess
	}
	syscall.Umask(0077)
	signal.Reset()
	// Caught Go handlers must remain while Go is running (including the signal
	// used by AllThreadsSyscall). exec resets caught handlers in the kernel.
	// Ignored dispositions survive exec, so explicitly restore those now.
	type sigaction struct {
		handler, flags, restorer uintptr
		mask                     uint64
	}
	for sig := uintptr(1); sig <= 64; sig++ {
		if sig == uintptr(syscall.SIGKILL) || sig == uintptr(syscall.SIGSTOP) {
			continue
		}
		var old sigaction
		_, _, e = syscall.RawSyscall6(syscall.SYS_RT_SIGACTION, sig, 0, uintptr(unsafe.Pointer(&old)), 8, 0, 0)
		if e != 0 {
			return ErrProcess
		}
		if old.handler == 1 {
			var def sigaction
			_, _, e = syscall.RawSyscall6(syscall.SYS_RT_SIGACTION, sig, uintptr(unsafe.Pointer(&def)), 0, 8, 0, 0)
			if e != 0 {
				return ErrProcess
			}
		}
	}
	if syscall.Chdir("/") != nil {
		return ErrProcess
	}
	return nil
}
