//go:build linux

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/WilliamLi0623/codex-homelab/internal/opsmcp"
)

func TestX9Cancellation(t *testing.T) {
	runner := w9Build(t, t.TempDir(), "homelab-run-agent")
	ops := w9Build(t, t.TempDir(), "homelab-ops-mcp")
	for _, name := range []string{"lost_reply", "budget"} {
		t.Run(name, func(t *testing.T) {
			f := newX9Fixture(t, runner, ops, filepath.Join(t.TempDir(), "case"))
			if name == "budget" {
				f.cfg.RunBudget.RuntimeSeconds = 1
				f.restartProduction()
			}
			f.configureHarness(true)
			f.prepare(f.create(1), 1)
			f.call("start_run", w9StartArgs(f.req), "")
			deadline := time.Now().Add(10 * time.Second)
			for {
				if _, err := os.Stat(filepath.Join(f.root, "harness-ready")); err == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("harness readiness barrier not reached")
				}
				time.Sleep(10 * time.Millisecond)
			}
			cancels := 0
			if name == "lost_reply" {
				x5Lose(t, f.w9Fixture, "cancel", false)
				f.call("cancel_run", f.runArgs("cancel"), "outcome_uncertain")
				cancels = 1
			}
			// Restart while retaining the native supervisor and its original deadline.
			f.restartProduction()
			for {
				var rec struct {
					Status opsmcp.RunStatus `json:"status"`
				}
				out := f.call("get_run", map[string]any{"run_id": opsmcp.RunIdentity(f.req)}, "")
				if err := json.Unmarshal([]byte(out), &rec); err != nil {
					t.Fatal(err)
				}
				if rec.Status == opsmcp.RunStatusCanceled {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("authoritative cancellation/quiescence not observed")
				}
				time.Sleep(10 * time.Millisecond)
			}
			if name == "lost_reply" {
				f.noUnknownEscape()
				f.call("cancel_run", f.runArgs("cancel"), "outcome_uncertain")
				f.call("reconcile_run", w9KeyArgs("w9:attempt:1:cancel"), "")
			}
			f.call("retain_run", f.runArgs("collect"), opsmcp.ErrResultUnavailable.Error())
			f.call("collect_run", f.runArgs("collect"), opsmcp.ErrResultUnavailable.Error())
			f.next(opsmcp.ErrAttemptUnsettled.Error())
			f.call("destroy_worker", f.destroyArgs(), opsmcp.ErrAttemptUnsettled.Error())
			f.assertReserved(false)
			f.effects(x9Created, 1, cancels, 0, 0, 0)
			f.restartProduction()
			if name == "lost_reply" {
				f.call("reconcile_run", w9KeyArgs("w9:attempt:1:cancel"), "")
			}
			f.next(opsmcp.ErrAttemptUnsettled.Error())
			f.effects(x9Created, 1, cancels, 0, 0, 0)
		})
	}
}
