//go:build linux

package main

import (
	"path/filepath"
	"testing"
	"time"
)

func TestX9SlowTaskPoll(t *testing.T) {
	runner := w9Build(t, t.TempDir(), "homelab-run-agent")
	ops := w9Build(t, t.TempDir(), "homelab-ops-mcp")
	for _, kind := range []string{"vzclone", "vzconfig", "vzstart", "vzdestroy"} {
		t.Run(kind, func(t *testing.T) {
			f := newX9Fixture(t, runner, ops, filepath.Join(t.TempDir(), "case"))
			delayed := 0
			f.http.onPoll = func(got string, poll int) {
				if got == kind && poll == 2 {
					// Deliberately exceed the former one-second budget while
					// delivering a valid terminal reply. This models descheduling
					// or slow journal I/O; it is not a readiness wait or a retry.
					time.Sleep(1100 * time.Millisecond)
					delayed++
				}
			}
			// Reconstruction must retain the same fixture wait policy.
			f.restartProduction()
			f.prepare(f.create(1), 1)
			f.effects(x9Created, 0, 0, 0, 0, 0)
			if kind == "vzdestroy" {
				f.call("start_run", w9StartArgs(f.req), "")
				f.call("retain_run", f.runArgs("collect"), "")
				f.call("destroy_worker", f.destroyArgs(), "")
				f.effects([]string{"clone", "config", "boot", "destroy"}, 1, 0, 1, 1, 1)
			}
			if delayed != 1 {
				t.Fatalf("delayed terminal polls = %d, want 1", delayed)
			}
			for task, polls := range f.http.polls {
				want := 2
				if f.platform.tasks[task]["type"] == "vzdestroy" {
					// Destruction also rechecks the original receipt before
					// publishing completion after the initial wait.
					want = 3
				}
				if polls != want {
					t.Fatalf("task %s polls = %d, want %d", task, polls, want)
				}
			}
		})
	}
}
