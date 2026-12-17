//go:build !linux

package contractrunner

import (
	"fmt"
	"syscall"
	"time"
)

type subreaperState struct{}

func setUmask(mask int) int {
	return 0
}

func taskSysProcAttr() *syscall.SysProcAttr {
	return nil
}

func enableLinuxSubreaper() (subreaperState, error) {
	return subreaperState{}, fmt.Errorf("contract subreaper requires Linux /proc and pidfd support")
}

var (
	enableSubreaperFn  = enableLinuxSubreaper
	restoreSubreaperFn = func(subreaperState) error { return nil }
)

func preflightContainment() error {
	return fmt.Errorf("contract subreaper requires Linux /proc and pidfd support")
}

func settleCleanChildren(time.Duration) {}

func signalActiveChildren([]int, time.Duration) {}

func stopChildren(time.Duration, time.Duration, int) (bool, error) {
	return false, fmt.Errorf("contract subreaper requires Linux /proc and pidfd support")
}
