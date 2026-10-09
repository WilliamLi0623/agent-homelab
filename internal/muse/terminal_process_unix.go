//go:build !windows

package muse

import (
	"os/exec"
	"syscall"
)

// confineTerminalProcess starts the command in its own process group and makes
// cancellation kill the whole group, so descendants of the shell cannot outlive
// the timeout or keep the output pipes open.
func confineTerminalProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
