package codexsession

import (
	"context"
	"errors"
	"os/exec"
	"runtime"
	"testing"
	"time"
)

// Review finding 04-06: Close killed only the immediate process and then
// waited unconditionally for the reaper, which first needs protocol EOF. A
// descendant that inherited stdout kept the stream open, so Close ignored its
// own deadline for as long as the descendant lived.
func TestAppServerProcessCloseHonorsDeadlineWhenDescendantKeepsStdoutOpen(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("descendant fixture requires a POSIX shell")
	}
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("descendant fixture requires sh")
	}
	process, err := startAppServerCommand(context.Background(), shell, []string{"-c", "sleep 3 & printf 'ready\\n' >&2; wait"}, []string{"PATH=/usr/bin:/bin"})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	started := time.Now()
	closeErr := process.Close(ctx)
	elapsed := time.Since(started)
	if elapsed > time.Second {
		t.Fatalf("Close() returned after %v with a 30ms deadline; it waited for the descendant", elapsed)
	}
	// The deadline passed before the child exited, so a clean reap is not
	// claimed.
	if !errors.Is(closeErr, context.DeadlineExceeded) {
		t.Fatalf("Close() error = %v, want the context deadline", closeErr)
	}
	// The reaper must not stay pinned to the descendant's pipes either.
	select {
	case <-process.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("process reaper stayed blocked on the descendant's inherited pipes")
	}
}
