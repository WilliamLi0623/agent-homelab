//go:build !linux && !darwin && !freebsd && !netbsd && !openbsd && !dragonfly

package repositorysource

import "os/exec"

const supportsProcessGroups = false

func configureProcess(cmd *exec.Cmd) {}
func cleanupProcess(cmd *exec.Cmd)   {}
