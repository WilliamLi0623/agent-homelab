//go:build !linux

package main

import "os/exec"

func configureControlProcess(_ *exec.Cmd) {}
