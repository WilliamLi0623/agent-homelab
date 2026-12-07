//go:build unix

package main

import (
	"context"
	"io"
	"net/http"
	"syscall"
	"testing"
	"time"
)

// A real SIGTERM delivered to the process drives the same bounded shutdown:
// runController registers for the signal before it binds, so the test
// process is not terminated.
func TestControllerShutdownOnRealSIGTERM(t *testing.T) {
	const grace = 300 * time.Millisecond
	f := startShutdownFixture(t, context.Background(), grace)
	resp, err := http.Get("http://" + f.addr + "/test/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	<-f.streamStarted
	if err := syscall.Kill(syscall.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if code := f.waitExit(t, grace+10*time.Second); code != 0 {
		t.Fatalf("exit code after SIGTERM = %d, want 0", code)
	}
	if !f.storeClosed.Load() {
		t.Fatal("store not closed after SIGTERM")
	}
	_, _ = io.ReadAll(resp.Body)
}
