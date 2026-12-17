package opsmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
)

func TestReviewUnknownCannotReplay(t *testing.T) {
	t.Parallel()
	f := newFakeProxmox()
	f.createErr = io.EOF
	s := NewServer(f, newFakeSSH(), testConfig(t), NullAudit())
	r := CreateWorkerRequest{Profile: ProfileStandard, CardID: "c1", IdempotencyKey: "c1:attempt:1:create"}
	for i := 0; i < 2; i++ {
		if _, err := s.CreateWorker(context.Background(), r); !errors.Is(err, ErrOutcomeUncertain) {
			t.Errorf("call %d must remain uncertain: %v", i, err)
		}
	}
	if f.createCalls != 1 {
		t.Fatalf("submitted %d times", f.createCalls)
	}
}
func TestReviewDestroyPinsParameters(t *testing.T) {
	t.Parallel()
	f := newFakeProxmox()

	s := NewServer(f, newFakeSSH(), testConfig(t), NullAudit())
	unitCustody(t, s)
	f.guests[3001] = ProxmoxGuest{VMID: 3001, Pool: PoolCodexWorkers, Tags: []string{TagWorker, "card-c1"}, CardID: "c1", IdempotencyKey: "c1:attempt:1:create", Profile: ProfileStandard, Status: WorkerStatusStopped}
	if err := s.DestroyWorker(context.Background(), DestroyWorkerParams{3000, "c1", "c1:attempt:1:destroy"}); err != nil {
		t.Fatal(err)
	}
	if err := s.DestroyWorker(context.Background(), DestroyWorkerParams{3001, "c1", "c1:attempt:1:destroy"}); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatal("different target accepted", err)
	}
}
func TestReviewRejectsWrongWorkerIdentity(t *testing.T) {
	t.Parallel()
	f := newFakeProxmox()
	f.guests[3000] = ProxmoxGuest{VMID: 101, Pool: PoolCodexWorkers, Tags: []string{TagWorker, "card-c1"}, CardID: "c1", IdempotencyKey: "c1:attempt:1:create", Profile: ProfileStandard, Status: "bogus"}
	s := NewServer(f, newFakeSSH(), testConfig(t), NullAudit())
	if _, err := s.ReconcileWorker(context.Background(), 3000, "c1"); err == nil {
		t.Fatal("invalid identity accepted")
	}
}
func TestReviewNonterminalCollectRetainsSlot(t *testing.T) {
	t.Parallel()
	f := newFakeSSH()
	s := NewServer(newFakeProxmox(), f, testConfig(t), NullAudit())
	r := StartRunRequest{WorkerID: 3000, Budget: testBudget(), Host: "worker-1", Harness: HarnessCodex, Repo: "example", BaseRef: "main", ObjectiveFile: "a.md", CardID: "c1", IdempotencyKey: "c1:attempt:1:start"}
	prepareBoundStart(t, s, r)
	second := attemptRequest("c2", 1, "worker-2")
	second.WorkerID = 3001
	prepareBoundStart(t, s, second)

	first, err := s.StartRun(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	// This fake incorrectly returns done from collect even while status is running.
	_, _ = s.CollectRun(context.Background(), first.RunID, "c1", "c1:attempt:1:collect")
	r.CardID = "c2"
	r.Host = "worker-2"
	r.WorkerID = 3001
	r.IdempotencyKey = "c2:attempt:1:start"
	if _, err = s.StartRun(context.Background(), r); !errors.Is(err, ErrAttemptUnsettled) {
		t.Fatal("unproven terminal state released slot", err)
	}
}

func TestReviewRequiredLimitsAndHostAllowlist(t *testing.T) {
	t.Parallel()
	_, err := LoadConfig(map[string]string{"HOMELAB_OPS_MCP_PVE_BASE_URL": "https://example.invalid", "HOMELAB_OPS_MCP_PVE_NODE": "pve-node", "HOMELAB_OPS_MCP_SSH_HOSTS": "<pve-ssh-alias>"})
	if err == nil {
		t.Error("missing limits accepted")
	}
	s := NewServer(newFakeProxmox(), newFakeSSH(), testConfig(t), NullAudit())
	_, err = s.StartRun(context.Background(), StartRunRequest{Budget: testBudget(), Host: "outside", Harness: HarnessCodex, Repo: "example", BaseRef: "main", ObjectiveFile: "a.md", CardID: "c1", IdempotencyKey: "c1:attempt:1:start"})
	if err == nil {
		t.Fatal("outside host accepted")
	}
}
func TestReviewRejectedCallAuditedAndStrictJSON(t *testing.T) {
	t.Parallel()
	var b bytes.Buffer
	s := NewServer(newFakeProxmox(), newFakeSSH(), testConfig(t), NewAuditLogger(&b))
	_, _ = s.CallTool(context.Background(), "create_worker", json.RawMessage(`{}`))
	if strings.Count(b.String(), "\n") != 1 {
		t.Error("rejected call not audited")
	}
	if _, err := s.CallTool(context.Background(), "list_workers", json.RawMessage(`{}garbage`)); err == nil {
		t.Error("trailing garbage accepted")
	}
}
func TestReviewBackendErrorNeverLeaksToken(t *testing.T) {
	t.Parallel()
	f := newFakeProxmox()
	f.listErr = errors.New("inert-test-token")
	var b bytes.Buffer
	s := NewServer(f, newFakeSSH(), testConfig(t), NewAuditLogger(&b))
	s.SetTokenForTest("inert-test-token")
	_, err := s.CallTool(context.Background(), "list_workers", json.RawMessage(`{}`))
	if err == nil || strings.Contains(err.Error()+b.String(), "inert-test-token") {
		t.Fatal("backend token reached output")
	}
}
func TestReviewReconcileWithoutReturnedVMID(t *testing.T) {
	t.Parallel()
	f := newFakeProxmox()
	f.createErr = io.EOF
	s := NewServer(f, newFakeSSH(), testConfig(t), NullAudit())
	_, _ = s.CreateWorker(context.Background(), CreateWorkerRequest{Profile: ProfileStandard, CardID: "c1", IdempotencyKey: "c1:attempt:1:create"})
	f.guests[3000] = ProxmoxGuest{VMID: 3000, Pool: PoolCodexWorkers, Tags: []string{TagWorker, "card-c1"}, CardID: "c1", IdempotencyKey: "c1:attempt:1:create", Profile: ProfileStandard, Status: WorkerStatusRunning}
	if _, err := s.CallTool(context.Background(), "reconcile_worker", json.RawMessage(`{"card_id":"c1","idempotency_key":"c1:attempt:1:create"}`)); err != nil {
		t.Fatal(err)
	}
}
func TestReviewConcurrentCreateOnce(t *testing.T) {
	t.Parallel()
	f := newFakeProxmox()
	s := NewServer(f, newFakeSSH(), testConfig(t), NullAudit())
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = s.CreateWorker(context.Background(), CreateWorkerRequest{Profile: ProfileStandard, CardID: "c1", IdempotencyKey: "c1:attempt:1:create"})
		}()
	}
	wg.Wait()
	if f.createCalls != 1 {
		t.Fatal("duplicate submission", f.createCalls)
	}
}

func TestReviewCollectIsReadOnly(t *testing.T) {
	t.Parallel()
	for _, tool := range ToolTable() {
		if tool.Name == "collect_run" && !tool.Annotations.ReadOnlyHint {
			t.Fatal("collection metadata must be read-only until P3 exposes keyed export receipts")
		}
	}
}

func TestReviewRestartFencesUnknownStart(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)

	ssh := newFakeSSH()
	ssh.startErr = io.EOF
	req := StartRunRequest{WorkerID: 3000, Budget: testBudget(), Host: "worker-1", Harness: HarnessCodex, Repo: "example", BaseRef: "main", ObjectiveFile: "a.md", CardID: "c1", IdempotencyKey: "c1:attempt:1:start"}
	p := newFakeProxmox()
	s := NewServer(p, ssh, cfg, NullAudit())
	prepareBoundStart(t, s, req)
	second := attemptRequest("c2", 1, "worker-2")
	second.WorkerID = 3001
	prepareBoundStart(t, s, second)
	_, err := s.StartRun(context.Background(), req)
	if !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal(err)
	}
	s = NewServer(p, ssh, cfg, NullAudit())
	_, err = s.StartRun(context.Background(), req)
	if !errors.Is(err, ErrOutcomeUncertain) || ssh.startCalls != 1 {
		t.Fatal("unknown start replayed", err)
	}
	requireBoundStartRefusal(t, s, second, ErrOutcomeUncertain)
	ssh.startErr = nil
	ssh.runs[runIdentity(req)] = RunRecord{RunID: runIdentity(req), CardID: "c1", Host: req.Host, Harness: req.Harness, Status: RunStatusRunning}
	if _, err = s.CallTool(context.Background(), "reconcile_run", json.RawMessage(`{"card_id":"c1","idempotency_key":"c1:attempt:1:start"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err = s.StartRun(context.Background(), req); err != nil || ssh.startCalls != 1 {
		t.Fatal("reconciliation resubmitted", err)
	}
}

func TestReviewConcurrentLimitsAcrossServers(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.Limits.MaxWorkers = 1
	f := newFakeProxmox()
	servers := []*Server{NewServer(f, newFakeSSH(), cfg, NullAudit()), NewServer(f, newFakeSSH(), cfg, NullAudit())}
	var wg sync.WaitGroup
	for i, s := range servers {
		wg.Add(1)
		go func(i int, s *Server) {
			defer wg.Done()
			card := []string{"c1", "c2"}[i]
			_, _ = s.CreateWorker(context.Background(), CreateWorkerRequest{Profile: ProfileStandard, CardID: card, IdempotencyKey: card + ":attempt:1:create"})
		}(i, s)
	}
	wg.Wait()
	if f.createCalls != 1 {
		t.Fatalf("worker limit bypassed: %d", f.createCalls)
	}
}
func TestReviewWrongAndUnknownRunIdentity(t *testing.T) {
	t.Parallel()
	for _, status := range []RunStatus{RunStatusRunning, RunStatusUnknown, RunStatus("bogus")} {
		req := StartRunRequest{WorkerID: 3000, Budget: testBudget(), Host: "worker-1", Harness: HarnessCodex, Repo: "example", BaseRef: "main", ObjectiveFile: "a.md", CardID: "c1", IdempotencyKey: "c1:attempt:1:start"}
		rec := RunRecord{RunID: "wrong", CardID: req.CardID, Host: req.Host, Harness: req.Harness, Status: status}
		if validateRun(rec, "", &req) == nil {
			t.Fatal("wrong platform run accepted")
		}
	}
}

// uncertainMutations proves that reconciliation observes each mutation kind
// without invoking it a second time, including receipt-backed VM101 operations.
type uncertainMutations struct {
	*fakeProxmox
	ready bool
	keys  []string
	calls int
}

func (f *uncertainMutations) SnapshotVM101(ctx context.Context, label, key string) (string, error) {
	f.calls++
	f.keys = append(f.keys, key)
	return "snapshot", io.EOF
}
func (f *uncertainMutations) RollbackVM101(ctx context.Context, label, confirmation, key string) (string, error) {
	f.calls++
	f.keys = append(f.keys, key)
	return "rollback", io.EOF
}
func (f *uncertainMutations) ObserveVM101(ctx context.Context, receipt, kind string) (bool, error) {
	return f.ready, nil
}
func TestReviewVM101MutationReconcileAndPin(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"snapshot", "rollback"} {
		t.Run(kind, func(t *testing.T) {
			f := &uncertainMutations{fakeProxmox: newFakeProxmox()}
			cfg := testConfig(t)
			s := NewServer(f, newFakeSSH(), cfg, NullAudit())
			call := func(label string) error {
				if kind == "snapshot" {
					return s.SnapshotVM101(context.Background(), "c1", "c1:attempt:1:snapshot", label)
				}
				return s.RollbackVM101(context.Background(), RollbackParams{CardID: "c1", IdempotencyKey: "c1:attempt:1:rollback", Snapshot: label, Confirm: true, Confirmation: "rollback-vm101:c1"})
			}
			for i := 0; i < 2; i++ {
				if err := call("ops-one"); !errors.Is(err, ErrOutcomeUncertain) {
					t.Fatal(err)
				}
			}
			if err := call("ops-other"); !errors.Is(err, ErrIdempotencyConflict) {
				t.Fatal("changed parameters accepted", err)
			}
			if f.calls != 1 || len(f.keys) != 1 || f.keys[0] != "c1:attempt:1:"+kind {
				t.Fatal("operation identity not forwarded")
			}
			f.ready = true
			s = NewServer(f, newFakeSSH(), cfg, NullAudit())
			args, _ := json.Marshal(map[string]string{"card_id": "c1", "idempotency_key": "c1:attempt:1:" + kind})
			if _, err := s.CallTool(context.Background(), "reconcile_worker", args); err != nil {
				t.Fatal(err)
			}
			if f.calls != 1 {
				t.Fatal("reconcile repeated mutation")
			}
		})
	}
}
func TestReviewDestroyReconcileNoResubmission(t *testing.T) {
	t.Parallel()
	f := newFakeProxmox()
	f.destroyErr = io.EOF
	cfg := testConfig(t)
	s := NewServer(f, newFakeSSH(), cfg, NullAudit())
	custody := unitCustody(t, s)
	r := DestroyWorkerParams{3000, "c1", "c1:attempt:1:destroy"}
	for i := 0; i < 2; i++ {
		if err := s.DestroyWorker(context.Background(), r); !errors.Is(err, ErrOutcomeUncertain) {
			t.Fatal(err)
		}
	}
	delete(f.guests, 3000)
	s = NewServer(f, custody, cfg, NullAudit())
	if _, err := s.CallTool(context.Background(), "reconcile_worker", json.RawMessage(`{"card_id":"c1","idempotency_key":"c1:attempt:1:destroy"}`)); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal(err)
	}
	if len(f.destroyCalls) != 1 {
		t.Fatal("delete replayed")
	}
}

type uncertainCancel struct {
	*fakeSSH
	calls int
}

func (f *uncertainCancel) CancelRun(context.Context, string, string) error { f.calls++; return io.EOF }
func TestReviewCancelTerminalReadbackStillRequiresCustody(t *testing.T) {
	t.Parallel()
	f := &uncertainCancel{fakeSSH: newFakeSSH()}
	cfg := testConfig(t)
	s := NewServer(newFakeProxmox(), f, cfg, NullAudit())
	req := StartRunRequest{WorkerID: 3000, Budget: testBudget(), Host: "worker-1", Harness: HarnessCodex, Repo: "example", BaseRef: "main", ObjectiveFile: "a.md", CardID: "c1", IdempotencyKey: "c1:attempt:1:start"}
	prepareBoundStart(t, s, req)
	second := attemptRequest("c2", 1, "worker-2")
	second.WorkerID = 3001
	prepareBoundStart(t, s, second)

	first, err := s.StartRun(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err = s.CancelRun(context.Background(), first.RunID, "c1", "c1:attempt:1:cancel"); !errors.Is(err, ErrOutcomeUncertain) {
			t.Fatal(err)
		}
	}
	args := json.RawMessage(`{"card_id":"c1","idempotency_key":"c1:attempt:1:cancel"}`)
	if _, err = s.CallTool(context.Background(), "reconcile_run", args); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal("running cancel settled", err)
	}
	req.CardID = "c2"
	req.Host = "worker-2"
	req.WorkerID = 3001
	req.IdempotencyKey = "c2:attempt:1:start"
	if _, err = s.StartRun(context.Background(), req); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal("slot released early", err)
	}
	rec := f.runs[first.RunID]
	rec.Status = RunStatusCanceled
	f.runs[first.RunID] = rec
	if _, err = s.CallTool(context.Background(), "reconcile_run", args); err != nil {
		t.Fatal(err)
	}
	if _, err = s.StartRun(context.Background(), req); !errors.Is(err, ErrAttemptUnsettled) {
		t.Fatal("terminal cancel substituted for custody", err)
	}
	if f.calls != 1 {
		t.Fatal("cancel replayed")
	}
}

func TestReviewGuestOperationKeyIsProven(t *testing.T) {
	t.Parallel()
	g := ProxmoxGuest{VMID: 3000, Pool: PoolCodexWorkers, Tags: []string{TagWorker, "card-c1"}, CardID: "c1", Profile: ProfileStandard, Status: WorkerStatusRunning, IdempotencyKey: "c1:other"}
	if validateGuest(g, 3000, "c1", ProfileStandard) == nil {
		t.Fatal("unproven platform operation key accepted")
	}
}

func TestReviewCollectCannotReleaseChangedHost(t *testing.T) {
	t.Parallel()
	f := newFakeSSH()
	s := NewServer(newFakeProxmox(), f, testConfig(t), NullAudit())
	req := StartRunRequest{WorkerID: 3000, Budget: testBudget(), Host: "worker-1", Harness: HarnessCodex, Repo: "example", BaseRef: "main", ObjectiveFile: "a.md", CardID: "c1", IdempotencyKey: "c1:attempt:1:start"}
	prepareBoundStart(t, s, req)
	r, err := s.StartRun(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	r.Status = RunStatusDone
	r.Host = "vm101"
	f.runs[r.RunID] = r
	if _, err = s.CollectRun(context.Background(), r.RunID, "c1", "c1:attempt:1:collect"); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal("changed platform host released exclusion", err)
	}
}
