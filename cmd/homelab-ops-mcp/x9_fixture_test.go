//go:build linux

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/opsmcp"
	"github.com/WilliamLi0623/agent-homelab/internal/opsmcp/testfixture"
)

// Reuse only W9's transport, Git/harness setup and framing helpers. Never call
// newW9Fixture/restart/transfer: those install the test-only settlement adapter.
// Every server in X9 receives an unwrapped production ForcedSSH from the outset.
type x9Fixture struct {
	*w9Fixture
	env     map[string]string
	ssh     *opsmcp.ForcedSSH
	http    *x9HTTP
	replies bytes.Buffer
}

type x9HTTP struct {
	platform *w9Platform
	polls    map[string]int
	keys     map[string]string
	lose     string
	deny     string
	onPoll   func(kind string, poll int)
}

func (h *x9HTTP) RoundTrip(r *http.Request) (*http.Response, error) {
	p := h.platform
	if r.URL.Scheme != "https" || r.Header.Get("Authorization") != "synthetic-x9-token" {
		p.t.Fatal("production HTTP adapter omitted HTTPS or configured token")
	}
	path := strings.TrimPrefix(r.URL.Path, "/api2/json")
	rec := httptest.NewRecorder()
	if task := p.tasks[path]; task != nil {
		if r.Method != "GET" {
			p.t.Fatal("task poll is a mutation")
		}
		// Polling must use the receipt persisted under the ORIGINAL operation key.
		op := w9Journal(p.t, p.statePath).Operations[h.keys[path]]
		var journal struct{ Operations map[string]json.RawMessage }
		if err := json.Unmarshal(w9Read(p.t, p.statePath), &journal); err != nil {
			p.t.Fatal(err)
		}
		if op == nil || !op.Unknown || !bytes.Contains(journal.Operations[h.keys[path]], w9JSON(p.t, task["upid"])) {
			p.t.Fatal("poll preceded durable original task receipt")
		}
		h.polls[path]++
		if h.onPoll != nil {
			h.onPoll(task["type"].(string), h.polls[path])
		}
		if task["type"] == h.deny {
			rec.WriteHeader(http.StatusForbidden)
			_, _ = rec.Write([]byte(`{"data":null}`))
		} else {
			data := map[string]any{}
			for k, v := range task {
				data[k] = v
			}
			if h.polls[path] == 1 {
				data["status"] = "running"
				delete(data, "exitstatus")
			}
			_ = json.NewEncoder(rec).Encode(map[string]any{"data": data})
		}
	} else {
		// No successor may run while an acknowledged predecessor is still pending.
		if r.Method != "GET" {
			for task, n := range h.polls {
				if n < 2 {
					p.t.Fatalf("mutation before original task completed: %s", task)
				}
			}
		}
		p.ServeHTTP(rec, r)
		if r.Method != "GET" && rec.Code == 200 {
			if r.Method == "PUT" {
				// W9 models synchronous configuration; X9 models all three async stages.
				id := strings.Split(path, "/")[4]
				upid := fmt.Sprintf("UPID:pve-node:001:002:%03X:vzconfig:%s:<user>:", len(p.writes)+2, id)
				taskPath := "/nodes/pve-node/tasks/" + upid + "/status"
				p.tasks[taskPath] = map[string]any{"upid": upid, "node": "pve-node", "pid": 1, "pstart": 2, "starttime": len(p.writes) + 2, "type": "vzconfig", "id": id, "user": "<user>", "status": "stopped", "exitstatus": "OK"}
				rec = httptest.NewRecorder()
				_ = json.NewEncoder(rec).Encode(map[string]any{"data": upid})
			}
			var response struct {
				Data string `json:"data"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
				p.t.Fatal(err)
			}
			h.keys["/nodes/pve-node/tasks/"+response.Data+"/status"] = r.Header.Get("Idempotency-Key")
			if p.writes[len(p.writes)-1] == h.lose {
				h.lose = ""
				return nil, io.ErrUnexpectedEOF
			}
		}
	}
	response := rec.Result()
	response.Request = r
	return response, nil
}

func newX9Fixture(t *testing.T, runner, ops, root string) *x9Fixture {
	t.Helper()
	for _, dir := range []string{root, filepath.Join(root, "ops"), filepath.Join(root, "bin")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if st, err := os.Stat(dir); err != nil || st.Mode().Perm() != 0700 {
			t.Fatal("nonprivate fixture directory", err)
		}
	}
	f := &x9Fixture{w9Fixture: &w9Fixture{t: t, root: root, binary: runner}}
	f.env = testfixture.TrustFiles(t, "worker-3000.example.invalid")
	bindings := []map[string]any{}
	known := ""
	for _, id := range []int{3000, 3001} {
		host := fmt.Sprintf("worker-%d.example.invalid", id)
		bindings = append(bindings, map[string]any{"vmid": id, "host": host, "public_key": testfixture.PublicKey(0)})
		known += host + " " + testfixture.PublicKey(0) + "\n"
	}
	w9Write(t, f.env["HOMELAB_OPS_MCP_WORKER_HOSTS_FILE"], w9JSON(t, bindings), 0600)
	w9Write(t, f.env["HOMELAB_OPS_MCP_SSH_KNOWN_HOSTS_FILE"], []byte(known), 0600)
	for k, v := range map[string]string{
		"STATE_PATH": filepath.Join(root, "ops", "journal.json"), "AUDIT_PATH": filepath.Join(root, "ops", "audit.ndjson"), "CLIENT_GENERATION": "1",
		"SSH_BINARY": filepath.Join(root, "ssh"), "SSH_HOSTS": "worker-3000.example.invalid,worker-3001.example.invalid,vm101.example.invalid", "VM101_HOST": "vm101.example.invalid",
		"MAX_WORKERS": "2", "MAX_LARGE": "1", "VM101_MAX_RUNS": "0", "RUN_RUNTIME_SECONDS": "30", "RUN_FILE_SIZE_BYTES": "1048576",
		"PVE_BASE_URL": "https://pve-node.example.invalid", "PVE_NODE": "pve-node", "PVE_TOKEN": "synthetic-x9-token",
	} {
		f.env["HOMELAB_OPS_MCP_"+k] = v
	}
	var err error
	f.cfg, err = opsmcp.LoadConfig(f.env)
	if err != nil {
		t.Fatal(err)
	}
	f.cfg.AllowedHarnesses = []string{"codex"}
	// initialize-journal is a local command, deliberately not an MCP tool.
	cmd := exec.Command(ops, "initialize-journal")
	cmd.Env = []string{"HOMELAB_OPS_MCP_STATE_PATH=" + f.cfg.StatePath}
	if out, err := cmd.CombinedOutput(); err != nil || string(out) != "journal_initialized\n" {
		t.Fatalf("initialize-journal: %v / %s", err, out)
	}
	f.platform = &w9Platform{t: t, guests: map[int]*w9Guest{}, tasks: map[string]map[string]any{}, statePath: f.cfg.StatePath}
	f.http = &x9HTTP{platform: f.platform, polls: map[string]int{}, keys: map[string]string{}}
	script := "#!/bin/sh\nset -eu\nfor command do :; done\nexport SSH_ORIGINAL_COMMAND=\"$command\"\n" +
		"export PATH=" + w9Quote(filepath.Join(root, "bin")+":/usr/bin:/bin") + "\n" +
		"export HOMELAB_RUN_AGENT_STATE=" + w9Quote(filepath.Join(root, "runner")) + "\n" +
		"export HOMELAB_RUN_AGENT_ROOTS=" + w9Quote(root) + "\n" +
		"export HOMELAB_RUN_AGENT_TMUX=" + w9Quote(filepath.Join(root, "tmux")) + "\n" +
		"export HOMELAB_RUN_AGENT_HOST=\"$(cat " + w9Quote(filepath.Join(root, "host")) + ")\"\n" +
		"export HOMELAB_RUN_AGENT_WORKER_ID=\"$(cat " + w9Quote(filepath.Join(root, "worker")) + ")\"\n" +
		"printf '%s\\n' \"$command\" | cut -d ' ' -f 1 >> " + w9Quote(filepath.Join(root, "ssh-calls")) + "\n" +
		"exec " + w9Quote(runner) + "\n"
	w9Write(t, f.cfg.SSHBinary, []byte(script), 0700)
	f.configureHarness(false)
	f.restartProduction()
	t.Cleanup(func() {
		if f.ssh != nil {
			_ = f.ssh.Close()
		}
	})
	f.effects(nil, 0, 0, 0, 0, 0)
	return f
}

func (f *x9Fixture) restartProduction() {
	f.t.Helper()
	if f.ssh != nil {
		if err := f.ssh.Close(); err != nil {
			f.t.Fatal(err)
		}
	}
	var err error
	f.ssh, err = opsmcp.NewSSHExecutor(f.cfg)
	if err != nil {
		f.t.Fatal(err)
	}
	// The fake completes each task on its second poll, after checking durable
	// receipt ordering. This is a protocol test, not a one-second performance
	// test: create shares one budget across clone/config/boot and journal fsyncs.
	// Use the adapter's largest supported budget so scheduler/IO delays do not
	// manufacture UNKNOWN. Lost/denied replies still fail closed immediately;
	// production deadline/clock behavior is covered in opsmcp's task-wait tests.
	f.pve = opsmcp.NewProxmoxHTTP(opsmcp.ProxmoxHTTPConfig{BaseURL: f.cfg.PVEBaseURL, Node: f.cfg.PVENode, Pool: f.cfg.Pool, Token: f.cfg.Token, RootCAs: f.cfg.PVERootCAs, WorkerHosts: f.cfg.WorkerHosts, Client: &http.Client{Transport: f.http}, TaskWaitTimeout: 10 * time.Minute, TaskPollInterval: 10 * time.Millisecond})
	f.server = opsmcp.NewServer(f.pve, f.ssh, f.cfg, opsmcp.NewAuditLogger(&f.audit))
}

func (f *x9Fixture) call(tool string, args map[string]any, want string) string {
	f.t.Helper()
	out := f.w9Fixture.call(tool, args, want) // w9Call -> serve, not direct dispatch.
	f.replies.WriteString(out)
	f.replies.WriteByte('\n')
	f.secrets()
	return out
}
func (f *x9Fixture) create(attempt int) opsmcp.WorkerView {
	f.t.Helper()
	args := w9KeyArgs(fmt.Sprintf("w9:attempt:%d:create", attempt))
	args["profile"] = "standard"
	var worker opsmcp.WorkerView
	if err := json.Unmarshal([]byte(f.call("create_worker", args, "")), &worker); err != nil {
		f.t.Fatal(err)
	}
	return worker
}

// Counters are independent of journal success: HTTP submissions, native SSH
// verbs, actual harness launches, bundle chunks and independently published
// receipts. No fake Storage or AttemptSettler participates.
func (f *x9Fixture) effects(writes []string, start, cancel, collect, chunks, receipts int) {
	f.t.Helper()
	if !reflect.DeepEqual(f.platform.writes, writes) {
		f.t.Fatalf("PVE submissions: got %v want %v", f.platform.writes, writes)
	}
	for verb, want := range map[string]int{"start": start, "cancel": cancel, "collect": collect, "bundle": chunks} {
		if got := x5Count(f.t, f.w9Fixture, verb); got != want {
			f.t.Fatalf("SSH %s submissions: got %d want %d", verb, got, want)
		}
	}
	for _, file := range []string{"harness-launches", "tmux-launches"} {
		if got := w9Count(f.t, filepath.Join(f.root, file)); got != start {
			f.t.Fatalf("%s: got %d want %d", file, got, start)
		}
	}
	files, err := filepath.Glob(filepath.Join(f.cfg.CustodyRoot, "*", "receipt.json"))
	if err != nil || len(files) != receipts {
		f.t.Fatalf("custody publications: got %d want %d: %v", len(files), receipts, err)
	}
}
func (f *x9Fixture) secrets() {
	f.t.Helper()
	f.assertSecretAbsent()
	check := func(b []byte) {
		for _, secret := range []string{w9Secret(), f.cfg.Token} {
			if bytes.Contains(b, []byte(secret)) {
				f.t.Fatal("synthetic secret escaped public evidence")
			}
		}
	}
	check(f.replies.Bytes())
	check(f.audit.raw.Bytes())
	for _, dir := range []string{filepath.Dir(f.cfg.StatePath), f.cfg.CustodyRoot} {
		if err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			if info.Mode().IsRegular() {
				check(w9Read(f.t, path))
			}
			return nil
		}); err != nil {
			f.t.Fatal(err)
		}
	}
}
