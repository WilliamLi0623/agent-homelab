//go:build linux && (amd64 || arm64)

package execenv

import (
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"testing"
)

func TestPrepareProcessSubprocess(t *testing.T) {
	if os.Getenv("EXECENV_PREPARE_TEST_CHILD") == "1" {
		// This test-only child owns all its descriptors and process state.
		// No real privilege drop or execveat is exercised.
		signal.Ignore(syscall.SIGTERM)
		if PrepareProcess() != nil {
			os.Exit(10)
		}
		flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, 200, syscall.F_GETFD, 0)
		if errno != 0 || flags&syscall.FD_CLOEXEC == 0 {
			os.Exit(11)
		}
		if syscall.Umask(0077) != 0077 {
			os.Exit(12)
		}
		cwd, err := os.Getwd()
		if err != nil || cwd != "/" {
			os.Exit(13)
		}
		// If the inherited ignored disposition survives, Kill returns and exit 14
		// proves that the preparation did not restore the default disposition.
		_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
		os.Exit(14)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	cmd := exec.Command(executable, "-test.run=^TestPrepareProcessSubprocess$")
	cmd.Env = append(os.Environ(), "EXECENV_PREPARE_TEST_CHILD=1")
	cmd.ExtraFiles = make([]*os.File, 198)
	cmd.ExtraFiles[197] = file // fd 200, above ordinary inherited handles
	output, err := cmd.CombinedOutput()
	exit, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatal("expected child termination after preparation")
	}
	status, ok := exit.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() || status.Signal() != syscall.SIGTERM || len(output) != 0 {
		t.Fatal("process preparation failed")
	}
}
