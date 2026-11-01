//go:build linux

package main

import "syscall"

func setSubreaper() error {
	const prSetChildSubreaper = 36
	_, _, err := syscall.RawSyscall6(syscall.SYS_PRCTL, prSetChildSubreaper, 1, 0, 0, 0, 0)
	if err != 0 {
		return err
	}
	return nil
}
func waitChild() (bool, error) {
	_, err := syscall.Wait4(-1, nil, syscall.WNOHANG, nil)
	if err == syscall.ECHILD {
		return true, nil
	}
	return false, err
}
func interruptedWait(err error) bool { return err == syscall.EINTR }
