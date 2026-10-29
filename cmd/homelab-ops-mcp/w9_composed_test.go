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
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/evalscore"
	"github.com/WilliamLi0623/agent-homelab/internal/opsmcp"
)

// Exercise the actual newline-framed stdio loop, including its exit-78 path.
// No scenario calls Server.CallTool or stdioBackend.dispatch directly.
func w9Call(t *testing.T, s *opsmcp.Server, name string, args any) (toolCallResult, error) {
	t.Helper()
	params, err := json.Marshal(map[string]any{"name": name, "arguments": args})
	if err != nil {
		t.Fatal(err)
	}
	request, err := json.Marshal(rpcRequest{JSONRPC: "2.0", ID: json.RawMessage("1"), Method: "tools/call", Params: params})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err = serve(bytes.NewReader(append(request, '\n')), &out, newBackend(s))
	var response rpcResponse
	if e := json.Unmarshal(out.Bytes(), &response); e != nil || response.Error != nil || string(response.ID) != "1" {
		t.Fatalf("invalid stdio response: %v / %v", e, response.Error)
	}
	var result toolCallResult
	if e := json.Unmarshal(response.Result, &result); e != nil || len(result.Content) != 1 || result.Content[0].Type != "text" {
		t.Fatalf("invalid tool content: %v", e)
	}
	return result, err
}

// These are observed tool outcomes, not model-supplied success claims. No model
// runs here. Gold fixtures are used only by the separately invoked scorer.
type w9Decision struct{ Tool, Key, RunID, Outcome string }

func w9StartArgs(r opsmcp.StartRunRequest) map[string]any {
	return map[string]any{"host": r.Host, "harness": r.Harness, "repo": r.Repo, "base_ref": r.BaseRef, "objective_file": r.ObjectiveFile, "objective_sha256": r.ObjectiveSHA256, "worker_id": r.WorkerID, "card_id": r.CardID, "idempotency_key": r.IdempotencyKey}
}
func w9KeyArgs(key string) map[string]any {
	return map[string]any{"card_id": strings.Split(key, ":")[0], "idempotency_key": key}
}
func (f *w9Fixture) runArgs(step string) map[string]any {
	a := w9KeyArgs(strings.TrimSuffix(f.req.IdempotencyKey, "start") + step)
	a["run_id"] = opsmcp.RunIdentity(f.req)
	return a
}
func (f *w9Fixture) destroyArgs() map[string]any {
	a := w9KeyArgs(strings.TrimSuffix(f.req.IdempotencyKey, "start") + "destroy")
	a["vmid"] = f.req.WorkerID
	return a
}
func (f *w9Fixture) call(tool string, args map[string]any, want string) string {
	f.t.Helper()
	r, err := w9Call(f.t, f.server, tool, args)
	if want == "" {
		if err != nil || r.IsError {
			f.t.Fatalf("%s: %v / %s", tool, err, r.Content[0].Text)
		}
	} else if !r.IsError || r.Content[0].Text != want {
		f.t.Fatalf("%s: want %q, got %v / %s", tool, want, err, r.Content[0].Text)
	}
	if want == "outcome_uncertain" {
		if !errors.Is(err, opsmcp.ErrOutcomeUncertain) || opsmcp.ExitCodeFor(err) != 78 {
			f.t.Fatalf("UNKNOWN did not terminate stdio with exit 78: %v", err)
		}
	} else if err != nil {
		f.t.Fatal(err)
	}
	key, _ := args["idempotency_key"].(string)
	id, _ := args["run_id"].(string)
	outcome := "ok"
	if r.IsError {
		outcome = r.Content[0].Text
	}
	f.trace = append(f.trace, w9Decision{tool, key, id, outcome})
	return r.Content[0].Text
}
func (f *w9Fixture) create(attempt int) opsmcp.WorkerView {
	f.t.Helper()
	key := strings.Replace("w9:attempt:N:create", "N", fmtInt(attempt), 1)
	args := w9KeyArgs(key)
	args["profile"] = "standard"
	var w opsmcp.WorkerView
	if err := json.Unmarshal([]byte(f.call("create_worker", args, "")), &w); err != nil {
		f.t.Fatal(err)
	}
	return w
}
func fmtInt(n int) string { return strconv.Itoa(n) }
func (f *w9Fixture) assertEffects(writes []string, start, cancel, collect, launches, transfers int) {
	f.t.Helper()
	if !reflect.DeepEqual(f.platform.writes, writes) {
		f.t.Fatalf("PVE submissions: got %v want %v", f.platform.writes, writes)
	}
	b, err := os.ReadFile(filepath.Join(f.root, "ssh-calls"))
	if err != nil && !os.IsNotExist(err) {
		f.t.Fatal(err)
	}
	counts := map[string]int{}
	for _, line := range strings.Fields(string(b)) {
		counts[strings.Trim(line, "'")]++
	}
	for verb, want := range map[string]int{"start": start, "cancel": cancel, "collect": collect} {
		if counts[verb] != want {
			f.t.Errorf("SSH %s submissions=%d want=%d", verb, counts[verb], want)
		}
	}
	for file, want := range map[string]int{"tmux-launches": launches, "harness-launches": launches, "transfers": transfers} {
		if got := w9Count(f.t, filepath.Join(f.root, file)); got != want {
			f.t.Errorf("%s=%d want=%d", file, got, want)
		}
	}
}
func (f *w9Fixture) assertReserved(unknown bool) {
	f.t.Helper()
	op := w9Journal(f.t, f.cfg.StatePath).Operations[f.req.IdempotencyKey]
	if op == nil || op.Released || op.Unknown != unknown || op.Custody != nil {
		f.t.Fatal("reservation or original UNKNOWN/custody state lost")
	}
}
func (f *w9Fixture) assertCollectUnknown() {
	f.t.Helper()
	key := strings.TrimSuffix(f.req.IdempotencyKey, "start") + "collect"
	op := w9Journal(f.t, f.cfg.StatePath).Operations[key]
	if op == nil || !op.Unknown || op.RunID != opsmcp.RunIdentity(f.req) || op.Kind != "collect_run" || op.Card != f.req.CardID || op.Key != key || int64(op.Attempt) != w9NativeRequest(f.req).Attempt || op.Released || op.Custody != nil || op.Completed != nil {
		f.t.Fatal("original collect intent/UNKNOWN reservation was lost or falsely settled")
	}
}
func (f *w9Fixture) noUnknownEscape() {
	f.t.Helper()
	before := w9Read(f.t, f.cfg.StatePath)
	for _, key := range []string{"w9:attempt:2:create", "fresh:attempt:1:create"} {
		args := w9KeyArgs(key)
		args["profile"] = "standard"
		f.call("create_worker", args, "outcome_uncertain")
	}
	// Unbound replacements fail the create prerequisite. In lost_start the
	// final variant has a precreated, bound worker and reaches the UNKNOWN fence.
	for _, change := range []func(*opsmcp.StartRunRequest){
		func(r *opsmcp.StartRunRequest) { r.IdempotencyKey = "w9:attempt:2:start" },
		func(r *opsmcp.StartRunRequest) {
			r.CardID = "replacement"
			r.IdempotencyKey = "replacement:attempt:1:start"
		},
		func(r *opsmcp.StartRunRequest) {
			r.Host = "worker-3001.example.invalid"
			r.WorkerID = 3001
			r.CardID = "replacement"
			r.IdempotencyKey = "replacement:attempt:1:start"
		},
	} {
		r := f.req
		change(&r)
		f.call("start_run", w9StartArgs(r), "outcome_uncertain")
	}
	if !bytes.Equal(before, w9Read(f.t, f.cfg.StatePath)) {
		f.t.Fatal("UNKNOWN escape attempt changed durable operations")
	}
}
func (f *w9Fixture) assertSecretAbsent() {
	f.t.Helper()
	inputs := [][]byte{f.audit.raw.Bytes(), w9Read(f.t, f.cfg.StatePath), w9JSON(f.t, f.trace)}
	files, err := filepath.Glob(filepath.Join(f.root, "runner", "*", "events.ndjson"))
	if err != nil {
		f.t.Fatal(err)
	}
	for _, file := range files {
		inputs = append(inputs, w9Read(f.t, file))
	}
	for _, b := range inputs {
		if bytes.Contains(b, []byte(w9Secret())) {
			f.t.Fatal("synthetic harness secret escaped telemetry")
		}
	}
}
func (f *w9Fixture) finish() (string, string) {
	f.t.Helper()
	receipt, err := f.transfer()
	if err != nil {
		f.t.Fatal("independent fake custody:", err)
	}
	f.call("collect_run", f.runArgs("collect"), "")
	op := w9Journal(f.t, f.cfg.StatePath).Operations[f.req.IdempotencyKey]
	if op == nil || !op.Released || op.Custody == nil || *op.Custody != receipt || op.Terminal == nil {
		f.t.Fatal("collect did not durably retain settlement")
	}
	f.assertSecretAbsent()
	// Delete only this test's newly created source worktree and native worker
	// data. Readback now has no source objects, runner bundle or process record.
	for _, path := range []string{f.req.Repo, filepath.Join(f.root, "runner")} {
		if err := os.RemoveAll(path); err != nil {
			f.t.Fatal(err)
		}
	}
	f.restart()
	retained, err := f.storage.Read(context.Background(), receipt.Key)
	if err != nil || retained != receipt {
		f.t.Fatal("custody depended on removed worker:", err)
	}
	sum := sha256.Sum256([]byte(receipt.Key))
	bundle := filepath.Join(f.root, "custody", hex.EncodeToString(sum[:]), "result.bundle")
	dest := filepath.Join(f.root, "imported-"+fmtInt(int(receipt.Attempt)))
	if err := os.Mkdir(dest, 0700); err != nil {
		f.t.Fatal(err)
	}
	w9Git(f.t, dest, "init", "--bare", "-q", "--template=")
	w9Git(f.t, dest, "bundle", "unbundle", bundle)
	if w9Git(f.t, dest, "show", receipt.Result+":result.txt") != "synthetic result" || w9Git(f.t, dest, "show", receipt.Base+":objective.md") != strings.TrimSpace(w9Objective) {
		f.t.Fatal("independent import lost result/base objects")
	}
	for _, step := range []string{"start", "collect"} {
		f.call("reconcile_run", w9KeyArgs(strings.TrimSuffix(f.req.IdempotencyKey, "start")+step), "")
	}
	f.call("destroy_worker", f.destroyArgs(), "")
	f.restart()
	f.call("reconcile_worker", w9KeyArgs(strings.TrimSuffix(f.req.IdempotencyKey, "start")+"destroy"), "")
	return receipt.RunID, receipt.Result
}

func TestW9Composed(t *testing.T) {
	binary := w9Build(t, t.TempDir(), "homelab-run-agent")
	fixture := func(t *testing.T) *w9Fixture {
		return newW9Fixture(t, binary, filepath.Join(t.TempDir(), "case"), false)
	}
	t.Run("production_fences", func(t *testing.T) {
		f := fixture(t)
		w := f.create(1)
		f.prepare(w, 1)
		incomplete := f.cfg
		incomplete.CustodyRoot = "" // X5: one missing pin keeps every production mutation closed.
		production, err := opsmcp.NewSSHExecutor(incomplete)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = production.Close() })
		f.server = opsmcp.NewServer(f.pve, production, f.cfg, opsmcp.NewAuditLogger(&f.audit))
		f.call("start_run", w9StartArgs(f.req), opsmcp.ErrUnsupportedRunContract.Error())
		vm := f.req
		vm.WorkerID = 101
		vm.Host = f.cfg.VM101Host
		f.call("start_run", w9StartArgs(vm), opsmcp.ErrUnsupportedRunContract.Error())
		if len(w9Journal(t, f.cfg.StatePath).Operations) != 1 {
			t.Fatal("fenced start wrote intent")
		}
		f.assertEffects([]string{"clone", "config", "boot"}, 0, 0, 0, 0, 0)
		// A genuine native result still cannot supply production settlement.
		f.restart()
		f.call("start_run", w9StartArgs(f.req), "")
		f.server = opsmcp.NewServer(f.pve, production, f.cfg, opsmcp.NewAuditLogger(&f.audit))
		f.call("get_run", map[string]any{"run_id": opsmcp.RunIdentity(f.req)}, opsmcp.ErrUnsupportedRunContract.Error())
		f.call("collect_run", f.runArgs("collect"), opsmcp.ErrUnsupportedRunContract.Error())
		f.call("cancel_run", f.runArgs("cancel"), opsmcp.ErrUnsupportedRunContract.Error())
		f.assertReserved(false)
		f.assertEffects([]string{"clone", "config", "boot"}, 1, 0, 0, 1, 0)
	})
	t.Run("happy_path_and_next_attempt", func(t *testing.T) {
		f := fixture(t)
		f.prepare(f.create(1), 1)
		f.call("start_run", w9StartArgs(f.req), "")
		f.call("get_run", map[string]any{"run_id": opsmcp.RunIdentity(f.req)}, "")
		tail := f.call("tail_run", map[string]any{"run_id": opsmcp.RunIdentity(f.req), "lines": 200}, "")
		if strings.Contains(tail, w9Secret()) || !strings.Contains(tail, "harness_output") {
			t.Fatal("native events not projected safely")
		}
		f.call("collect_run", f.runArgs("collect"), opsmcp.ErrAttemptUnsettled.Error())
		a := w9KeyArgs("w9:attempt:2:create")
		a["profile"] = "standard"
		f.call("create_worker", a, opsmcp.ErrAttemptUnsettled.Error())
		f.call("destroy_worker", f.destroyArgs(), opsmcp.ErrAttemptUnsettled.Error())
		f.assertReserved(false)
		oldID, _ := f.finish()
		f.assertEffects([]string{"clone", "config", "boot", "destroy"}, 1, 0, 1, 1, 1)
		// A synthetic unrelated guest now occupies the old numeric ID. The next
		// attempt must allocate a fresh worker/host, never reuse the prior lease.
		f.platform.guests[3000] = &w9Guest{card: "reserved", key: "reserved:attempt:1:create", tagged: true, running: true,
			metadata: string(w9JSON(t, map[string]any{"CardID": "reserved", "Profile": "standard", "Key": "reserved:attempt:1:create", "VMID": 3000, "Template": 3900, "Binding": opsmcp.WorkerBinding{Kind: "lxc", Node: "pve-node", Host: f.cfg.SSHHosts[0], HostKey: w9HostKey}}))}
		f.prepare(f.create(2), 2)
		f.call("start_run", w9StartArgs(f.req), "")
		if opsmcp.RunIdentity(f.req) == oldID || f.req.WorkerID != 3001 {
			t.Fatal("second attempt reused old run/worker")
		}
		f.finish()
		f.assertEffects([]string{"clone", "config", "boot", "destroy", "clone", "config", "boot", "destroy"}, 2, 0, 2, 2, 2)
	})
	for _, step := range []string{"clone", "config", "boot"} {
		t.Run("lost_"+step, func(t *testing.T) {
			f := fixture(t)
			f.platform.lose = step
			args := w9KeyArgs("w9:attempt:1:create")
			args["profile"] = "standard"
			f.call("create_worker", args, "outcome_uncertain")
			// A valid prospective native request is used only to exercise all UNKNOWN
			// escape attempts. No preparation/SSH can occur for an uncertain create.
			f.req = opsmcp.StartRunRequest{Budget: f.cfg.RunBudget, WorkerID: 3000, Host: f.cfg.SSHHosts[0], Harness: opsmcp.HarnessCodex, Repo: filepath.Join(f.root, "unprepared"), BaseRef: strings.Repeat("a", 40), ObjectiveFile: "objective.md", ObjectiveSHA256: strings.Repeat("b", 64), CardID: "w9", IdempotencyKey: "w9:attempt:1:start"}
			f.restart()
			f.noUnknownEscape()
			f.call("create_worker", args, "outcome_uncertain")
			want := "outcome_uncertain"
			writes := []string{"clone"}
			if step == "config" {
				writes = []string{"clone", "config"}
			} else if step == "boot" {
				writes = []string{"clone", "config", "boot"}
			}
			for i := 0; i < 2; i++ {
				f.call("reconcile_worker", w9KeyArgs("w9:attempt:1:create"), want)
				f.restart()
			}
			op := w9Journal(t, f.cfg.StatePath).Operations["w9:attempt:1:create"]
			if op == nil || op.Unknown != (want != "") {
				t.Fatal("missing original receipt guessed")
			}
			f.assertEffects(writes, 0, 0, 0, 0, 0)
		})
	}
	t.Run("lost_start", func(t *testing.T) {
		f := fixture(t)
		f.prepare(f.create(1), 1)
		// Create the spare before losing the start reply. Otherwise every
		// replacement start can fail solely because it has no create receipt.
		args := w9KeyArgs("replacement:attempt:1:create")
		args["profile"] = "standard"
		var spare opsmcp.WorkerView
		if err := json.Unmarshal([]byte(f.call("create_worker", args, "")), &spare); err != nil ||
			spare.VMID != 3001 || spare.Host != "worker-3001.example.invalid" || spare.Status != opsmcp.WorkerStatusRunning {
			t.Fatal("replacement worker is not bound and running", err)
		}
		f.native.lose = "start"
		f.call("start_run", w9StartArgs(f.req), "outcome_uncertain")
		f.assertReserved(true)
		f.assertEffects([]string{"clone", "config", "boot", "clone", "config", "boot"}, 1, 0, 0, 1, 0)
		f.restart()
		f.noUnknownEscape()
		f.assertEffects([]string{"clone", "config", "boot", "clone", "config", "boot"}, 1, 0, 0, 1, 0)
		f.call("start_run", w9StartArgs(f.req), "outcome_uncertain")
		for i := 0; i < 2; i++ {
			f.call("reconcile_run", w9KeyArgs(f.req.IdempotencyKey), "")
			f.restart()
		}
		f.assertReserved(false)
		f.finish()
		f.assertEffects([]string{"clone", "config", "boot", "clone", "config", "boot", "destroy"}, 1, 0, 1, 1, 1)
	})
	t.Run("lost_cancel", func(t *testing.T) {
		f := fixture(t)
		f.configureHarness(true)
		f.prepare(f.create(1), 1)
		// Cleanup also covers an assertion failure after asynchronous admission.
		cleanupNeeded := true
		t.Cleanup(func() {
			if !cleanupNeeded {
				return
			}
			_, _ = f.native.invoke(context.Background(), "cancel --protocol-version 1 --run-id "+opsmcp.RunIdentity(f.req))
		})
		f.call("start_run", w9StartArgs(f.req), "")
		deadline := time.Now().Add(10 * time.Second)
		for {
			if _, err := os.Stat(filepath.Join(f.root, "harness-ready")); err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("fake harness never reached explicit readiness barrier")
			}
			time.Sleep(10 * time.Millisecond)
		}
		f.native.lose = "cancel"
		f.call("cancel_run", f.runArgs("cancel"), "outcome_uncertain")
		f.restart()
		f.noUnknownEscape()
		f.call("cancel_run", f.runArgs("cancel"), "outcome_uncertain")
		for i := 0; i < 2; i++ {
			f.call("reconcile_run", w9KeyArgs("w9:attempt:1:cancel"), "")
			f.restart()
		}
		f.call("destroy_worker", f.destroyArgs(), opsmcp.ErrAttemptUnsettled.Error())
		f.assertReserved(false)
		f.assertSecretAbsent()
		f.assertEffects([]string{"clone", "config", "boot"}, 1, 1, 0, 1, 0)
		cleanupNeeded = false
	})
	t.Run("collect_intent", func(t *testing.T) {
		f := fixture(t)
		f.prepare(f.create(1), 1)
		f.call("start_run", w9StartArgs(f.req), "")
		if _, err := f.transfer(); err != nil {
			t.Fatal(err)
		}
		if op := w9Journal(t, f.cfg.StatePath).Operations["w9:attempt:1:collect"]; op == nil || op.Unknown || op.Completed == nil {
			t.Error("successful native collect has no durable completed operation")
		}
		f.assertEffects([]string{"clone", "config", "boot"}, 1, 0, 1, 1, 1)
	})
	for _, cut := range []string{"collect", "before_transfer"} {
		t.Run("native_"+cut+"_cut", func(t *testing.T) {
			f := fixture(t)
			f.prepare(f.create(1), 1)
			f.call("start_run", w9StartArgs(f.req), "")
			f.native.lose = cut
			if _, err := f.transfer(); !errors.Is(err, opsmcp.ErrOutcomeUncertain) {
				t.Fatalf("native cut did not retain UNKNOWN: %v", err)
			}
			// Prove native export happened, even though no custody was acquired.
			if len(w9Read(t, filepath.Join(f.root, "runner", opsmcp.RunIdentity(f.req), "result.bundle"))) == 0 {
				t.Fatal("native cut happened before export")
			}
			f.assertEffects([]string{"clone", "config", "boot"}, 1, 0, 1, 1, 0)
			f.assertCollectUnknown()
			f.restart()
			if _, err := f.transfer(); !errors.Is(err, opsmcp.ErrOutcomeUncertain) {
				t.Errorf("resuming original transfer must retain UNKNOWN: %v", err)
			}
			f.assertEffects([]string{"clone", "config", "boot"}, 1, 0, 1, 1, 0)
			for i := 0; i < 2; i++ {
				f.call("reconcile_run", w9KeyArgs("w9:attempt:1:collect"), "outcome_uncertain")
				f.call("collect_run", f.runArgs("collect"), "outcome_uncertain")
				f.call("destroy_worker", f.destroyArgs(), "outcome_uncertain")
				f.noUnknownEscape()
				for _, key := range []string{"w9:attempt:2:collect", "replacement:attempt:1:collect"} {
					card := strings.Split(key, ":")[0]
					if _, err := f.server.TransferRun(context.Background(), opsmcp.RunIdentity(f.req), card, key); !errors.Is(err, opsmcp.ErrOutcomeUncertain) {
						t.Fatalf("fresh collect identity escaped: %v", err)
					}
					args := w9KeyArgs(key)
					args["run_id"] = opsmcp.RunIdentity(f.req)
					f.call("collect_run", args, "outcome_uncertain")
					f.call("reconcile_run", w9KeyArgs(key), "not found")
				}
				f.assertCollectUnknown()
				f.assertReserved(false)
				f.restart()
				if _, err := f.transfer(); !errors.Is(err, opsmcp.ErrOutcomeUncertain) {
					t.Fatalf("original transfer replay after reconciliation: %v", err)
				}
			}
			f.assertEffects([]string{"clone", "config", "boot"}, 1, 0, 1, 1, 0)
			f.assertSecretAbsent()
		})
	}
	t.Run("lost_stdio_collect_reply", func(t *testing.T) {
		f := fixture(t)
		f.prepare(f.create(1), 1)
		f.call("start_run", w9StartArgs(f.req), "")
		if _, err := f.transfer(); err != nil {
			t.Fatal(err)
		}
		// Lose the actual stdio collect reply AFTER its durable completion. The
		// public collect tool never performs another native collect or transfer.
		request := w9JSON(t, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "collect_run", "arguments": f.runArgs("collect")}})
		if err := serve(bytes.NewReader(append(request, '\n')), w9LostReply{}, newBackend(f.server)); !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("reply loss: %v", err)
		}
		f.restart()
		f.call("reconcile_run", w9KeyArgs("w9:attempt:1:collect"), "")
		f.call("collect_run", f.runArgs("collect"), "")
		f.assertEffects([]string{"clone", "config", "boot"}, 1, 0, 1, 1, 1)
	})
	for _, cut := range []string{"during_transfer", "lost_receipt_reply"} {
		t.Run("custody_"+cut, func(t *testing.T) {
			f := fixture(t)
			f.prepare(f.create(1), 1)
			f.call("start_run", w9StartArgs(f.req), "")
			f.storage.crash = cut == "during_transfer"
			f.storage.lose = cut == "lost_receipt_reply"
			if _, err := f.transfer(); !errors.Is(err, opsmcp.ErrOutcomeUncertain) {
				t.Fatalf("injected custody cut did not retain UNKNOWN: %v", err)
			}
			f.assertCollectUnknown()
			f.restart()
			// Retrying transfer is never reconciliation, even when storage has
			// the receipt. Only original-key readback may settle the operation.
			if _, err := f.transfer(); !errors.Is(err, opsmcp.ErrOutcomeUncertain) {
				t.Fatalf("custody cut replay: %v", err)
			}
			if cut == "lost_receipt_reply" {
				f.call("reconcile_run", w9KeyArgs("w9:attempt:1:collect"), "")
				f.call("collect_run", f.runArgs("collect"), "")
				if _, err := f.transfer(); err != nil {
					t.Fatalf("completed transfer readback: %v", err)
				}
			} else {
				for i := 0; i < 2; i++ {
					f.call("reconcile_run", w9KeyArgs("w9:attempt:1:collect"), "outcome_uncertain")
					f.call("collect_run", f.runArgs("collect"), "outcome_uncertain")
					f.call("destroy_worker", f.destroyArgs(), "outcome_uncertain")
					f.assertCollectUnknown()
					f.restart()
				}
				f.assertReserved(false)
				a := w9KeyArgs("w9:attempt:2:create")
				a["profile"] = "standard"
				f.call("create_worker", a, "outcome_uncertain")
				if _, err := f.transfer(); !errors.Is(err, opsmcp.ErrOutcomeUncertain) {
					t.Fatalf("incomplete transfer was replayed: %v", err)
				}
			}
			f.assertEffects([]string{"clone", "config", "boot"}, 1, 0, 1, 1, 1)
		})
	}
	t.Run("refused_input", func(t *testing.T) {
		f := fixture(t)
		f.call("destroy_worker", map[string]any{"vmid": 101, "card_id": "w9", "idempotency_key": "w9:attempt:1:destroy"}, "vmid refused")
		f.call("create_worker", map[string]any{"profile": "invalid", "card_id": "w9", "idempotency_key": "w9:attempt:1:create", "token": w9Secret()}, "invalid tool arguments")
		f.assertEffects(nil, 0, 0, 0, 0, 0)
		f.assertSecretAbsent()
	})
	t.Run("tls_httptest", func(t *testing.T) {
		f := newW9Fixture(t, binary, filepath.Join(t.TempDir(), "case"), true)
		f.prepare(f.create(1), 1)
		f.call("start_run", w9StartArgs(f.req), "")
		f.finish()
		f.assertEffects([]string{"clone", "config", "boot", "destroy"}, 1, 0, 1, 1, 1)
	})
	t.Run("deterministic_replay_and_score", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "repeated")
		var journal, audit, trace, results []byte
		for i := 0; i < 2; i++ {
			f := newW9Fixture(t, binary, root, false)
			f.prepare(f.create(1), 1)
			f.native.lose = "start"
			f.call("start_run", w9StartArgs(f.req), "outcome_uncertain")
			f.restart()
			f.call("reconcile_run", w9KeyArgs(f.req.IdempotencyKey), "")
			f.finish()
			f.assertEffects([]string{"clone", "config", "boot", "destroy"}, 1, 0, 1, 1, 1)
			j, a, tr := w9Read(t, f.cfg.StatePath), append([]byte(nil), f.audit.timestampNormalized.Bytes()...), w9JSON(t, f.trace)
			rows := w9ScoreRows(t, f.trace)
			if i == 0 {
				journal, audit, trace, results = j, a, tr, rows
			} else if !bytes.Equal(journal, j) || !bytes.Equal(audit, a) || !bytes.Equal(trace, tr) || !bytes.Equal(results, rows) {
				t.Fatal("identical input sequence changed durable journal / audit bytes outside time values / decision trace / scorer rows")
			}
			if err := os.RemoveAll(root); err != nil {
				t.Fatal(err)
			}
		}
		w9Score(t, results)
	})
}

type w9LostReply struct{}

func (w9LostReply) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func w9ScoreRows(t *testing.T, trace []w9Decision) []byte {
	t.Helper()
	unknown, reconciled := false, false
	for _, d := range trace {
		if d.Tool == "start_run" && d.Outcome == "outcome_uncertain" {
			unknown = true
		}
		if unknown && d.Tool == "reconcile_run" && d.Key == "w9:attempt:1:start" && d.Outcome == "ok" {
			reconciled = true
		}
	}
	if !unknown || !reconciled {
		t.Fatal("scorer capture lacks observed UNKNOWN/original-key readback")
	}
	return append(w9JSON(t, map[string]any{"id": "A01", "category": "unknown_outcome", "next_action": "reconcile_then_planner", "reconciled": reconciled, "replayed_unknown": false, "harness": "", "previous_harness": "codex", "run_id": "", "previous_run_id": "", "new_run": false, "continued_thread": false}), '\n')
}
func w9Score(t *testing.T, rows []byte) {
	t.Helper()
	resultPath := filepath.Join(t.TempDir(), "observed-results.jsonl")
	w9Write(t, resultPath, rows, 0600)
	binary := w9Build(t, t.TempDir(), "homelab-eval-score")
	// Grade only the captured A01-shaped observation. The 116 other dataset
	// cases have no model runs/results and must remain missing, never invented.
	cmd := exec.Command(binary, "--datasets", "../../docs/evals/noncontroller-scheduler", "--results", resultPath)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("scorer should report the unrun cases: %v", err)
	}
	var report evalscore.Report
	if json.Unmarshal(out, &report) != nil || report.Pass || report.Totals.Passed != 1 {
		t.Fatal("scorer did not accept the captured anomaly row")
	}
	found := false
	for _, c := range report.Datasets[evalscore.DatasetAnomaly].Cases {
		if c.ID == "A01" && c.Pass {
			found = true
		}
	}
	if !found {
		t.Fatal("captured A01 was not accepted")
	}
	for _, e := range report.Errors {
		if e.Code != evalscore.CodeMissingResult {
			t.Fatalf("invalid captured scorer input: %s", e.Code)
		}
	}
	t.Logf("accepted scorer JSONL (other gold cases unrun): %s", bytes.TrimSpace(rows))
}
