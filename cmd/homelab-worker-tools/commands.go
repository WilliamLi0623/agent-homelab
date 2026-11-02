package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"time"
)

// Fixed policy, not ambient configuration. No child inherits the caller's env.
type childCommand struct {
	path      string
	args, env []string
	dir       string
	files     []*os.File
	bound     int
}

var errChild = errors.New("child")
var errNotExhausted = errors.New("not-exhausted")

// Retain bounded stdout and discard stderr, including arbitrary Git diagnostics.
// Continue consuming after the cap so an oversized child cannot block the reader.
type cappedOutput struct {
	buffer   bytes.Buffer
	max      int
	overflow bool
}

func (b *cappedOutput) Write(p []byte) (int, error) {
	n := len(p)
	if n > b.max-b.buffer.Len() {
		p = p[:b.max-b.buffer.Len()]
		b.overflow = true
	}
	b.buffer.Write(p)
	return n, nil
}
func nativeChild(c childCommand) ([]byte, error) {
	if !filepath.IsAbs(c.path) || c.bound < 1 || c.bound > 64<<10 {
		return nil, errChild
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.path, c.args...)
	cmd.Env, cmd.Dir, cmd.ExtraFiles = c.env, c.dir, c.files
	cmd.WaitDelay = 100 * time.Millisecond
	out := &cappedOutput{max: c.bound}
	cmd.Stdout = out
	if cmd.Run() != nil || out.overflow {
		return nil, errChild
	}
	return out.buffer.Bytes(), nil
}
func child(cfg config, d dependencies, c childCommand) ([]byte, error) {
	out, err := d.child(c)
	// Never launch the next child or take a readback until this child's entire
	// descendant tree is exhausted. A late exhaustion cannot erase this failure.
	if !exhaustChildren(d, cfg.reapTimeout) {
		return nil, errNotExhausted
	}
	if err != nil || len(out) > c.bound {
		return nil, errChild
	}
	return out, nil
}
func childFailure(err error) (string, int) {
	if errors.Is(err, errNotExhausted) {
		return "not-exhausted", 1
	}
	return "refused child", 1
}

// The design refers to a helper effect grammar but supplies no regex. Use the
// run-agent's bounded identifier alphabet, with no path separators or dot.
var effectPattern = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$")
var basePattern = regexp.MustCompile("^(?:[0-9a-f]{40}|[0-9a-f]{64})$")

// Both P1 and P2 call this only after classifying the effect ID with
// effectPattern. The caller cannot supply a path or escape the compiled inbox.
func (cfg config) bundlePath(effectID string) string {
	return cfg.inbox + "/" + effectID + ".bundle"
}

// Kept byte-for-byte equal to output.go's unexported branchPattern; drift test.
var preparationBranchPattern = regexp.MustCompile("^refs/heads/[a-zA-Z0-9][a-zA-Z0-9_./-]{0,255}$")

func validWorktreeArgs(args []string) bool {
	return len(args) == 8 && args[2] == "--bundle-effect" && effectPattern.MatchString(args[3]) && args[4] == "--base" && basePattern.MatchString(args[5]) && args[6] == "--branch" && preparationBranchPattern.MatchString(args[7])
}
