package opsmcp

import (
	"context"
	"errors"
	"github.com/WilliamLi0623/agent-homelab/internal/runcontract"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// Fake PVE API for guardrail tests. Source only, fakes only.
type fakeProxmox struct {
	guests       map[int]ProxmoxGuest
	listErr      error
	getErr       map[int]error
	createCalls  int
	createErr    error
	destroyCalls []int
	destroyErr   error
	onMutate     func()
}

func newFakeProxmox() *fakeProxmox {
	return &fakeProxmox{guests: make(map[int]ProxmoxGuest), getErr: make(map[int]error)}
}

func (f *fakeProxmox) ListWorkers(_ context.Context) ([]ProxmoxGuest, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	out := make([]ProxmoxGuest, 0, len(f.guests))
	for _, g := range f.guests {
		out = append(out, g)
	}
	return out, nil
}

func (f *fakeProxmox) GetGuest(_ context.Context, vmid int) (ProxmoxGuest, error) {
	if err, ok := f.getErr[vmid]; ok && err != nil {
		return ProxmoxGuest{}, err
	}
	g, ok := f.guests[vmid]
	if !ok {
		return ProxmoxGuest{}, ErrNotFound
	}
	return g, nil
}

func (f *fakeProxmox) FindByCard(_ context.Context, cardID string) (ProxmoxGuest, bool, error) {
	for _, g := range f.guests {
		for _, tag := range g.Tags {
			if tag == "card-"+cardID {
				return g, true, nil
			}
		}
	}
	return ProxmoxGuest{}, false, nil
}

func (f *fakeProxmox) CreateGuest(_ context.Context, req CreateWorkerRequest, vmid int) (ProxmoxGuest, error) {
	f.createCalls++
	if f.onMutate != nil {
		f.onMutate()
	}
	if f.createErr != nil {
		return ProxmoxGuest{}, f.createErr
	}
	g := ProxmoxGuest{VMID: vmid, Pool: PoolCodexWorkers, Tags: []string{TagWorker, "card-" + req.CardID}, Status: WorkerStatusRunning, CardID: req.CardID, IdempotencyKey: req.IdempotencyKey, Profile: req.Profile}
	f.guests[vmid] = g
	return g, nil
}

func (f *fakeProxmox) DestroyGuest(ctx context.Context, vmid int, key string) error {
	f.destroyCalls = append(f.destroyCalls, vmid)
	if f.onMutate != nil {
		f.onMutate()
	}
	if f.destroyErr != nil {
		return f.destroyErr
	}
	if save, ok := ctx.Value(destroyReceiptContext{}).(func(string) error); ok {
		if err := save("destroy-" + strconv.Itoa(vmid)); err != nil {
			return err
		}
	}
	delete(f.guests, vmid)
	return nil
}

func (f *fakeProxmox) SnapshotVM101(_ context.Context, _, _ string) (string, error) {
	return "snapshot-receipt", nil
}

func (f *fakeProxmox) RollbackVM101(_ context.Context, _, _, _ string) (string, error) {
	return "rollback-receipt", nil
}
func (f *fakeProxmox) ObserveVM101(context.Context, string, string) (bool, error) { return true, nil }

type fakeSSH struct {
	runs        map[string]RunRecord
	startCalls  int
	startErr    error
	cancelCalls []string
}

func newFakeSSH() *fakeSSH { return &fakeSSH{runs: make(map[string]RunRecord)} }

func (f *fakeSSH) StartRun(_ context.Context, req StartRunRequest) (RunRecord, error) {
	f.startCalls++
	if f.startErr != nil {
		return RunRecord{}, f.startErr
	}
	rec := RunRecord{ResultCommit: req.BaseRef, RunID: runIdentity(req), Status: RunStatusRunning, CardID: req.CardID, Host: req.Host, Harness: req.Harness}
	f.runs[rec.RunID] = rec
	return rec, nil
}

func (f *fakeSSH) GetRun(_ context.Context, runID string) (RunRecord, error) {
	rec, ok := f.runs[runID]
	if !ok {
		return RunRecord{}, ErrNotFound
	}
	return rec, nil
}

func (f *fakeSSH) TailRun(_ context.Context, runID string, _ int) ([]string, error) {
	if _, ok := f.runs[runID]; !ok {
		return nil, ErrNotFound
	}
	return []string{"line1"}, nil
}

func (f *fakeSSH) CancelRun(_ context.Context, runID, key string) error {
	f.cancelCalls = append(f.cancelCalls, runID)
	rec, ok := f.runs[runID]
	if !ok {
		return ErrNotFound
	}
	rec.Status = RunStatusCanceled
	f.runs[runID] = rec
	return nil
}

func (f *fakeSSH) ObserveCancellation(_ context.Context, req StartRunRequest) (CancellationObservation, error) {
	rec, ok := f.runs[runIdentity(req)]
	if !ok || rec.Status != RunStatusCanceled {
		return CancellationObservation{}, ErrOutcomeUncertain
	}
	native := nativeRequest(req)
	return CancellationObservation{RunID: rec.RunID, RequestHash: native.Hash(), Receipt: native.CancellationReceipt(), Quiescent: true}, nil
}

func (f *fakeSSH) CollectRun(_ context.Context, runID, key string) (CollectResult, error) {
	if _, ok := f.runs[runID]; !ok {
		return CollectResult{}, ErrNotFound
	}
	return CollectResult{RunID: runID, Status: RunStatusDone}, nil
}

func testBudget() runcontract.Budget {
	return runcontract.Budget{RuntimeSeconds: 60, FileSizeBytes: 1048576}
}

func testConfig(t *testing.T) Config {
	t.Helper()
	cfg := Config{RunBudget: testBudget(),
		WorkerHosts:       map[int]WorkerHost{3000: x2Host("worker-1"), 3001: x2Host("worker-2"), 3002: x2Host("worker-3")},
		StatePath:         filepath.Join(t.TempDir(), "operations.json"),
		ClientGeneration:  1,
		VM101Host:         "vm101",
		PVEBaseURL:        "https://pve-node.example.invalid:8006",
		PVENode:           "pve-node",
		Pool:              PoolCodexWorkers,
		Limits:            Limits{MaxWorkers: 10, MaxLarge: 2, VM101MaxRuns: 1},
		SSHHosts:          []string{"<pve-ssh-alias>", "vm101", "worker-1", "worker-2", "worker-3"},
		AllowedHarnesses:  []string{"codex", "claude-code", "opencode"},
		TokenEnvVar:       "HOMELAB_OPS_MCP_PVE_TOKEN",
		AuditPath:         "",
		TemplateVMIDLarge: 3901,
		TemplateVMIDStd:   3900,
	}
	if err := os.Chmod(filepath.Dir(cfg.StatePath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := InitializeJournal(cfg.StatePath); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestH2RefusesProtectedVMIDsBeforeAPICall(t *testing.T) {
	t.Parallel()
	fake := newFakeProxmox()
	// Seed a protected guest that must never be touched even if present in fake.
	fake.guests[101] = ProxmoxGuest{VMID: 101, Pool: PoolCodexWorkers, Tags: []string{TagWorker, "card-c1"}, Status: WorkerStatusRunning}
	srv := NewServer(fake, newFakeSSH(), testConfig(t), NullAudit())
	for _, vmid := range []int{101, 210, 3900, 3901, 3902, 3990, 4000, 4999, 2999, 3900} {
		_, err := srv.GetWorker(context.Background(), vmid)
		if !errors.Is(err, ErrVMIDRefused) {
			t.Fatalf("GetWorker(%d) = %v, want ErrVMIDRefused", vmid, err)
		}
		err = srv.DestroyWorker(context.Background(), DestroyWorkerParams{VMID: vmid, CardID: "c1", IdempotencyKey: "c1:attempt:1:destroy"})
		if !errors.Is(err, ErrVMIDRefused) {
			t.Fatalf("DestroyWorker(%d) = %v, want ErrVMIDRefused", vmid, err)
		}
		_, err = srv.ReconcileWorker(context.Background(), vmid, "c1")
		if !errors.Is(err, ErrVMIDRefused) {
			t.Fatalf("ReconcileWorker(%d) = %v, want ErrVMIDRefused", vmid, err)
		}
	}
	if len(fake.destroyCalls) != 0 {
		t.Fatalf("protected VMIDs reached fake API: %v", fake.destroyCalls)
	}
}

func TestH2UntaggedInstanceCannotBeDeleted(t *testing.T) {
	t.Parallel()
	fake := newFakeProxmox()
	fake.guests[3010] = ProxmoxGuest{VMID: 3010, Pool: PoolCodexWorkers, Tags: []string{"something-else"}, Status: WorkerStatusRunning, CardID: "c1"}
	srv := NewServer(fake, newFakeSSH(), testConfig(t), NullAudit())
	err := srv.DestroyWorker(context.Background(), DestroyWorkerParams{VMID: 3010, CardID: "c1", IdempotencyKey: "c1:attempt:1:destroy"})
	if !errors.Is(err, ErrTagMismatch) {
		t.Fatalf("DestroyWorker(untagged) = %v, want ErrTagMismatch", err)
	}
	if len(fake.destroyCalls) != 0 {
		t.Fatalf("untagged destroy reached API: %v", fake.destroyCalls)
	}

	// Wrong pool.
	fake.guests[3011] = ProxmoxGuest{VMID: 3011, Pool: "other-pool", Tags: []string{TagWorker, "card-c1"}, Status: WorkerStatusRunning, CardID: "c1"}
	err = srv.DestroyWorker(context.Background(), DestroyWorkerParams{VMID: 3011, CardID: "c1", IdempotencyKey: "c1:attempt:1:destroy"})
	if !errors.Is(err, ErrPoolMismatch) {
		t.Fatalf("DestroyWorker(wrong pool) = %v, want ErrPoolMismatch", err)
	}

	// Missing card tag.
	fake.guests[3012] = ProxmoxGuest{VMID: 3012, Pool: PoolCodexWorkers, Tags: []string{TagWorker, "card-other"}, Status: WorkerStatusRunning, CardID: "other"}
	err = srv.DestroyWorker(context.Background(), DestroyWorkerParams{VMID: 3012, CardID: "c1", IdempotencyKey: "c1:attempt:1:destroy"})
	if !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatalf("DestroyWorker(wrong card tag) = %v, want ErrOutcomeUncertain", err)
	}
	if len(fake.destroyCalls) != 0 {
		t.Fatalf("guarded destroy reached API: %v", fake.destroyCalls)
	}
}

func TestH3SameKeySameParamsReturnsSameResult(t *testing.T) {
	t.Parallel()
	fake := newFakeProxmox()
	srv := NewServer(fake, newFakeSSH(), testConfig(t), NullAudit())
	ctx := context.Background()
	first, err := srv.CreateWorker(ctx, CreateWorkerRequest{Profile: ProfileStandard, CardID: "card-1", IdempotencyKey: "card-1:attempt:1:create"})
	if err != nil {
		t.Fatalf("CreateWorker first = %v", err)
	}
	second, err := srv.CreateWorker(ctx, CreateWorkerRequest{Profile: ProfileStandard, CardID: "card-1", IdempotencyKey: "card-1:attempt:1:create"})
	if err != nil {
		t.Fatalf("CreateWorker second = %v", err)
	}
	if first.VMID != second.VMID {
		t.Fatalf("same key same params gave different VMIDs: %d vs %d", first.VMID, second.VMID)
	}
	if fake.createCalls != 1 {
		t.Fatalf("same key same params created twice: calls=%d", fake.createCalls)
	}
}

func TestH3SameKeyDifferentParamsConflicts(t *testing.T) {
	t.Parallel()
	fake := newFakeProxmox()
	srv := NewServer(fake, newFakeSSH(), testConfig(t), NullAudit())
	ctx := context.Background()
	_, err := srv.CreateWorker(ctx, CreateWorkerRequest{Profile: ProfileStandard, CardID: "card-1", IdempotencyKey: "card-1:attempt:1:create"})
	if err != nil {
		t.Fatalf("CreateWorker first = %v", err)
	}
	_, err = srv.CreateWorker(ctx, CreateWorkerRequest{Profile: ProfileLarge, CardID: "card-1", IdempotencyKey: "card-1:attempt:1:create"})
	if !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("CreateWorker same key different params = %v, want ErrIdempotencyConflict", err)
	}
}

func TestH3IdempotencyKeyMustMatchCardStep(t *testing.T) {
	t.Parallel()
	fake := newFakeProxmox()
	srv := NewServer(fake, newFakeSSH(), testConfig(t), NullAudit())
	_, err := srv.CreateWorker(context.Background(), CreateWorkerRequest{Profile: ProfileStandard, CardID: "card-1", IdempotencyKey: "wrong:format"})
	if !errors.Is(err, ErrInvalidArguments) {
		t.Fatalf("bad key format = %v, want ErrInvalidArguments", err)
	}
	_, err = srv.CreateWorker(context.Background(), CreateWorkerRequest{Profile: ProfileStandard, CardID: "card-1", IdempotencyKey: "other:attempt:1:create"})
	if !errors.Is(err, ErrInvalidArguments) {
		t.Fatalf("key card mismatch = %v, want ErrInvalidArguments", err)
	}
}

func TestH4TimeoutGivesUncertainExit78NoRetry(t *testing.T) {
	t.Parallel()
	fake := newFakeProxmox()
	fake.createErr = context.DeadlineExceeded
	srv := NewServer(fake, newFakeSSH(), testConfig(t), NullAudit())
	_, err := srv.CreateWorker(context.Background(), CreateWorkerRequest{Profile: ProfileStandard, CardID: "card-9", IdempotencyKey: "card-9:attempt:1:create"})
	if !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatalf("timeout CreateWorker = %v, want ErrOutcomeUncertain", err)
	}
	if got := ExitCodeFor(err); got != ExitOutcomeUncertain {
		t.Fatalf("ExitCodeFor(timeout) = %d, want 78", got)
	}
	if ExitOutcomeUncertain != 78 {
		t.Fatalf("ExitOutcomeUncertain = %d, want 78", ExitOutcomeUncertain)
	}
	if fake.createCalls != 1 {
		t.Fatalf("timeout retried: calls=%d, want 1", fake.createCalls)
	}
}

func TestH7LimitsEnforcedFromConfig(t *testing.T) {
	t.Parallel()
	fake := newFakeProxmox()
	cfg := testConfig(t)
	cfg.Limits = Limits{MaxWorkers: 1, MaxLarge: 0, VM101MaxRuns: 1}
	srv2 := NewServer(fake, newFakeSSH(), cfg, NullAudit())
	ctx := context.Background()
	_, err := srv2.CreateWorker(ctx, CreateWorkerRequest{Profile: ProfileStandard, CardID: "a", IdempotencyKey: "a:attempt:1:create"})
	if err != nil {
		t.Fatalf("first CreateWorker = %v", err)
	}
	_, err = srv2.CreateWorker(ctx, CreateWorkerRequest{Profile: ProfileStandard, CardID: "b", IdempotencyKey: "b:attempt:1:create"})
	if !errors.Is(err, ErrLimitExceeded) {
		t.Fatalf("second CreateWorker = %v, want ErrLimitExceeded", err)
	}
	_, err = srv2.CreateWorker(ctx, CreateWorkerRequest{Profile: ProfileLarge, CardID: "c", IdempotencyKey: "c:attempt:1:create"})
	if !errors.Is(err, ErrLimitExceeded) {
		t.Fatalf("large CreateWorker with MaxLarge=0 = %v, want ErrLimitExceeded", err)
	}
}

func (f *fakeSSH) FindRun(ctx context.Context, req StartRunRequest) (RunRecord, error) {
	for _, r := range f.runs {
		if r.CardID == req.CardID {
			return r, nil
		}
	}
	return RunRecord{}, ErrNotFound
}

func (f *fakeProxmox) ObserveDestroy(_ context.Context, id int, receipt string) (bool, error) {
	return receipt == "destroy-"+strconv.Itoa(id), nil
}
