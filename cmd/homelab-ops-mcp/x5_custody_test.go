//go:build linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/WilliamLi0623/codex-homelab/internal/opsmcp"
)

// Reuse W9's real runner, fake SSH and validating LXC platform, but replace
// every test-only run/custody adapter with the exported production executor.
func x5Production(t *testing.T, f *w9Fixture) *opsmcp.ForcedSSH {
	t.Helper()
	ssh, err := opsmcp.NewSSHExecutor(f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ssh.Close() })
	f.server = opsmcp.NewServer(f.pve, ssh, f.cfg, opsmcp.NewAuditLogger(&f.audit))
	return ssh
}

func TestX5ProductionCustody(t *testing.T) {
	binary := w9Build(t, t.TempDir(), "homelab-run-agent")
	f := newW9Fixture(t, binary, filepath.Join(t.TempDir(), "case"), false)
	f.prepare(f.create(1), 1)
	x5Production(t, f)
	f.call("start_run", w9StartArgs(f.req), "")
	f.call("collect_run", f.runArgs("collect"), opsmcp.ErrAttemptUnsettled.Error())
	a := w9KeyArgs("w9:attempt:2:create")
	a["profile"] = "standard"
	f.call("create_worker", a, opsmcp.ErrAttemptUnsettled.Error())
	f.assertReserved(false)
	f.call("retain_run", f.runArgs("collect"), "")
	f.call("collect_run", f.runArgs("collect"), "")
	id := opsmcp.RunIdentity(f.req)
	rec, err := f.server.GetRun(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Status != opsmcp.RunStatusDone || w9Journal(t, f.cfg.StatePath).Operations[f.req.IdempotencyKey].Custody == nil {
		t.Fatal("journaled custody did not settle completed run")
	}
	f.assertSecretAbsent()
	if err := filepath.Walk(f.cfg.CustodyRoot, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() && bytes.Contains(w9Read(t, path), []byte(w9Secret())) {
			t.Error("secret in custody")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	before := w9Read(t, filepath.Join(f.root, "ssh-calls"))
	// Make the worker inaccessible without deleting its source, state or leases.
	w9Write(t, f.cfg.SSHBinary, []byte("#!/bin/sh\nexit 255\n"), 0700)
	x5Production(t, f)
	f.call("retain_run", f.runArgs("collect"), "")
	f.call("get_run", map[string]any{"run_id": id}, "")
	if !bytes.Equal(before, w9Read(t, filepath.Join(f.root, "ssh-calls"))) {
		t.Fatal("settled read contacted lost worker")
	}
	if _, err := f.server.TransferRun(context.Background(), id, f.req.CardID, f.runArgs("collect")["idempotency_key"].(string)); !errors.Is(err, opsmcp.ErrUnsupportedRunContract) {
		t.Fatal("library transfer bypassed retain_run", err)
	}
}

func x5Lose(t *testing.T, f *w9Fixture, action string, before bool) {
	t.Helper()
	script := string(w9Read(t, f.cfg.SSHBinary))
	effect := w9Quote(f.binary) + " >/dev/null 2>&1; "
	if before {
		effect = ""
	}
	cut := "case \"$command\" in \"'" + action + "' \"*) " + effect + "exit 255;; esac\n"
	script = strings.Replace(script, "exec "+w9Quote(f.binary), cut+"exec "+w9Quote(f.binary), 1)
	w9Write(t, f.cfg.SSHBinary, []byte(script), 0700)
}

func x5Count(t *testing.T, f *w9Fixture, verb string) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(f.root, "ssh-calls"))
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, line := range strings.Fields(string(b)) {
		if strings.Trim(line, "'") == verb {
			n++
		}
	}
	return n
}

func TestX5ProductionTransferCuts(t *testing.T) {
	binary := w9Build(t, t.TempDir(), "homelab-run-agent")
	for _, cut := range []string{"collect_reply", "chunk_reply", "after_collect", "acknowledgement"} {
		t.Run(cut, func(t *testing.T) {
			f := newW9Fixture(t, binary, filepath.Join(t.TempDir(), "case"), false)
			f.prepare(f.create(1), 1)
			x5Production(t, f)
			f.call("start_run", w9StartArgs(f.req), "")
			switch cut {
			case "collect_reply":
				x5Lose(t, f, "collect", false)
			case "chunk_reply":
				x5Lose(t, f, "bundle", false)
			case "after_collect":
				x5Lose(t, f, "bundle", true)
			}
			if cut == "acknowledgement" {
				request := w9JSON(t, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "retain_run", "arguments": f.runArgs("collect")}})
				if err := serve(bytes.NewReader(append(request, '\n')), w9LostReply{}, newBackend(f.server)); !errors.Is(err, io.ErrClosedPipe) {
					t.Fatal("lost acknowledgement", err)
				}
			} else {
				f.call("retain_run", f.runArgs("collect"), "outcome_uncertain")
				f.assertCollectUnknown()
				f.assertReserved(false)
			}
			calls := w9Read(t, filepath.Join(f.root, "ssh-calls"))
			chunks := x5Count(t, f, "bundle")
			if x5Count(t, f, "collect") != 1 {
				t.Fatal("collect not submitted once")
			}
			x5Production(t, f)
			want := "outcome_uncertain"
			if cut == "acknowledgement" {
				want = ""
			}
			f.call("retain_run", f.runArgs("collect"), want)
			f.call("reconcile_run", w9KeyArgs("w9:attempt:1:collect"), want)
			f.call("collect_run", f.runArgs("collect"), want)
			if cut != "acknowledgement" {
				f.noUnknownEscape()
				f.assertCollectUnknown()
				f.assertReserved(false)
			}
			if x5Count(t, f, "collect") != 1 || x5Count(t, f, "bundle") != chunks || !bytes.Equal(calls, w9Read(t, filepath.Join(f.root, "ssh-calls"))) {
				t.Fatal("restart repeated native transfer")
			}
			f.assertSecretAbsent()
		})
	}
}

func TestX5ProductionCancellationAndBudget(t *testing.T) {
	binary := w9Build(t, t.TempDir(), "homelab-run-agent")
	for _, budget := range []bool{false, true} {
		t.Run(fmt.Sprint(budget), func(t *testing.T) {
			f := newW9Fixture(t, binary, filepath.Join(t.TempDir(), "case"), false)
			if budget {
				f.cfg.RunBudget.RuntimeSeconds = 1
			}
			f.configureHarness(true)
			f.prepare(f.create(1), 1)
			x5Production(t, f)
			f.call("start_run", w9StartArgs(f.req), "")
			deadline := time.Now().Add(10 * time.Second)
			for {
				if _, err := os.Stat(filepath.Join(f.root, "harness-ready")); err == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("harness readiness barrier")
				}
				time.Sleep(10 * time.Millisecond)
			}
			if !budget {
				x5Lose(t, f, "cancel", false)
				f.call("cancel_run", f.runArgs("cancel"), "outcome_uncertain")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			for {
				rec, err := f.server.GetRun(ctx, opsmcp.RunIdentity(f.req))
				if err == nil && rec.Status == opsmcp.RunStatusCanceled {
					break
				}
				if ctx.Err() != nil {
					t.Fatal("quiescent cancellation not observed", err)
				}
				time.Sleep(10 * time.Millisecond)
			}
			x5Production(t, f)
			if !budget {
				f.call("cancel_run", f.runArgs("cancel"), "outcome_uncertain")
				f.call("reconcile_run", w9KeyArgs("w9:attempt:1:cancel"), "")
			}
			f.call("retain_run", f.runArgs("collect"), opsmcp.ErrResultUnavailable.Error())
			f.assertReserved(false)
			f.call("destroy_worker", f.destroyArgs(), opsmcp.ErrAttemptUnsettled.Error())
			want := 1
			if budget {
				want = 0
			}
			if x5Count(t, f, "cancel") != want || x5Count(t, f, "collect") != 0 {
				t.Fatal("cancel repeated or uncollectable result exported")
			}
			f.assertSecretAbsent()
		})
	}
}

func TestX5ProductionNextAttempt(t *testing.T) {
	binary := w9Build(t, t.TempDir(), "homelab-run-agent")
	f := newW9Fixture(t, binary, filepath.Join(t.TempDir(), "case"), false)
	f.prepare(f.create(1), 1)
	x5Production(t, f)
	f.call("start_run", w9StartArgs(f.req), "")
	a := w9KeyArgs("w9:attempt:2:create")
	a["profile"] = "standard"
	f.call("create_worker", a, opsmcp.ErrAttemptUnsettled.Error())
	f.call("retain_run", f.runArgs("collect"), "")
	oldID := opsmcp.RunIdentity(f.req)
	// Existing W5 also requires separately authorized cleanup. Exercise only
	// W9's validating fake platform here; native lease release remains a no-op.
	f.call("destroy_worker", f.destroyArgs(), "")
	f.platform.guests[3000] = &w9Guest{card: "reserved", key: "reserved:attempt:1:create", tagged: true, running: true, metadata: string(w9JSON(t, map[string]any{"CardID": "reserved", "Profile": "standard", "Key": "reserved:attempt:1:create", "VMID": 3000, "Template": 3900, "Binding": opsmcp.WorkerBinding{Kind: "lxc", Node: "pve-node", Host: f.cfg.SSHHosts[0], HostKey: w9HostKey}}))}
	f.prepare(f.create(2), 2)
	x5Production(t, f)
	f.call("start_run", w9StartArgs(f.req), "")
	if f.req.WorkerID != 3001 || opsmcp.RunIdentity(f.req) == oldID {
		t.Fatal("attempt reused worker or run")
	}
	f.call("retain_run", f.runArgs("collect"), "")
	if x5Count(t, f, "start") != 2 || x5Count(t, f, "collect") != 2 {
		t.Fatal("unexpected effect counts")
	}
	leases, err := filepath.Glob(filepath.Join(f.root, "runner", "lease-*"))
	if err != nil || len(leases) != 2 {
		t.Fatal("native leases released", err)
	}
	var j w9JournalValue
	if json.Unmarshal(w9Read(t, f.cfg.StatePath), &j) != nil || j.Operations[f.req.IdempotencyKey].Custody == nil {
		t.Fatal("second custody missing")
	}
}
