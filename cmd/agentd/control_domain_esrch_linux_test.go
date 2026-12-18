//go:build linux

package main

import (
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

func TestIsProcessGone(t *testing.T) {
	t.Parallel()
	if !isProcessGone(os.ErrNotExist) {
		t.Fatal("expected os.ErrNotExist to count as gone")
	}
	if !isProcessGone(unix.ESRCH) {
		t.Fatal("expected unix.ESRCH to count as gone")
	}
	if isProcessGone(unix.EACCES) {
		t.Fatal("expected unix.EACCES not to count as gone")
	}
}
