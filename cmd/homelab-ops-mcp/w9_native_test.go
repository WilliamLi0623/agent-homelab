//go:build linux

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/opsmcp"
	"github.com/WilliamLi0623/agent-homelab/internal/opsmcp/testfixture"
	"github.com/WilliamLi0623/agent-homelab/internal/resultcustody"
	"github.com/WilliamLi0623/agent-homelab/internal/runcontract"
)

const w9Objective = "Create result.txt with the synthetic result.\n"

func w9Secret() string        { return "sk-" + strings.Repeat("syntheticW9", 4) }
func w9Quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
func w9Write(t *testing.T, path string, b []byte, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, b, mode); err != nil {
		t.Fatal(err)
	}
}
func w9Read(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func w9JSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func w9Git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + dir, "LANG=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_SYSTEM=" + os.DevNull,
		"GIT_AUTHOR_NAME=Fixture", "GIT_COMMITTER_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_EMAIL=fixture@example.invalid", "GIT_AUTHOR_DATE=2026-10-21T00:00:00Z", "GIT_COMMITTER_DATE=2026-10-21T00:00:00Z"}
	b, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("synthetic Git %v: %v: %s", args, err, b)
	}
	return strings.TrimSpace(string(b))
}
func w9Build(t *testing.T, dir, command string) string {
	t.Helper()
	path := filepath.Join(dir, command)
	cmd := exec.Command("go", "build", "-o", path, "../"+command)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v: %s", command, err, b)
	}
	return path
}

type w9Operation struct {
	Unknown, Released bool
	Kind, Card, Key   string
	Attempt           int
	RunID             string
	Start             *opsmcp.StartRunRequest
	Terminal          *opsmcp.RunRecord
	Custody           *resultcustody.Receipt
	Wire              []struct{ Method, Path string }
	Completed         *json.RawMessage
}
type w9JournalValue struct{ Operations map[string]*w9Operation }

func w9Journal(t *testing.T, path string) w9JournalValue {
	t.Helper()
	var j w9JournalValue
	if err := json.Unmarshal(w9Read(t, path), &j); err != nil {
		t.Fatal(err)
	}
	return j
}

// Keep raw audit bytes for secrecy and framing checks. The deterministic trace
// sink changes ONLY the wall-clock emission field, which is not a decision.
// Production audit timestamps are intentionally not claimed deterministic.
type w9Audit struct{ raw, timestampNormalized bytes.Buffer }

func TestW9AuditTimestampOnly(t *testing.T) {
	t.Parallel()
	// Keep field order, whitespace, string escapes, and even a nested time
	// unchanged. Re-marshalling a map would conceal unrelated byte changes.
	input := []byte("{ \"tool\":\"collect_run\", \"time\" : \"2026-10-21T01:02:03.456Z\", \"card\":\"\\u00779\", \"extra\":{\"time\":\"preserve\"} }\n")
	want := bytes.Replace(input, []byte("2026-10-21T01:02:03.456Z"), []byte("2026-10-21T00:00:00Z"), 1)
	var audit w9Audit
	if n, err := audit.Write(input); err != nil || n != len(input) {
		t.Fatalf("capture: %d / %v", n, err)
	}
	if !bytes.Equal(audit.raw.Bytes(), input) || !bytes.Equal(audit.timestampNormalized.Bytes(), want) {
		t.Fatal("audit normalization changed bytes outside the timestamp value")
	}
}

func (a *w9Audit) Write(b []byte) (int, error) {
	// Locate the top-level time value by decoder offsets. Splice only that
	// value into the original bytes; never re-encode keys, values or framing.
	decoder := json.NewDecoder(bytes.NewReader(b))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return 0, errors.New("audit record must be an object")
	}
	start, end := -1, -1
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return 0, err
		}
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return 0, err
		}
		if key == "time" {
			if start != -1 {
				return 0, errors.New("duplicate audit time")
			}
			var value string
			if err := json.Unmarshal(raw, &value); err != nil {
				return 0, err
			}
			if _, err := time.Parse(time.RFC3339Nano, value); err != nil {
				return 0, err
			}
			end = int(decoder.InputOffset())
			start = end - len(raw)
		}
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') || start == -1 {
		return 0, errors.New("missing audit time or invalid record")
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return 0, errors.New("trailing audit data")
	}
	a.raw.Write(b)
	a.timestampNormalized.Write(b[:start])
	a.timestampNormalized.WriteString(`"2026-10-21T00:00:00Z"`)
	a.timestampNormalized.Write(b[end:])
	return len(b), nil
}

type w9Fixture struct {
	t                     *testing.T
	root, binary, baseURL string
	cfg                   opsmcp.Config
	platform              *w9Platform
	pve                   *opsmcp.ProxmoxHTTP
	native                *w9Native
	custody               *opsmcp.FakeCustodyTransport
	storage               *w9Storage
	audit                 w9Audit
	server                *opsmcp.Server
	req                   opsmcp.StartRunRequest
	trace                 []w9Decision
}

func newW9Fixture(t *testing.T, binary, root string, loopback bool) *w9Fixture {
	t.Helper()
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	journalDir := filepath.Join(root, "ops")
	storageDir := filepath.Join(root, "custody")
	for _, dir := range []string{journalDir, storageDir, filepath.Join(root, "bin")} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	f := &w9Fixture{t: t, root: root, binary: binary}
	env := testfixture.TrustFiles(t, "worker-3000.example.invalid")
	// Both fake slots use the same real synthetic key material in the loader
	// and HTTP adapter; a separately invented fingerprint is no longer bound.
	bindings, _ := json.Marshal([]map[string]any{
		{"vmid": 3000, "host": "worker-3000.example.invalid", "public_key": testfixture.PublicKey(0)},
		{"vmid": 3001, "host": "worker-3001.example.invalid", "public_key": testfixture.PublicKey(0)},
	})
	w9Write(t, env["HOMELAB_OPS_MCP_WORKER_HOSTS_FILE"], bindings, 0600)
	w9Write(t, env["HOMELAB_OPS_MCP_SSH_KNOWN_HOSTS_FILE"], []byte("worker-3000.example.invalid "+testfixture.PublicKey(0)+"\nworker-3001.example.invalid "+testfixture.PublicKey(0)+"\n"), 0600)

	for k, v := range map[string]string{
		"STATE_PATH": filepath.Join(journalDir, "journal.json"), "AUDIT_PATH": filepath.Join(journalDir, "audit.ndjson"), "CLIENT_GENERATION": "1",
		"SSH_BINARY": filepath.Join(root, "ssh"), "SSH_HOSTS": "worker-3000.example.invalid,worker-3001.example.invalid,vm101.example.invalid", "VM101_HOST": "vm101.example.invalid",
		"MAX_WORKERS": "2", "MAX_LARGE": "1", "VM101_MAX_RUNS": "1", "RUN_RUNTIME_SECONDS": "30", "RUN_FILE_SIZE_BYTES": "1048576",
		"PVE_BASE_URL": "https://pve-node.example.invalid", "PVE_NODE": "pve-node", "PVE_TOKEN": "synthetic-w9-token",
	} {
		env["HOMELAB_OPS_MCP_"+k] = v
	}
	var configErr error
	f.cfg, configErr = opsmcp.LoadConfig(env)
	if configErr != nil {
		t.Fatal(configErr)
	}
	f.cfg.AllowedHarnesses = []string{"codex"}
	if err := opsmcp.InitializeJournal(f.cfg.StatePath); err != nil {
		t.Fatal(err)
	}
	f.platform = &w9Platform{t: t, guests: map[int]*w9Guest{}, tasks: map[string]map[string]any{}, statePath: f.cfg.StatePath}
	base, client := f.platform.client(t, loopback)
	f.baseURL = base
	f.pve = opsmcp.NewProxmoxHTTP(opsmcp.ProxmoxHTTPConfig{BaseURL: base, Node: "pve-node", Pool: opsmcp.PoolCodexWorkers, Client: client, WorkerHosts: f.cfg.WorkerHosts})
	// The transport script executes only the real runner. Provider variables are
	// absent; the fake harness is the only executable named codex in its PATH.
	script := "#!/bin/sh\nset -eu\nfor command do :; done\nexport SSH_ORIGINAL_COMMAND=\"$command\"\n" +
		"export PATH=" + w9Quote(filepath.Join(root, "bin")+":/usr/bin:/bin") + "\n" +
		"export HOMELAB_RUN_AGENT_STATE=" + w9Quote(filepath.Join(root, "runner")) + "\n" +
		"export HOMELAB_RUN_AGENT_ROOTS=" + w9Quote(root) + "\n" +
		"export HOMELAB_RUN_AGENT_TMUX=" + w9Quote(filepath.Join(root, "tmux")) + "\n" +
		"export HOMELAB_RUN_AGENT_HOST=\"$(cat " + w9Quote(filepath.Join(root, "host")) + ")\"\n" +
		"export HOMELAB_RUN_AGENT_WORKER_ID=\"$(cat " + w9Quote(filepath.Join(root, "worker")) + ")\"\n" +
		"printf '%s\\n' \"$command\" | cut -d ' ' -f 1 >> " + w9Quote(filepath.Join(root, "ssh-calls")) + "\n" +
		"exec " + w9Quote(binary) + "\n"
	w9Write(t, f.cfg.SSHBinary, []byte(script), 0700)
	f.configureHarness(false)
	f.restart()
	return f
}
func (f *w9Fixture) restart() {
	f.t.Helper()
	storage, err := resultcustody.NewFilesystem(filepath.Join(f.root, "custody"))
	if err != nil {
		f.t.Fatal(err)
	}
	f.storage = &w9Storage{Storage: storage, f: f}
	f.native = &w9Native{f: f}
	f.custody = &opsmcp.FakeCustodyTransport{SSHExecutor: f.native, Source: f.native, Storage: f.storage}
	f.server = opsmcp.NewServer(f.pve, f.custody, f.cfg, opsmcp.NewAuditLogger(&f.audit))
}
func (f *w9Fixture) configureHarness(block bool) {
	t := f.t
	tmux := "#!/bin/sh\nset -eu\ntest \"$#\" -eq 9\ntest \"$3\" = new-session\ntest \"$7\" = -c\nprintf 'launch\\n' >> " + w9Quote(filepath.Join(f.root, "tmux-launches")) + "\ncd \"$8\"\n"
	if block {
		tmux += "/bin/sh -c \"$9\" >/dev/null 2>&1 &\n"
	} else {
		tmux += "exec /bin/sh -c \"$9\"\n"
	}
	w9Write(t, filepath.Join(f.root, "tmux"), []byte(tmux), 0700)
	body := "#!/bin/sh\nset -eu\nprintf 'launch\\n' >> " + w9Quote(filepath.Join(f.root, "harness-launches")) + "\n" +
		"printf '%s\\n' " + w9Quote(w9Secret()) + "\n"
	if block {
		body += "printf 'ready\\n' > " + w9Quote(filepath.Join(f.root, "harness-ready")) + "\nexec sleep 30\n"
	} else {
		body += "printf 'synthetic result\\n' > result.txt\ngit add result.txt\n" +
			"export GIT_AUTHOR_DATE=2026-10-21T00:00:00Z GIT_COMMITTER_DATE=2026-10-21T00:00:00Z\n" +
			"git -c user.name=Fixture -c user.email=fixture@example.invalid -c commit.gpgsign=false commit -qm result\n"
	}
	w9Write(t, filepath.Join(f.root, "bin", "codex"), []byte(body), 0700)
}
func (f *w9Fixture) prepare(worker opsmcp.WorkerView, attempt int) {
	t := f.t
	t.Helper()
	if worker.Kind != "lxc" || worker.Status != opsmcp.WorkerStatusRunning || worker.Node != "pve-node" || worker.HostKey != w9HostKey {
		t.Fatal("preparation without a running bound LXC")
	}
	work := filepath.Join(f.root, fmt.Sprintf("work-%d", attempt))
	if err := os.Mkdir(work, 0700); err != nil {
		t.Fatal(err)
	}
	w9Git(t, work, "init", "-q", "--template=", "--initial-branch=result")
	w9Write(t, filepath.Join(work, "objective.md"), []byte(w9Objective), 0600)
	w9Git(t, work, "add", "objective.md")
	w9Git(t, work, "-c", "commit.gpgsign=false", "commit", "-qm", "base")
	if w9Git(t, work, "status", "--porcelain") != "" {
		t.Fatal("dirty prepared checkout")
	}
	digest := sha256.Sum256([]byte(w9Objective))
	f.req = opsmcp.StartRunRequest{Budget: f.cfg.RunBudget, WorkerID: worker.VMID, ObjectiveSHA256: hex.EncodeToString(digest[:]), Host: worker.Host, Harness: opsmcp.HarnessCodex, Repo: work, BaseRef: w9Git(t, work, "rev-parse", "HEAD"), ObjectiveFile: "objective.md", CardID: "w9", IdempotencyKey: fmt.Sprintf("w9:attempt:%d:start", attempt)}
	w9Write(t, filepath.Join(f.root, "host"), []byte(worker.Host), 0600)
	w9Write(t, filepath.Join(f.root, "worker"), []byte(strconv.Itoa(worker.VMID)), 0600)
}
func w9NativeRequest(r opsmcp.StartRunRequest) runcontract.Request {
	fields := strings.Split(r.IdempotencyKey, ":")
	n, _ := strconv.ParseInt(fields[2], 10, 64)
	return runcontract.Request{Budget: r.Budget, ProtocolVersion: 1, RunID: opsmcp.RunIdentity(r), CardID: r.CardID, Attempt: n, Host: r.Host, WorkerID: r.WorkerID, Worktree: r.Repo, Base: r.BaseRef, ObjectiveFile: r.ObjectiveFile, ObjectiveSHA256: r.ObjectiveSHA256, Harness: string(r.Harness)}
}

// Only this _test.go adapter supplies test settlement. It is deliberately NOT
// an embedded ForcedSSH: production start/cancel/collect remain unreachable.
// W9 decodes its real runner fixture directly; X5 separately exercises the
// production server adapter, whose exported ForcedSSH methods all refuse.
type w9Native struct {
	f    *w9Fixture
	lose string
}

func (n *w9Native) ValidateStart(r opsmcp.StartRunRequest) error {
	return w9NativeRequest(r).Validate()
}
func (n *w9Native) request(id string) (opsmcp.StartRunRequest, error) {
	var r opsmcp.StartRunRequest
	b, err := os.ReadFile(n.f.cfg.StatePath + ".run-" + id)
	if err != nil {
		return r, err
	}
	if json.Unmarshal(b, &r) != nil || opsmcp.RunIdentity(r) != id {
		return r, opsmcp.ErrOutcomeUncertain
	}
	return r, nil
}
func (n *w9Native) invoke(ctx context.Context, command string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, n.f.cfg.SSHBinary, command)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C"}
	cmd.WaitDelay = time.Second
	b, err := cmd.Output()
	if err != nil {
		return nil, opsmcp.ErrOutcomeUncertain
	}
	return b, nil
}
func (n *w9Native) StartRun(ctx context.Context, r opsmcp.StartRunRequest) (opsmcp.RunRecord, error) {
	j := w9Journal(n.f.t, n.f.cfg.StatePath)
	op := j.Operations[r.IdempotencyKey]
	if op == nil || !op.Unknown || op.Start == nil || *op.Start != r {
		n.f.t.Fatal("native start before durable full request")
	}
	w9Write(n.f.t, n.f.cfg.StatePath+".run-"+opsmcp.RunIdentity(r), w9JSON(n.f.t, r), 0600)
	_, err := n.invoke(ctx, "start --protocol-version 1 --request "+base64.RawURLEncoding.EncodeToString(w9JSON(n.f.t, w9NativeRequest(r))))
	if err != nil {
		return opsmcp.RunRecord{}, err
	}
	if n.lose == "start" {
		n.lose = ""
		return opsmcp.RunRecord{}, opsmcp.ErrOutcomeUncertain
	}
	return n.GetRun(ctx, opsmcp.RunIdentity(r))
}
func (n *w9Native) GetRun(ctx context.Context, id string) (opsmcp.RunRecord, error) {
	r, err := n.request(id)
	if err != nil {
		return opsmcp.RunRecord{}, err
	}
	// Async tmux's accepted launch can precede native worker admission. Read
	// until the actual bound record supplies a state; never invent a completion.
	deadline := time.Now().Add(10 * time.Second)
	for {
		p, err := n.observeRun(ctx, r)
		if err == nil && !p.OutcomeUncertain {
			status := w9Status(p.State, p.ExitCode)
			if status != opsmcp.RunStatusUnknown {
				return opsmcp.RunRecord{RunID: id, CardID: r.CardID, Host: r.Host, Harness: r.Harness, Status: status, ResultCommit: p.ResultCommit}, nil
			}
		}
		if time.Now().After(deadline) {
			return opsmcp.RunRecord{}, opsmcp.ErrOutcomeUncertain
		}
		time.Sleep(10 * time.Millisecond)
	}
}
func (n *w9Native) FindRun(ctx context.Context, r opsmcp.StartRunRequest) (opsmcp.RunRecord, error) {
	return n.GetRun(ctx, opsmcp.RunIdentity(r))
}

// These helpers consume only the synthetic real-runner fixture. Production's
// stricter framing/duplicate-key tests remain in internal/opsmcp.
func w9Status(state string, exit *int) opsmcp.RunStatus {
	switch state {
	case "running":
		return opsmcp.RunStatusRunning
	case "finished":
		if exit != nil && *exit != 0 {
			return opsmcp.RunStatusFailed
		}
		return opsmcp.RunStatusDone
	case "failed":
		return opsmcp.RunStatusFailed
	case "cancelled":
		return opsmcp.RunStatusCanceled
	}
	return opsmcp.RunStatusUnknown
}
func (n *w9Native) observeRun(ctx context.Context, r opsmcp.StartRunRequest) (opsmcp.P3RunObservation, error) {
	b, err := n.invoke(ctx, "status --protocol-version 1 --run-id "+opsmcp.RunIdentity(r))
	var p opsmcp.P3RunObservation
	decoder := json.NewDecoder(bytes.NewReader(b))
	decoder.DisallowUnknownFields()
	if err != nil || decoder.Decode(&p) != nil || p.ProtocolVersion != 1 || p.RunID != opsmcp.RunIdentity(r) || p.RequestHash != w9NativeRequest(r).Hash() || p.Attempt != w9NativeRequest(r).Attempt || p.Harness != string(r.Harness) || p.Base != r.BaseRef {
		return p, opsmcp.ErrOutcomeUncertain
	}
	if p.State == "finished" || p.State == "failed" || p.State == "cancelled" {
		if !p.Quiescent || p.LiveProcesses != 0 {
			return p, opsmcp.ErrOutcomeUncertain
		}
	}
	return p, nil
}
func (n *w9Native) TailRun(ctx context.Context, id string, lines int) ([]string, error) {
	r, err := n.request(id)
	if err != nil {
		return nil, err
	}
	b, err := n.invoke(ctx, "tail --protocol-version 1 --run-id "+id)
	if err != nil {
		return nil, err
	}
	var out []string
	var previous uint64
	for _, line := range bytes.Split(bytes.TrimSpace(b), []byte{'\n'}) {
		var e opsmcp.P3EventObservation
		if json.Unmarshal(line, &e) != nil || e.ProtocolVersion != 1 || e.RunID != id || e.RequestHash != w9NativeRequest(r).Hash() || e.Attempt != w9NativeRequest(r).Attempt || e.Sequence <= previous {
			return nil, opsmcp.ErrOutcomeUncertain
		}
		previous = e.Sequence
		event := opsmcp.StatusEvent{ProtocolVersion: e.ProtocolVersion, RequestHash: e.RequestHash, Sequence: e.Sequence, NativeKind: e.Kind, NativeState: e.State, Quiescent: e.Quiescent, LiveProcesses: e.LiveProcesses, Type: opsmcp.StatusEventStatus, RunID: e.RunID, Attempt: e.Attempt, State: w9Status(e.State, e.ExitCode), ExitStatus: e.ExitCode, ByteCount: int64(e.Bytes), LineCount: int64(e.Lines), Timestamp: e.Time, OutcomeUncertain: e.OutcomeUncertain, Truncated: e.Truncated}
		switch e.Kind {
		case "harness_output":
			event.Type = opsmcp.StatusEventProgress
		case "exit":
			event.Type = opsmcp.StatusEventExit
		}
		if e.OutcomeUncertain {
			event.State = opsmcp.RunStatusUnknown
		}
		out = append(out, string(w9JSON(n.f.t, event)))
	}
	if len(out) > lines {
		out = out[len(out)-lines:]
	}
	return out, nil
}
func (n *w9Native) CancelRun(ctx context.Context, id, key string) error {
	if op := w9Journal(n.f.t, n.f.cfg.StatePath).Operations[key]; op == nil || !op.Unknown || op.RunID != id {
		n.f.t.Fatal("cancel before durable intent")
	}
	_, err := n.invoke(ctx, "cancel --protocol-version 1 --run-id "+id)
	if err == nil && n.lose == "cancel" {
		n.lose = ""
		return opsmcp.ErrOutcomeUncertain
	}
	return err
}
func (n *w9Native) ObserveCancellation(ctx context.Context, r opsmcp.StartRunRequest) (opsmcp.CancellationObservation, error) {
	p, err := n.observeRun(ctx, r)
	if err != nil || p.State != "cancelled" || !p.CancelRequested || p.OutcomeUncertain {
		return opsmcp.CancellationObservation{}, opsmcp.ErrOutcomeUncertain
	}
	return opsmcp.CancellationObservation{RunID: p.RunID, RequestHash: p.RequestHash, Receipt: p.CancelReceipt, Quiescent: p.Quiescent, LiveProcesses: p.LiveProcesses}, nil
}
func (n *w9Native) CollectRun(context.Context, string, string) (opsmcp.CollectResult, error) {
	return opsmcp.CollectResult{}, opsmcp.ErrUnsupportedRunContract
}
func (n *w9Native) Describe(ctx context.Context, r opsmcp.StartRunRequest, rec opsmcp.RunRecord) (resultcustody.Receipt, error) {
	key := strings.TrimSuffix(r.IdempotencyKey, "start") + "collect"
	op := w9Journal(n.f.t, n.f.cfg.StatePath).Operations[key]
	if op == nil || !op.Unknown || op.Kind != "collect_run" || op.Key != key || op.Card != r.CardID || int64(op.Attempt) != w9NativeRequest(r).Attempt || op.RunID != rec.RunID || op.Completed != nil {
		n.f.t.Error("native collect before durable original-key intent")
	}
	b, err := n.invoke(ctx, "collect --protocol-version 1 --run-id "+rec.RunID)
	if err != nil {
		return resultcustody.Receipt{}, err
	}
	if n.lose == "collect" {
		// The real runner succeeded. Discard its output at the SSH submission
		// boundary before Describe or independent custody sees a receipt.
		n.lose = ""
		return resultcustody.Receipt{}, opsmcp.ErrOutcomeUncertain
	}
	var c struct {
		Run    opsmcp.P3RunObservation
		Bundle struct {
			Path, SHA256 string
			Size         int64
		}
	}
	if json.Unmarshal(b, &c) != nil || c.Run.RunID != rec.RunID || c.Run.RequestHash != w9NativeRequest(r).Hash() || c.Bundle.Path != rec.RunID+"/result.bundle" {
		return resultcustody.Receipt{}, opsmcp.ErrOutcomeUncertain
	}
	return resultcustody.Seal(resultcustody.Receipt{Key: strings.TrimSuffix(r.IdempotencyKey, "start") + "collect", RequestHash: c.Run.RequestHash, CardID: r.CardID, Attempt: c.Run.Attempt, RunID: rec.RunID, Status: string(rec.Status), Base: r.BaseRef, Result: rec.ResultCommit, SHA256: c.Bundle.SHA256, Size: c.Bundle.Size}), nil
}
func (n *w9Native) Open(_ context.Context, r resultcustody.Receipt) (io.ReadCloser, error) {
	if n.lose == "before_transfer" {
		n.lose = ""
		return nil, io.ErrUnexpectedEOF
	}
	return os.Open(filepath.Join(n.f.root, "runner", r.RunID, "result.bundle"))
}

type w9Storage struct {
	resultcustody.Storage
	f           *w9Fixture
	crash, lose bool
}

func (s *w9Storage) Put(ctx context.Context, r resultcustody.Receipt, src io.Reader) error {
	p := filepath.Join(s.f.root, "transfers")
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = f.WriteString("transfer\n")
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if s.crash {
		src = io.LimitReader(src, r.Size/2)
	}
	err = s.Storage.Put(ctx, r, src)
	if err == nil && s.lose {
		return io.ErrUnexpectedEOF
	}
	return err
}
func (f *w9Fixture) transfer() (resultcustody.Receipt, error) {
	ctx := context.Background()
	key := strings.TrimSuffix(f.req.IdempotencyKey, "start") + "collect"
	// This existing source/fake-only entry journals the original collect key
	// BEFORE Describe submits native collect. It is not a public MCP tool.
	if _, err := f.server.TransferRun(ctx, opsmcp.RunIdentity(f.req), f.req.CardID, key); err != nil {
		return resultcustody.Receipt{}, err
	}
	return f.storage.Read(ctx, key)
}
func w9Count(t *testing.T, path string) int {
	t.Helper()
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return bytes.Count(b, []byte{'\n'})
}
