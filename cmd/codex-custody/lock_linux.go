//go:build linux

package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

func lockCustodyRoot(ctx context.Context, rootDir string) (func(), error) {
	f, err := os.Open(rootDir)
	if err != nil {
		return nil, fmt.Errorf("open custody root for lock: %w", err)
	}
	for {
		if ctx.Err() != nil {
			_ = f.Close()
			return nil, ctx.Err()
		}
		err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			return func() {
				_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
				_ = f.Close()
			}, nil
		}
		if err != unix.EWOULDBLOCK {
			_ = f.Close()
			return nil, fmt.Errorf("lock custody root: %w", err)
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}
