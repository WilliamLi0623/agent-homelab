package opsmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestTokenNeverAppearsInLogsOrReplies(t *testing.T) {
	fake := newFakeProxmox()
	var auditBuf bytes.Buffer
	srv := NewServer(fake, newFakeSSH(), testConfig(t), NewAuditLogger(&auditBuf))
	srv.SetTokenForTest("secret-token-xyz-123")
	ctx := context.Background()
	_, _ = srv.CreateWorker(ctx, CreateWorkerRequest{Profile: ProfileStandard, CardID: "card-1", IdempotencyKey: "card-1:attempt:1:create"})
	_, _ = srv.GetWorker(ctx, 3010)
	_, _ = srv.ListWorkers(ctx)
	out := auditBuf.String()
	if strings.Contains(out, "secret-token-xyz-123") {
		t.Fatalf("token appeared in audit log: %q", out)
	}
	encoded, err := json.Marshal(srv.LastReplyForTest())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "secret-token-xyz-123") {
		t.Fatalf("token appeared in reply: %s", encoded)
	}
}

func TestRedirectOnMutatingCallRefusedUnknownKept(t *testing.T) {
	var arrivals int
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		arrivals++
		if r.URL.Path == "/api2/json/mutation" {
			http.Redirect(w, r, "/redirected", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte(`{"data":null}`))
	}))
	defer server.Close()
	client := NewProxmoxHTTP(ProxmoxHTTPConfig{
		BaseURL: server.URL,
		Node:    "pve-node",
		Pool:    PoolCodexWorkers,
		Token:   "test-token",
		Client:  server.Client(),
	})
	err := client.MutateForTest(context.Background(), http.MethodPost, "/mutation", url.Values{"value": {"1"}})
	if !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatalf("redirecting mutate = %v, want ErrOutcomeUncertain", err)
	}
	if arrivals != 1 {
		t.Fatalf("redirect followed: arrivals=%d, want 1", arrivals)
	}
}

func TestMalformedReplyNeverSettles(t *testing.T) {
	for _, status := range []string{"", "running-ish", "RUNNING ", " succeeded", "done?", "ok", "unknown-lower"} {
		if _, err := ParseRunStatus(status); err == nil {
			t.Fatalf("ParseRunStatus(%q) = nil, want error", status)
		}
		if _, err := ParseWorkerStatus(status); err == nil {
			t.Fatalf("ParseWorkerStatus(%q) = nil, want error", status)
		}
	}
	// Unknown executor status must not clear UNKNOWN: reconcile keeps UNKNOWN.
	fake := newFakeProxmox()
	ssh := newFakeSSH()
	srv := NewServer(fake, ssh, testConfig(t), NullAudit())
	ctx := context.Background()
	rec, err := srv.StartRun(ctx, StartRunRequest{Budget: testBudget(), Host: "worker-1", Harness: HarnessCodex, Repo: "example", BaseRef: "main", ObjectiveFile: "obj.md", CardID: "c1", IdempotencyKey: "c1:attempt:1:start"})
	if err != nil {
		t.Fatalf("StartRun = %v", err)
	}
	ssh.runs[rec.RunID] = RunRecord{RunID: rec.RunID, Status: RunStatus("bogus-status"), CardID: "c1", Host: "worker-1", Harness: HarnessCodex}
	_, err = srv.ReconcileRun(ctx, rec.RunID)
	if err == nil {
		t.Fatalf("ReconcileRun(bogus) = nil, want error")
	}
	kept, _ := ssh.GetRun(ctx, rec.RunID)
	if kept.Status != RunStatus("bogus-status") {
		t.Fatalf("reconcile mutated the record: %+v", kept)
	}
}

func TestAuditOneNDJSONLinePerToolCall(t *testing.T) {
	fake := newFakeProxmox()
	var buf bytes.Buffer
	srv := NewServer(fake, newFakeSSH(), testConfig(t), NewAuditLogger(&buf))
	ctx := context.Background()
	_, _ = srv.CallTool(ctx, "create_worker", json.RawMessage(`{"profile":"standard","card_id":"card-1","idempotency_key":"card-1:attempt:1:create"}`))
	_, _ = srv.CallTool(ctx, "list_workers", json.RawMessage(`{}`))
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("audit lines = %d, want 2: %q", len(lines), buf.String())
	}
	for _, line := range lines {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("audit line is not JSON: %v: %q", err, line)
		}
		for _, key := range []string{"time", "profile", "tool", "card", "result"} {
			if _, ok := entry[key]; !ok {
				t.Fatalf("audit line missing %q: %q", key, line)
			}
		}
	}
	// No tokens, credentials, or full prompts in audit lines.
	for _, bad := range []string{"token", "secret", "credential", "objective", "prompt"} {
		if strings.Contains(strings.ToLower(buf.String()), bad) {
			t.Fatalf("audit contains %q: %q", bad, buf.String())
		}
	}
}

func TestToolAnnotations(t *testing.T) {
	tools := ToolTable()
	byName := make(map[string]ToolDefinition)
	for _, tool := range tools {
		byName[tool.Name] = tool
	}
	for _, name := range []string{"list_workers", "get_worker", "get_run", "tail_run", "reconcile_run"} {
		tool, ok := byName[name]
		if !ok {
			t.Fatalf("missing tool %q", name)
		}
		if !tool.Annotations.ReadOnlyHint {
			t.Fatalf("%s readOnlyHint = false, want true", name)
		}
	}
	if byName["reconcile_worker"].Annotations.ReadOnlyHint {
		t.Fatal("worker reconciliation may issue a never-submitted lifecycle step")
	}
	for _, name := range []string{"destroy_worker", "cancel_run", "rollback_vm101"} {
		tool, ok := byName[name]
		if !ok {
			t.Fatalf("missing tool %q", name)
		}
		if !tool.Annotations.DestructiveHint {
			t.Fatalf("%s destructiveHint = false, want true", name)
		}
	}
}

func TestRollbackNeedsExplicitConfirmation(t *testing.T) {
	fake := newFakeProxmox()
	srv := NewServer(fake, newFakeSSH(), testConfig(t), NullAudit())
	err := srv.RollbackVM101(context.Background(), RollbackParams{CardID: "c1", IdempotencyKey: "c1:attempt:1:rollback", Confirm: false})
	if !errors.Is(err, ErrInvalidArguments) {
		t.Fatalf("rollback without confirm = %v, want ErrInvalidArguments", err)
	}
	err = srv.RollbackVM101(context.Background(), RollbackParams{CardID: "c1", IdempotencyKey: "c1:attempt:1:rollback", Confirm: true, Confirmation: "wrong"})
	if !errors.Is(err, ErrInvalidArguments) {
		t.Fatalf("rollback with wrong confirmation = %v, want ErrInvalidArguments", err)
	}
}

func TestRunTimeoutUncertainExit78OnlyReconcileSettles(t *testing.T) {
	fake := newFakeProxmox()
	ssh := newFakeSSH()
	ssh.startErr = context.DeadlineExceeded
	srv := NewServer(fake, ssh, testConfig(t), NullAudit())
	_, err := srv.StartRun(context.Background(), StartRunRequest{Budget: testBudget(), Host: "worker-1", Harness: HarnessCodex, Repo: "example", BaseRef: "main", ObjectiveFile: "obj.md", CardID: "c9", IdempotencyKey: "c9:attempt:1:start"})
	if !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatalf("timeout StartRun = %v, want ErrOutcomeUncertain", err)
	}
	if got := ExitCodeFor(err); got != 78 {
		t.Fatalf("ExitCodeFor = %d, want 78", got)
	}
	if ssh.startCalls != 1 {
		t.Fatalf("timeout retried: calls=%d", ssh.startCalls)
	}
}

func TestVM101RunStartsRefused(t *testing.T) {
	srv := NewServer(newFakeProxmox(), newFakeSSH(), testConfig(t), NullAudit())
	for _, card := range []string{"c1", "c2"} {
		_, err := srv.StartRun(context.Background(), StartRunRequest{Budget: testBudget(), Host: "vm101", Harness: HarnessCodex, Repo: "example", BaseRef: "main", ObjectiveFile: "a.md", CardID: card, IdempotencyKey: card + ":attempt:1:start"})
		if !errors.Is(err, ErrUnsupportedRunContract) {
			t.Fatal(err)
		}
	}
}

func TestConfigFromEnvOnly(t *testing.T) {
	cfg, err := LoadConfig(map[string]string{
		"HOMELAB_OPS_MCP_PVE_BASE_URL":        "https://pve-node.example.invalid:8006",
		"HOMELAB_OPS_MCP_PVE_NODE":            "pve-node",
		"HOMELAB_OPS_MCP_SSH_HOSTS":           "<pve-ssh-alias>",
		"HOMELAB_OPS_MCP_MAX_WORKERS":         "8",
		"HOMELAB_OPS_MCP_RUN_RUNTIME_SECONDS": "60",
		"HOMELAB_OPS_MCP_RUN_FILE_SIZE_BYTES": "1048576",
		"HOMELAB_OPS_MCP_MAX_LARGE":           "2",
		"HOMELAB_OPS_MCP_VM101_MAX_RUNS":      "1",
		"HOMELAB_OPS_MCP_VM101_HOST":          "<pve-ssh-alias>",
		"HOMELAB_OPS_MCP_STATE_PATH":          "/tmp/operations.json",
		"HOMELAB_OPS_MCP_CLIENT_GENERATION":   "1",
		"HOMELAB_OPS_MCP_AUDIT_PATH":          "/tmp/audit.ndjson",
		"HOMELAB_OPS_MCP_SSH_BINARY":          "/usr/bin/ssh",
		"HOMELAB_OPS_MCP_PVE_TOKEN":           "inert-test-token",
	})
	if err != nil {
		t.Fatalf("LoadConfig = %v", err)
	}
	if cfg.MaxWorkersForTest() != 8 {
		t.Fatalf("MaxWorkers = %d, want 8", cfg.MaxWorkersForTest())
	}
}

func TestH3ExistingTagWithDifferentProfileConflicts(t *testing.T) {
	fake := newFakeProxmox()
	// The platform record (tag source of truth) already pins card-1 to large.
	fake.guests[3010] = ProxmoxGuest{VMID: 3010, Pool: PoolCodexWorkers, Tags: []string{TagWorker, "card-card-1"}, Status: WorkerStatusRunning, CardID: "card-1", IdempotencyKey: "card-1:attempt:1:create", Profile: ProfileLarge}
	srv := NewServer(fake, newFakeSSH(), testConfig(t), NullAudit())
	_, err := srv.CreateWorker(context.Background(), CreateWorkerRequest{Profile: ProfileStandard, CardID: "card-1", IdempotencyKey: "card-1:attempt:1:create"})
	if !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("CreateWorker(tag large, want standard) = %v, want ErrIdempotencyConflict", err)
	}
	if fake.createCalls != 0 {
		t.Fatalf("conflicting create reached API: calls=%d", fake.createCalls)
	}
}

func TestH3RepeatedKeyReturnsPersistedReceipt(t *testing.T) {
	fake := newFakeProxmox()
	srv := NewServer(fake, newFakeSSH(), testConfig(t), NullAudit())
	ctx := context.Background()
	first, err := srv.CreateWorker(ctx, CreateWorkerRequest{Profile: ProfileStandard, CardID: "card-1", IdempotencyKey: "card-1:attempt:1:create"})
	if err != nil {
		t.Fatalf("CreateWorker first = %v", err)
	}
	// The platform record advances, but a completed create is historical.
	fake.guests[first.VMID] = ProxmoxGuest{VMID: first.VMID, Pool: PoolCodexWorkers, Tags: []string{TagWorker, "card-card-1"}, Status: WorkerStatusStopped, CardID: "card-1", IdempotencyKey: "card-1:attempt:1:create", Profile: ProfileStandard}
	second, err := srv.CreateWorker(ctx, CreateWorkerRequest{Profile: ProfileStandard, CardID: "card-1", IdempotencyKey: "card-1:attempt:1:create"})
	if err != nil {
		t.Fatalf("CreateWorker repeat = %v", err)
	}
	if second != first {
		t.Fatalf("repeat = %+v, want original receipt %+v", second, first)
	}
	current, err := srv.GetWorker(ctx, first.VMID)
	if err != nil || current.Status != WorkerStatusStopped {
		t.Fatalf("current inventory = %+v, err %v", current, err)
	}
}

func TestH4UncertainCreateReconcileFindsTaggedInstance(t *testing.T) {
	fake := newFakeProxmox()
	fake.createErr = context.DeadlineExceeded
	srv := NewServer(fake, newFakeSSH(), testConfig(t), NullAudit())
	ctx := context.Background()
	_, err := srv.CreateWorker(ctx, CreateWorkerRequest{Profile: ProfileStandard, CardID: "card-7", IdempotencyKey: "card-7:attempt:1:create"})
	if !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatalf("uncertain CreateWorker = %v, want ErrOutcomeUncertain", err)
	}
	// A tagged clone is not usable until it is observed running.
	fake.createErr = nil
	fake.guests[3000] = ProxmoxGuest{VMID: 3000, Pool: PoolCodexWorkers, Tags: []string{TagWorker, "card-card-7"}, Status: WorkerStatusCreating, CardID: "card-7", IdempotencyKey: "card-7:attempt:1:create", Profile: ProfileStandard}
	if _, err := srv.ReconcileCreate(ctx, "card-7", 1); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatalf("creating worker settled: %v", err)
	}
	g := fake.guests[3000]
	g.Status = WorkerStatusRunning
	fake.guests[3000] = g
	settled, err := srv.ReconcileCreate(ctx, "card-7", 1)
	if err != nil {
		t.Fatalf("ReconcileCreate = %v", err)
	}
	if settled.VMID != 3000 {
		t.Fatalf("ReconcileCreate VMID = %d, want 3000", settled.VMID)
	}
	if fake.createCalls != 1 {
		t.Fatalf("reconcile repeated the mutation: createCalls=%d", fake.createCalls)
	}
}

func TestStartRunIdempotentRepeatReadsBack(t *testing.T) {
	fake := newFakeProxmox()
	ssh := newFakeSSH()
	srv := NewServer(fake, ssh, testConfig(t), NullAudit())
	ctx := context.Background()
	req := StartRunRequest{Budget: testBudget(), Host: "worker-1", Harness: HarnessCodex, Repo: "example", BaseRef: "main", ObjectiveFile: "obj.md", CardID: "c1", IdempotencyKey: "c1:attempt:1:start"}
	first, err := srv.StartRun(ctx, req)
	if err != nil {
		t.Fatalf("StartRun first = %v", err)
	}
	second, err := srv.StartRun(ctx, req)
	if err != nil {
		t.Fatalf("StartRun repeat = %v", err)
	}
	if first.RunID != second.RunID {
		t.Fatalf("repeat run ids differ: %q vs %q", first.RunID, second.RunID)
	}
	if ssh.startCalls != 1 {
		t.Fatalf("repeat start re-executed: calls=%d", ssh.startCalls)
	}
}

func TestFinishedMetadataDoesNotAuthorizeAnotherAttempt(t *testing.T) {
	fake := newFakeProxmox()
	ssh := newFakeSSH()
	srv := NewServer(fake, ssh, testConfig(t), NullAudit())
	ctx := context.Background()
	first, err := srv.StartRun(ctx, StartRunRequest{Budget: testBudget(), Host: "worker-1", Harness: HarnessCodex, Repo: "example", BaseRef: "main", ObjectiveFile: "a.md", CardID: "c1", IdempotencyKey: "c1:attempt:1:start"})
	if err != nil {
		t.Fatalf("first standard worker StartRun = %v", err)
	}
	ssh.runs[first.RunID] = RunRecord{RunID: first.RunID, Status: RunStatusDone, CardID: "c1", Host: "worker-1", Harness: HarnessCodex}
	if _, err := srv.CollectRun(ctx, first.RunID, "c1", "c1:attempt:1:collect"); err == nil {
		t.Fatal("metadata-only collection accepted")
	}
	if _, err := srv.StartRun(ctx, StartRunRequest{Budget: testBudget(), Host: "worker-1", Harness: HarnessCodex, Repo: "example", BaseRef: "main", ObjectiveFile: "b.md", CardID: "c2", IdempotencyKey: "c2:attempt:1:start"}); !errors.Is(err, ErrAttemptUnsettled) {
		t.Fatalf("second standard worker StartRun after metadata collect = %v, want unsettled", err)
	}
}

func TestBoundedRepliesNeverCarrySecrets(t *testing.T) {
	fake := newFakeProxmox()
	srv := NewServer(fake, newFakeSSH(), testConfig(t), NullAudit())
	srv.SetTokenForTest("secret-token-xyz-123")
	ctx := context.Background()
	view, err := srv.CreateWorker(ctx, CreateWorkerRequest{Profile: ProfileStandard, CardID: "card-1", IdempotencyKey: "card-1:attempt:1:create"})
	if err != nil {
		t.Fatalf("CreateWorker = %v", err)
	}
	encoded, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "secret-token-xyz-123") {
		t.Fatalf("token in worker reply: %s", encoded)
	}
}

func TestCallToolDispatchesGuardrailedTools(t *testing.T) {
	fake := newFakeProxmox()
	srv := NewServer(fake, newFakeSSH(), testConfig(t), NullAudit())
	ctx := context.Background()
	created, err := srv.CallTool(ctx, "create_worker", json.RawMessage(`{"profile":"standard","card_id":"card-1","idempotency_key":"card-1:attempt:1:create"}`))
	if err != nil {
		t.Fatalf("CallTool(create_worker) = %v", err)
	}
	encoded, err := json.Marshal(created)
	if err != nil {
		t.Fatal(err)
	}
	var view WorkerView
	if err := json.Unmarshal(encoded, &view); err != nil {
		t.Fatalf("decode create_worker reply: %v", err)
	}
	if view.VMID < DynamicVMIDMin || view.VMID > DynamicVMIDMax {
		t.Fatalf("create_worker VMID = %d, want %d-%d", view.VMID, DynamicVMIDMin, DynamicVMIDMax)
	}
	if _, err := srv.CallTool(ctx, "create_worker", json.RawMessage(`{"profile":"standard","card_id":"card-1"}`)); !errors.Is(err, ErrInvalidArguments) {
		t.Fatalf("CallTool(missing key) = %v, want ErrInvalidArguments", err)
	}
	if _, err := srv.CallTool(ctx, "no_such_tool", json.RawMessage(`{}`)); err == nil {
		t.Fatal("CallTool(unknown) = nil, want error")
	}
	// Rollback without confirmation is refused before any backend call.
	if _, err := srv.CallTool(ctx, "rollback_vm101", json.RawMessage(`{"card_id":"c1","idempotency_key":"c1:attempt:1:rollback","snapshot":"s1"}`)); !errors.Is(err, ErrInvalidArguments) {
		t.Fatalf("CallTool(rollback no confirm) = %v, want ErrInvalidArguments", err)
	}
	// Malformed arguments never dispatch.
	if _, err := srv.CallTool(ctx, "get_worker", json.RawMessage(`{"vmid":`)); !errors.Is(err, ErrInvalidArguments) {
		t.Fatalf("CallTool(malformed args) = %v, want ErrInvalidArguments", err)
	}
}
