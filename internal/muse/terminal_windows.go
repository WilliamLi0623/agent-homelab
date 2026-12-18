//go:build windows

package muse

import (
	"os/exec"
	"time"
)

func configureTerminalCommand(cmd *exec.Cmd) {
	cmd.WaitDelay = 2 * time.Second
}
