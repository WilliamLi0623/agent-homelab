//go:build !linux

package main

import "github.com/WilliamLi0623/agent-homelab/internal/execenv"

func setSubreaper() error        { return execenv.ErrProcess }
func waitChild() (bool, error)   { return false, execenv.ErrProcess }
func interruptedWait(error) bool { return false }
