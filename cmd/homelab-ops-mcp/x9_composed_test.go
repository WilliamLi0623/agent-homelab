//go:build linux

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/opsmcp"
	"github.com/WilliamLi0623/agent-homelab/internal/resultcustody"
)

var x9Created = []string{"clone", "config", "boot"}

// A failed audit acknowledgement cuts the production settle path after custody
// publication but before the completed-operation receipt. No journal is edited.
type x9AuditCut struct{ audit *w9Audit }

func (c x9AuditCut) Write(b []byte) (int, error) {
	if _, err := c.audit.Write(b); err != nil {
		return 0, err
	}
	return 0, io.ErrClosedPipe
}

func (f *x9Fixture) receipt() resultcustody.Receipt {
	f.t.Helper()
	op := w9Journal(f.t, f.cfg.StatePath).Operations[f.req.IdempotencyKey]
	if op == nil || op.Unknown || op.Terminal == nil || op.Custody == nil || !op.Released {
		f.t.Fatal("missing verified terminal/custody settlement")
	}
	storage, err := resultcustody.NewDurableFilesystem(f.cfg.CustodyRoot)
	if err != nil {
		f.t.Fatal(err)
	}
	got, err := storage.Read(context.Background(), f.runArgs("collect")["idempotency_key"].(string))
	if err != nil || got != *op.Custody || got.RunID != opsmcp.RunIdentity(f.req) || got.RequestHash != w9NativeRequest(f.req).Hash() {
		f.t.Fatal("independent custody disagrees with original request", err)
	}
	return got
}
func (f *x9Fixture) bundle(r resultcustody.Receipt) string {
	sum := sha256.Sum256([]byte(r.Key))
	return filepath.Join(f.cfg.CustodyRoot, hex.EncodeToString(sum[:]), r.SHA256+".bundle")
}
func (f *x9Fixture) importRetained(r resultcustody.Receipt) {
	f.t.Helper()
	dir := filepath.Join(f.root, "independent-import")
	if err := os.Mkdir(dir, 0700); err != nil {
		f.t.Fatal(err)
	}
	w9Git(f.t, dir, "init", "--bare", "-q", "--template=")
	w9Git(f.t, dir, "bundle", "verify", f.bundle(r))
	w9Git(f.t, dir, "bundle", "unbundle", f.bundle(r))
	w9Git(f.t, dir, "cat-file", "-e", r.Base+"^{commit}")
	w9Git(f.t, dir, "cat-file", "-e", r.Result+"^{commit}")
	w9Git(f.t, dir, "merge-base", "--is-ancestor", r.Base, r.Result)
	w9Git(f.t, dir, "fsck", "--full", "--strict")
	if w9Git(f.t, dir, "show", r.Result+":result.txt") != "synthetic result" || w9Git(f.t, dir, "show", r.Base+":objective.md") != strings.TrimSpace(w9Objective) {
		f.t.Fatal("retained objects differ")
	}
}
func (f *x9Fixture) next(want string) {
	a := w9KeyArgs("w9:attempt:2:create")
	a["profile"] = "standard"
	f.call("create_worker", a, want)
}
func (f *x9Fixture) loseReply(tool string, args map[string]any) {
	f.t.Helper()
	req := w9JSON(f.t, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": args}})
	if err := serve(bytes.NewReader(append(req, '\n')), w9LostReply{}, newBackend(f.server)); !errors.Is(err, io.ErrClosedPipe) {
		f.t.Fatal("stdio reply cut did not follow successful effect", err)
	}
}

func TestX9Composed(t *testing.T) {
	runner := w9Build(t, t.TempDir(), "homelab-run-agent")
	ops := w9Build(t, t.TempDir(), "homelab-ops-mcp")
	fixture := func(t *testing.T) *x9Fixture { return newX9Fixture(t, runner, ops, filepath.Join(t.TempDir(), "case")) }
	t.Run("first_run_and_next_attempt", func(t *testing.T) {
		f := fixture(t)
		f.prepare(f.create(1), 1)
		f.effects(x9Created, 0, 0, 0, 0, 0)
		if len(f.http.polls) != 3 {
			t.Fatal("not all async task receipts were polled")
		}
		for _, n := range f.http.polls {
			if n != 2 {
				t.Fatalf("async task polls=%d want 2", n)
			}
		}
		f.call("start_run", w9StartArgs(f.req), "")
		f.effects(x9Created, 1, 0, 0, 0, 0)
		id := opsmcp.RunIdentity(f.req)
		var rec struct {
			RunID  string           `json:"run_id"`
			Status opsmcp.RunStatus `json:"status"`
		}
		if err := json.Unmarshal([]byte(f.call("get_run", map[string]any{"run_id": id}, "")), &rec); err != nil || rec.RunID != id || rec.Status != opsmcp.RunStatusDone {
			t.Fatal("production observation", err)
		}
		tail := f.call("tail_run", map[string]any{"run_id": id, "lines": 200}, "")
		if !strings.Contains(tail, "harness_output") {
			t.Fatal("structured native event projection missing")
		}
		f.effects(x9Created, 1, 0, 0, 0, 0)
		f.call("collect_run", f.runArgs("collect"), opsmcp.ErrAttemptUnsettled.Error())
		f.next(opsmcp.ErrAttemptUnsettled.Error())
		f.call("destroy_worker", f.destroyArgs(), opsmcp.ErrAttemptUnsettled.Error())
		f.effects(x9Created, 1, 0, 0, 0, 0)
		f.call("retain_run", f.runArgs("collect"), "")
		f.effects(x9Created, 1, 0, 1, 1, 1)
		f.call("collect_run", f.runArgs("collect"), "")
		receipt := f.receipt()
		f.importRetained(receipt)
		f.effects(x9Created, 1, 0, 1, 1, 1)
		// The existing fresh-worker rule still requires cleanup on this fake only.
		f.next(opsmcp.ErrV1Unsupported.Error())
		f.call("destroy_worker", f.destroyArgs(), "")
		f.effects([]string{"clone", "config", "boot", "destroy"}, 1, 0, 1, 1, 1)
		// Independent inventory occupies the old numeric slot; no run host is reused.
		f.platform.guests[3000] = &w9Guest{card: "reserved", key: "reserved:attempt:1:create", tagged: true, running: true, metadata: string(w9JSON(t, map[string]any{"CardID": "reserved", "Profile": "standard", "Key": "reserved:attempt:1:create", "VMID": 3000, "Template": 3900, "Binding": opsmcp.WorkerBinding{Kind: "lxc", Node: "pve-node", Host: f.cfg.SSHHosts[0], HostKey: w9HostKey}}))}
		f.restartProduction()
		f.prepare(f.create(2), 2)
		writes := []string{"clone", "config", "boot", "destroy", "clone", "config", "boot"}
		f.effects(writes, 1, 0, 1, 1, 1)
		if f.req.WorkerID != 3001 || opsmcp.RunIdentity(f.req) == id {
			t.Fatal("attempt reused worker/run")
		}
		f.call("start_run", w9StartArgs(f.req), "")
		f.effects(writes, 2, 0, 1, 1, 1)
		f.call("retain_run", f.runArgs("collect"), "")
		f.call("collect_run", f.runArgs("collect"), "")
		f.receipt()
		f.effects(writes, 2, 0, 2, 2, 2)
		leases, err := filepath.Glob(filepath.Join(f.root, "runner", "lease-*"))
		if err != nil || len(leases) != 2 {
			t.Fatal("native leases were released", err)
		}
	})
	for _, step := range []string{"clone", "config", "boot", "destroy"} {
		t.Run("lost_"+step, func(t *testing.T) {
			f := fixture(t)
			tool, key := "create_worker", "w9:attempt:1:create"
			args := w9KeyArgs(key)
			args["profile"] = "standard"
			writes := []string{"clone"}
			start, chunks, receipts := 0, 0, 0
			if step == "config" {
				writes = append(writes, "config")
			}
			if step == "boot" {
				writes = append(writes, "config", "boot")
			}
			if step == "destroy" {
				f.prepare(f.create(1), 1)
				f.call("start_run", w9StartArgs(f.req), "")
				f.call("retain_run", f.runArgs("collect"), "")
				tool, key = "destroy_worker", "w9:attempt:1:destroy"
				args = f.destroyArgs()
				writes = []string{"clone", "config", "boot", "destroy"}
				start, chunks, receipts = 1, 1, 1
			}
			f.http.lose = step
			f.call(tool, args, "outcome_uncertain")
			f.effects(writes, start, 0, start, chunks, receipts)
			for i := 0; i < 2; i++ {
				f.restartProduction()
				f.call(tool, args, "outcome_uncertain")
				f.next("outcome_uncertain")
				f.call("reconcile_worker", w9KeyArgs(key), "outcome_uncertain")
				op := w9Journal(t, f.cfg.StatePath).Operations[key]
				if op == nil || !op.Unknown || op.Key != key || op.Released || op.Completed != nil {
					t.Fatal("missing original receipt guessed")
				}
				f.effects(writes, start, 0, start, chunks, receipts)
			}
		})
	}
	t.Run("known_task_restart", func(t *testing.T) {
		f := fixture(t)
		f.http.deny = "vzconfig"
		args := w9KeyArgs("w9:attempt:1:create")
		args["profile"] = "standard"
		f.call("create_worker", args, "outcome_uncertain")
		f.effects([]string{"clone", "config"}, 0, 0, 0, 0, 0)
		f.http.deny = ""
		f.restartProduction()
		f.call("reconcile_worker", w9KeyArgs("w9:attempt:1:create"), "")
		f.effects(x9Created, 0, 0, 0, 0, 0)
		f.prepare(f.create(1), 1)
		f.call("start_run", w9StartArgs(f.req), "")
		f.effects(x9Created, 1, 0, 0, 0, 0)
	})
	t.Run("lost_start_unknown_escape", func(t *testing.T) {
		f := fixture(t)
		f.prepare(f.create(1), 1)
		a := w9KeyArgs("replacement:attempt:1:create")
		a["profile"] = "standard"
		f.call("create_worker", a, "") // Precreated spare reaches the global UNKNOWN fence.
		x5Lose(t, f.w9Fixture, "start", false)
		f.call("start_run", w9StartArgs(f.req), "outcome_uncertain")
		writes := []string{"clone", "config", "boot", "clone", "config", "boot"}
		f.effects(writes, 1, 0, 0, 0, 0)
		f.assertReserved(true)
		f.restartProduction()
		f.noUnknownEscape()
		f.call("start_run", w9StartArgs(f.req), "outcome_uncertain")
		f.effects(writes, 1, 0, 0, 0, 0)
		f.call("reconcile_run", w9KeyArgs(f.req.IdempotencyKey), "")
		f.restartProduction()
		f.call("reconcile_run", w9KeyArgs(f.req.IdempotencyKey), "")
		f.assertReserved(false)
		f.effects(writes, 1, 0, 0, 0, 0)
		f.call("retain_run", f.runArgs("collect"), "")
		f.effects(writes, 1, 0, 1, 1, 1)
	})
	for _, cut := range []string{"collect_reply", "after_collect", "chunk_reply", "custody_ack", "collect_readback_ack"} {
		t.Run(cut, func(t *testing.T) {
			f := fixture(t)
			f.prepare(f.create(1), 1)
			f.call("start_run", w9StartArgs(f.req), "")
			want := "outcome_uncertain"
			receipts, chunks := 0, 0
			switch cut {
			case "collect_reply":
				x5Lose(t, f.w9Fixture, "collect", false)
			case "after_collect":
				x5Lose(t, f.w9Fixture, "bundle", true)
				chunks = 1
			case "chunk_reply":
				x5Lose(t, f.w9Fixture, "bundle", false)
				chunks = 1
			case "custody_ack":
				f.loseReply("retain_run", f.runArgs("collect"))
				want = ""
				receipts, chunks = 1, 1
			case "collect_readback_ack":
				f.call("retain_run", f.runArgs("collect"), "")
				f.loseReply("collect_run", f.runArgs("collect"))
				want = ""
				receipts, chunks = 1, 1
			}
			if want != "" {
				f.call("retain_run", f.runArgs("collect"), want)
				f.assertCollectUnknown()
				f.assertReserved(false)
			}
			if len(w9Read(t, filepath.Join(f.root, "runner", opsmcp.RunIdentity(f.req), "result.bundle"))) == 0 {
				t.Fatal("cut preceded native export")
			}
			f.effects(x9Created, 1, 0, 1, chunks, receipts)
			for i := 0; i < 2; i++ {
				f.restartProduction()
				f.call("retain_run", f.runArgs("collect"), want)
				f.call("reconcile_run", w9KeyArgs("w9:attempt:1:collect"), want)
				f.call("collect_run", f.runArgs("collect"), want)
				if want != "" {
					f.noUnknownEscape()
					f.assertCollectUnknown()
					f.assertReserved(false)
				} else {
					f.receipt()
				}
				f.effects(x9Created, 1, 0, 1, chunks, receipts)
			}
		})
	}
	t.Run("custody_before_completion", func(t *testing.T) {
		f := fixture(t)
		f.prepare(f.create(1), 1)
		f.call("start_run", w9StartArgs(f.req), "")
		f.server = opsmcp.NewServer(f.pve, f.ssh, f.cfg, opsmcp.NewAuditLogger(x9AuditCut{&f.audit}))
		f.call("retain_run", f.runArgs("collect"), "outcome_uncertain")
		f.assertCollectUnknown()
		f.effects(x9Created, 1, 0, 1, 1, 1)
		f.restartProduction()
		f.call("reconcile_run", w9KeyArgs("w9:attempt:1:collect"), "")
		f.call("retain_run", f.runArgs("collect"), "")
		f.call("collect_run", f.runArgs("collect"), "")
		f.receipt()
		f.effects(x9Created, 1, 0, 1, 1, 1)
	})
	t.Run("hostile_bundle", func(t *testing.T) {
		f := fixture(t)
		// Valid descendant commit, but a forbidden .git/config tree entry. This
		// reaches native export's strict independent Git object verifier. X5's
		// TestX5HostileBundles separately tests the durable receiver directly.
		harness := filepath.Join(f.root, "bin", "codex")
		script := string(w9Read(t, harness))
		// update-index rejects .git itself; construct the malicious tree with Git plumbing.
		script = strings.Replace(script, "git -c user.name=Fixture", `blob=$(printf 'hostile fixture' | git hash-object -w --stdin)
inner=$(printf '100644 blob %s\tconfig\n' "$blob" | git mktree)
base=$(git rev-parse HEAD)
tree=$(printf '040000 tree %s\t.git\n' "$inner" | git mktree)
export GIT_AUTHOR_NAME=Fixture GIT_COMMITTER_NAME=Fixture GIT_AUTHOR_EMAIL=fixture@example.invalid GIT_COMMITTER_EMAIL=fixture@example.invalid
tip=$(printf 'hostile fixture\n' | git commit-tree "$tree" -p "$base")
git update-ref HEAD "$tip"
exit 0
git -c user.name=Fixture`, 1)
		w9Write(t, harness, []byte(script), 0700)
		f.prepare(f.create(1), 1)
		f.call("start_run", w9StartArgs(f.req), "")
		f.call("retain_run", f.runArgs("collect"), "outcome_uncertain")
		if len(w9Read(t, filepath.Join(f.root, "runner", opsmcp.RunIdentity(f.req), "result.bundle"))) == 0 {
			t.Fatal("hostile case did not reach bundle verification")
		}
		f.effects(x9Created, 1, 0, 1, 0, 0)
		f.assertCollectUnknown()
		f.assertReserved(false)
		f.restartProduction()
		f.call("reconcile_run", w9KeyArgs("w9:attempt:1:collect"), "outcome_uncertain")
		f.next("outcome_uncertain")
		f.effects(x9Created, 1, 0, 1, 0, 0)
	})
	t.Run("custody_tamper_blocks_attempt", func(t *testing.T) {
		f := fixture(t)
		f.prepare(f.create(1), 1)
		f.call("start_run", w9StartArgs(f.req), "")
		f.call("retain_run", f.runArgs("collect"), "")
		receipt := f.receipt() // Valid independent bytes are the positive control.
		path := f.bundle(receipt)
		corrupt := w9Read(t, path)
		corrupt[len(corrupt)-1] ^= 1
		w9Write(t, path, corrupt, 0600)
		f.restartProduction()
		f.next(opsmcp.ErrAttemptUnsettled.Error())
		f.call("collect_run", f.runArgs("collect"), "outcome_uncertain")
		f.call("destroy_worker", f.destroyArgs(), opsmcp.ErrAttemptUnsettled.Error())
		f.effects(x9Created, 1, 0, 1, 1, 1)
	})
	t.Run("worker_lost_after_custody", func(t *testing.T) {
		f := fixture(t)
		f.prepare(f.create(1), 1)
		f.call("start_run", w9StartArgs(f.req), "")
		f.call("retain_run", f.runArgs("collect"), "")
		receipt := f.receipt()
		calls := w9Read(t, filepath.Join(f.root, "ssh-calls"))
		// Remove only freshly generated disposable source/runner fixtures. No real worker.
		for _, dir := range []string{f.req.Repo, filepath.Join(f.root, "runner")} {
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
		}
		w9Write(t, f.cfg.SSHBinary, []byte("#!/bin/sh\nprintf 'unexpected\\n' >> "+w9Quote(filepath.Join(f.root, "ssh-calls"))+"\nexit 255\n"), 0700)
		f.restartProduction()
		f.call("get_run", map[string]any{"run_id": receipt.RunID}, "")
		f.call("retain_run", f.runArgs("collect"), "")
		f.call("collect_run", f.runArgs("collect"), "")
		f.receipt()
		f.importRetained(receipt)
		if !bytes.Equal(calls, w9Read(t, filepath.Join(f.root, "ssh-calls"))) {
			t.Fatal("retained readback contacted lost worker")
		}
		f.effects(x9Created, 1, 0, 1, 1, 1)
	})
	t.Run("vm101_and_secret_arguments", func(t *testing.T) {
		f := fixture(t)
		before := w9Read(t, f.cfg.StatePath)
		f.call("destroy_worker", map[string]any{"vmid": 101, "card_id": "w9", "idempotency_key": "w9:attempt:1:destroy"}, "vmid refused")
		f.call("create_worker", map[string]any{"profile": "standard", "card_id": "w9", "idempotency_key": "w9:attempt:1:create", "token": f.cfg.Token}, "invalid tool arguments")
		f.effects(nil, 0, 0, 0, 0, 0)
		if !bytes.Equal(before, w9Read(t, f.cfg.StatePath)) {
			t.Fatal("refused input wrote intent")
		}
		f.prepare(f.create(1), 1)
		vm := f.req
		vm.WorkerID = 101
		vm.Host = f.cfg.VM101Host
		f.call("start_run", w9StartArgs(vm), opsmcp.ErrUnsupportedRunContract.Error())
		f.effects(x9Created, 0, 0, 0, 0, 0)
	})
	t.Run("byte_replay", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "repeat")
		var journal, audit, replies []byte
		for i := 0; i < 2; i++ {
			f := newX9Fixture(t, runner, ops, root)
			f.prepare(f.create(1), 1)
			x5Lose(t, f.w9Fixture, "start", false)
			f.call("start_run", w9StartArgs(f.req), "outcome_uncertain")
			f.restartProduction()
			f.call("reconcile_run", w9KeyArgs(f.req.IdempotencyKey), "")
			f.call("retain_run", f.runArgs("collect"), "")
			f.call("collect_run", f.runArgs("collect"), "")
			f.effects(x9Created, 1, 0, 1, 1, 1)
			j, a, r := w9Read(t, f.cfg.StatePath), append([]byte(nil), f.audit.timestampNormalized.Bytes()...), append([]byte(nil), f.replies.Bytes()...)
			if i == 0 {
				journal, audit, replies = j, a, r
			} else {
				if !bytes.Equal(journal, j) {
					t.Fatal("raw journal replay changed")
				}
				if !bytes.Equal(audit, a) {
					t.Fatal("audit changed outside top-level timestamps")
				}
				if !bytes.Equal(replies, r) {
					t.Fatal("stdio tool reply replay changed")
				}
			}
			if err := f.ssh.Close(); err != nil {
				t.Fatal(err)
			}
			f.ssh = nil
			if err := os.RemoveAll(root); err != nil {
				t.Fatal(err)
			}
		}
	})
}
