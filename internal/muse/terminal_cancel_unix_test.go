//go:build !windows

package muse

import (
	"context"
	"testing"
	"time"
)

func TestTerminalCancelsChildProcessGroupQuickly(t *testing.T) {
	t.Parallel()
	terminal := &Terminal{Workspace: t.TempDir(), Timeout: 30 * time.Second}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(150 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	_, err := terminal.Run(ctx, "sleep 60")
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected cancelled command to return an error")
	}
	if elapsed > 3*time.Second {
		t.Fatalf("cancelled child process group took %s to unwind, want <= 3s", elapsed)
	}
}
