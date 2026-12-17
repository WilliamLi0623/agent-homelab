package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/opsmcp"
)

func testBackend(t *testing.T) *stdioBackend {
	fake := &fakeProxmoxMain{guests: make(map[int]opsmcp.ProxmoxGuest)}
	ssh := &fakeSSHMain{runs: make(map[string]opsmcp.RunRecord)}
	config := opsmcp.Config{WorkerHosts: map[int]opsmcp.WorkerHost{3000: {Host: "worker.example.invalid", HostKey: "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}}, ClientGeneration: 1, StatePath: filepath.Join(t.TempDir(), "operations.json"), Limits: opsmcp.Limits{MaxWorkers: 10, MaxLarge: 2, VM101MaxRuns: 1}, SSHHosts: []string{"<pve-ssh-alias>", "worker.example.invalid"}, VM101Host: "<pve-ssh-alias>", AllowedHarnesses: []string{"codex", "claude-code", "opencode"}}
	if err := os.Chmod(filepath.Dir(config.StatePath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := opsmcp.InitializeJournal(config.StatePath); err != nil {
		t.Fatal(err)
	}
	server := opsmcp.NewServer(fake, ssh, config, opsmcp.NullAudit())
	return &stdioBackend{server: server}
}

type fakeProxmoxMain struct {
	guests map[int]opsmcp.ProxmoxGuest
}

func (f *fakeProxmoxMain) ListWorkers(_ context.Context) ([]opsmcp.ProxmoxGuest, error) {
	out := make([]opsmcp.ProxmoxGuest, 0, len(f.guests))
	for _, g := range f.guests {
		out = append(out, g)
	}
	return out, nil
}

func (f *fakeProxmoxMain) GetGuest(_ context.Context, vmid int) (opsmcp.ProxmoxGuest, error) {
	g, ok := f.guests[vmid]
	if !ok {
		return opsmcp.ProxmoxGuest{}, opsmcp.ErrNotFound
	}
	return g, nil
}

func (f *fakeProxmoxMain) FindByCard(_ context.Context, cardID string) (opsmcp.ProxmoxGuest, bool, error) {
	for _, g := range f.guests {
		for _, tag := range g.Tags {
			if tag == "card-"+cardID {
				return g, true, nil
			}
		}
	}
	return opsmcp.ProxmoxGuest{}, false, nil
}

func (f *fakeProxmoxMain) CreateGuest(_ context.Context, req opsmcp.CreateWorkerRequest, vmid int) (opsmcp.ProxmoxGuest, error) {
	g := opsmcp.ProxmoxGuest{VMID: vmid, Pool: opsmcp.PoolCodexWorkers, Tags: []string{opsmcp.TagWorker, "card-" + req.CardID}, Status: opsmcp.WorkerStatusRunning, CardID: req.CardID, IdempotencyKey: req.IdempotencyKey, Profile: req.Profile}
	f.guests[vmid] = g
	return g, nil
}

func (f *fakeProxmoxMain) DestroyGuest(_ context.Context, vmid int, key string) error {
	delete(f.guests, vmid)
	return nil
}

func (f *fakeProxmoxMain) SnapshotVM101(_ context.Context, _, _ string) (string, error) {
	return "snapshot-receipt", nil
}

func (f *fakeProxmoxMain) RollbackVM101(_ context.Context, _, _, _ string) (string, error) {
	return "rollback-receipt", nil
}
func (f *fakeProxmoxMain) ObserveVM101(context.Context, string, string) (bool, error) {
	return true, nil
}

type fakeSSHMain struct {
	runs map[string]opsmcp.RunRecord
}

func (f *fakeSSHMain) StartRun(_ context.Context, req opsmcp.StartRunRequest) (opsmcp.RunRecord, error) {
	rec := opsmcp.RunRecord{RunID: opsmcp.RunIdentity(req), Status: opsmcp.RunStatusRunning, CardID: req.CardID, Host: req.Host, Harness: req.Harness}
	f.runs[rec.RunID] = rec
	return rec, nil
}

func (f *fakeSSHMain) GetRun(_ context.Context, runID string) (opsmcp.RunRecord, error) {
	rec, ok := f.runs[runID]
	if !ok {
		return opsmcp.RunRecord{}, opsmcp.ErrNotFound
	}
	return rec, nil
}

func (f *fakeSSHMain) TailRun(_ context.Context, runID string, _ int) ([]string, error) {
	if _, ok := f.runs[runID]; !ok {
		return nil, opsmcp.ErrNotFound
	}
	return []string{"line1"}, nil
}

func (f *fakeSSHMain) CancelRun(_ context.Context, runID, key string) error {
	rec, ok := f.runs[runID]
	if !ok {
		return opsmcp.ErrNotFound
	}
	rec.Status = opsmcp.RunStatusCanceled
	f.runs[runID] = rec
	return nil
}

func (f *fakeSSHMain) CollectRun(_ context.Context, runID, key string) (opsmcp.CollectResult, error) {
	if _, ok := f.runs[runID]; !ok {
		return opsmcp.CollectResult{}, opsmcp.ErrNotFound
	}
	return opsmcp.CollectResult{RunID: runID, Status: opsmcp.RunStatusDone}, nil
}

func roundTrip(t *testing.T, backend *stdioBackend, line string) rpcResponse {
	t.Helper()
	var input rpcRequest
	if err := json.Unmarshal([]byte(line), &input); err != nil {
		t.Fatal(err)
	}
	return backend.dispatch(input)
}

func TestStdioInitializeAndToolsList(t *testing.T) {
	t.Parallel()
	backend := testBackend(t)
	init := roundTrip(t, backend, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`)
	if init.Error != nil {
		t.Fatalf("initialize error = %+v", init.Error)
	}
	list := roundTrip(t, backend, `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`)
	if list.Error != nil {
		t.Fatalf("tools/list error = %+v", list.Error)
	}
	var result struct {
		Tools []opsmcp.ToolDefinition `json:"tools"`
	}
	if err := json.Unmarshal(list.Result, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Tools) != 14 {
		t.Fatalf("tool count = %d, want 14", len(result.Tools))
	}
}

func TestStdioToolsCallExecutesGuardrailedTools(t *testing.T) {
	t.Parallel()
	backend := testBackend(t)
	call := roundTrip(t, backend, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"create_worker","arguments":{"profile":"standard","card_id":"card-1","idempotency_key":"card-1:attempt:1:create"}}}`)
	if call.Error != nil {
		t.Fatalf("tools/call error = %+v", call.Error)
	}
	var result toolCallResult
	if err := json.Unmarshal(call.Result, &result); err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("create_worker isError: %s", result.Content[0].Text)
	}
	var view opsmcp.WorkerView
	if err := json.Unmarshal([]byte(result.Content[0].Text), &view); err != nil {
		t.Fatalf("decode worker view: %v", err)
	}
	if view.VMID < opsmcp.DynamicVMIDMin || view.VMID > opsmcp.DynamicVMIDMax {
		t.Fatalf("VMID = %d out of range", view.VMID)
	}
}

func TestStdioToolsCallUnknownIsErrorResult(t *testing.T) {
	t.Parallel()
	backend := testBackend(t)
	call := roundTrip(t, backend, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"missing","arguments":{}}}`)
	if call.Error != nil {
		t.Fatalf("unknown tool top-level error = %+v, want tool result error", call.Error)
	}
	var result toolCallResult
	if err := json.Unmarshal(call.Result, &result); err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatalf("unknown tool result = %+v, want isError", result)
	}
}

func TestStdioToolsCallInvalidParamsIsErrorResult(t *testing.T) {
	t.Parallel()
	backend := testBackend(t)
	call := roundTrip(t, backend, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"destroy_worker","arguments":{"vmid":101,"card_id":"c1"}}}`)
	if call.Error != nil {
		t.Fatalf("invalid params top-level error = %+v, want tool result error", call.Error)
	}
	var result toolCallResult
	if err := json.Unmarshal(call.Result, &result); err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatalf("invalid params result = %+v, want isError", result)
	}
}

func TestStdioRunRejectsOversizeLine(t *testing.T) {
	backend := testBackend(t)
	var input bytes.Buffer
	input.WriteString(`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"get_worker","arguments":{"vmid":3010,"pad":"`)
	input.WriteString(strings.Repeat("x", maxPayload))
	input.WriteString(`"}}}`)
	var output bytes.Buffer
	// Feed through run() framing: an oversize line never reaches tool code.
	// bufio.Scanner reports token-too-long, which run() surfaces as an error.
	t.Setenv("HOMELAB_OPS_MCP_PVE_BASE_URL", "https://pve-node.example.invalid:8006")
	t.Setenv("HOMELAB_OPS_MCP_PVE_NODE", "pve-node")
	configureEnv(t, "https://example.invalid")
	err := run(&input, &output)
	if err == nil || !strings.Contains(err.Error(), "token too long") {
		t.Fatalf("run(oversize) error = %v, want token-too-long", err)
	}
	if output.String() != "" {
		t.Fatalf("oversize line produced output %q, want none", output.String())
	}
	_ = backend
}

func TestStdioRunRequiresConfig(t *testing.T) {
	t.Parallel()
	var output bytes.Buffer
	err := run(strings.NewReader(""), &output)
	if err == nil {
		t.Fatal("run() without env config = nil, want error")
	}
}

func (f *fakeSSHMain) FindRun(ctx context.Context, req opsmcp.StartRunRequest) (opsmcp.RunRecord, error) {
	for _, r := range f.runs {
		if r.CardID == req.CardID {
			return r, nil
		}
	}
	return opsmcp.RunRecord{}, opsmcp.ErrNotFound
}

func TestAttemptRefusalSurvivesStdioFraming(t *testing.T) {
	t.Parallel()
	for _, params := range []string{
		`{"name":"reuse_worker","arguments":{}}`,
		`{"name":"switch_harness","arguments":{}}`,
		`{"name":"start_run","arguments":{"switch_harness":true}}`,
		`{"name":"create_worker","arguments":{"reuse_worker":true}}`,
	} {
		backend := testBackend(t)
		var out bytes.Buffer
		input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":` + params + "}\n"
		if err := serve(strings.NewReader(input), &out, backend); err != nil {
			t.Fatal(err)
		}
		var rpc rpcResponse
		var result toolCallResult
		if json.Unmarshal(out.Bytes(), &rpc) != nil || json.Unmarshal(rpc.Result, &result) != nil || !result.IsError || len(result.Content) != 1 || !strings.Contains(result.Content[0].Text, "unsupported_v1") {
			t.Fatalf("v1 refusal lost in stdio: %s", out.String())
		}
	}
	if got := toolErrorText(opsmcp.ErrAttemptUnsettled); !strings.Contains(got, "custody") {
		t.Fatalf("settlement refusal lost in stdio: %s", got)
	}
}
