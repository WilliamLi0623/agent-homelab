//go:build !linux

package main

import (
	"context"
	"fmt"
	"os"
)

func lockCustodyRoot(_ context.Context, rootDir string) (func(), error) {
	info, err := os.Stat(rootDir)
	if err != nil {
		return nil, fmt.Errorf("stat custody root: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("custody root %q is not a directory", rootDir)
	}
	return func() {}, nil
}
