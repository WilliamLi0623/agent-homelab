//go:build windows

package muse

import "os/exec"

// confineTerminalProcess has no process-group support on Windows; the
// terminal there remains bounded by WaitDelay only.
func confineTerminalProcess(*exec.Cmd) {}
