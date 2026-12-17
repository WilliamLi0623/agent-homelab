package opsmcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/WilliamLi0623/agent-homelab/internal/resultcustody"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
)

// Custody is synthetic and independently keyed by the exact immutable run ID.
// No production custody backend exists yet.
type attemptSSH struct {
	*fakeSSH
	custody    map[string]bool
	custodyErr error
	lost       bool
	reply      *RunRecord
	reads      []string
	receipt    *CustodyReceipt
	onReceipt  func()
}

func (f *attemptSSH) Settled(_ context.Context, req StartRunRequest, rec RunRecord) (bool, error) {
	return f.custody[runIdentity(req)] && rec.RunID == runIdentity(req), f.custodyErr
}
func (f *attemptSSH) CustodyReceipt(_ context.Context, req StartRunRequest, rec RunRecord) (CustodyReceipt, error) {
	if f.onReceipt != nil {
		f.onReceipt()
	}
	if f.receipt != nil {
		return *f.receipt, nil
	}
	if !f.custody[runIdentity(req)] || rec.RunID != runIdentity(req) {
		return CustodyReceipt{}, ErrNotFound
	}
	return syntheticCustody(req, rec), f.custodyErr
}
func (f *attemptSSH) StartRun(ctx context.Context, req StartRunRequest) (RunRecord, error) {
	rec, err := f.fakeSSH.StartRun(ctx, req)
	if f.lost {
		return RunRecord{}, io.EOF
	}
	return rec, err
}
func (f *attemptSSH) GetRun(ctx context.Context, id string) (RunRecord, error) {
	f.reads = append(f.reads, id)
	if f.reply != nil {
		return *f.reply, nil
	}
	return f.fakeSSH.GetRun(ctx, id)
}

// B1: real worker deletion removes the SSH endpoint, but custody survives.
func TestAttemptSettledDestroyedWorkerCanAdvance(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, f, p, cfg := attemptFixture(t)
	worker, err := s.CreateWorker(ctx, CreateWorkerRequest{Profile: ProfileStandard, CardID: "c1", IdempotencyKey: "c1:attempt:1:create"})
	if err != nil {
		t.Fatal(err)
	}
	first := attemptRequest("c1", 1, "worker-1")
	old := attemptStart(t, s, first)
	startReply := old
	old.Status = RunStatusDone
	f.runs[old.RunID], f.custody[old.RunID] = old, true
	if _, err := s.CollectRun(ctx, old.RunID, "c1", "c1:attempt:1:collect"); err != nil {
		t.Fatal(err)
	}
	if !persistedSettlement(recoveryJournal(t, cfg.StatePath).Operations[first.IdempotencyKey]) {
		t.Fatal("collection did not persist settlement")
	}
	if err := s.DestroyWorker(ctx, DestroyWorkerParams{worker.VMID, "c1", "c1:attempt:1:destroy"}); err != nil {
		t.Fatal(err)
	}
	delete(f.runs, old.RunID)
	f.reads = nil
	cfg.WorkerHosts[3000] = x2Host("worker-2")
	s = NewServer(p, f, cfg, NullAudit())
	if _, err := s.CreateWorker(ctx, CreateWorkerRequest{Profile: ProfileStandard, CardID: "c1", IdempotencyKey: "c1:attempt:2:create"}); err != nil {
		t.Fatalf("settled attempt blocked after worker deletion: %v", err)
	}
	next := attemptRequest("c1", 2, "worker-2")
	next.Harness = HarnessOpencode
	rec := attemptStart(t, NewServer(p, f, cfg, NullAudit()), next)
	if rec.RunID == old.RunID || rec.RunID != runIdentity(next) || f.startCalls != 2 {
		t.Fatal("new attempt identity or submission count is wrong")
	}
	for _, id := range f.reads {
		if id == old.RunID {
			t.Fatal("admission contacted the destroyed worker")
		}
	}
	// The immutable start response is separate from terminal/custody evidence.
	if got := attemptStart(t, s, first); got != startReply {
		t.Fatal("late start lost its original completion receipt")
	}
	if _, err := s.reconcile(ctx, "c1", first.IdempotencyKey); err != nil {
		t.Fatal(err)
	}
}

func TestAttemptSettlementPersistedBeforeLostDestroy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, f, base, cfg := attemptFixture(t)
	p := &recoveryPlatform{fakeProxmox: base, lost: "destroy"}
	s := NewServer(p, f, cfg, NullAudit())
	worker, err := s.CreateWorker(ctx, CreateWorkerRequest{Profile: ProfileStandard, CardID: "c1", IdempotencyKey: "c1:attempt:1:create"})
	if err != nil {
		t.Fatal(err)
	}
	first := attemptRequest("c1", 1, "worker-1")
	rec := attemptStart(t, s, first)
	rec.Status = RunStatusFailed
	f.runs[rec.RunID], f.custody[rec.RunID] = rec, true
	p.onMutate = func() {
		o := recoveryJournal(t, cfg.StatePath).Operations[first.IdempotencyKey]
		if !persistedSettlement(o) || *o.Terminal != rec || *o.Custody != syntheticCustody(first, rec) {
			t.Fatal("destroy submitted before terminal and custody receipt were saved")
		}
		delete(f.runs, rec.RunID)
	}
	if err := s.DestroyWorker(ctx, DestroyWorkerParams{worker.VMID, "c1", "c1:attempt:1:destroy"}); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal(err)
	}
	p.onMutate = nil
	s = NewServer(p, f, cfg, NullAudit())
	next := CreateWorkerRequest{Profile: ProfileStandard, CardID: "c1", IdempotencyKey: "c1:attempt:2:create"}
	if _, err := s.CreateWorker(ctx, next); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal("settlement bypassed UNKNOWN destroy", err)
	}
	if _, err := s.reconcile(ctx, "c1", "c1:attempt:1:destroy"); err != nil {
		t.Fatal(err)
	}
	cfg.WorkerHosts[3000] = x2Host("worker-2")
	if _, err := NewServer(p, f, cfg, NullAudit()).CreateWorker(ctx, next); err != nil {
		t.Fatal(err)
	}
	attemptStart(t, s, attemptRequest("c1", 2, "worker-2"))
	if len(p.destroyCalls) != 1 {
		t.Fatal("lost destroy replayed")
	}
}

func TestAttemptCustodyReceiptRefusals(t *testing.T) {
	t.Parallel()
	for _, variant := range []string{"missing", "wrong-run", "invalid-reference", "save-failed"} {
		t.Run(variant, func(t *testing.T) {
			ctx := context.Background()
			s, f, p, cfg := attemptFixture(t)
			worker, err := s.CreateWorker(ctx, CreateWorkerRequest{Profile: ProfileStandard, CardID: "c1", IdempotencyKey: "c1:attempt:1:create"})
			if err != nil {
				t.Fatal(err)
			}
			req := attemptRequest("c1", 1, "worker-1")
			rec := attemptStart(t, s, req)
			rec.Status = RunStatusDone
			f.runs[rec.RunID], f.custody[rec.RunID] = rec, true
			switch variant {
			case "missing":
				f.receipt = &CustodyReceipt{}
			case "wrong-run":
				f.receipt = &CustodyReceipt{RunID: "another-run", Reference: "synthetic"}
			case "invalid-reference":
				f.receipt = &CustodyReceipt{RunID: rec.RunID, Reference: "/worker/local/bundle"}
			case "save-failed":
				f.onReceipt = func() { s.config.StatePath = cfg.StatePath + "/missing/operations.json" }
			}
			if err := s.DestroyWorker(ctx, DestroyWorkerParams{worker.VMID, "c1", "c1:attempt:1:destroy"}); err == nil {
				t.Fatal("destroy accepted without a durable identity-bound custody receipt")
			}
			if len(p.destroyCalls) != 0 || recoveryJournal(t, cfg.StatePath).Operations[req.IdempotencyKey].Custody != nil {
				t.Fatal("invalid or unsaved receipt authorized destruction")
			}
			if variant == "save-failed" {
				// Lose access to custody before restart; there must be no saved
				// receipt to use from the failed write.
				f.onReceipt = nil
				f.custodyErr = io.EOF
			}
			if _, err := NewServer(p, f, cfg, NullAudit()).CreateWorker(ctx, CreateWorkerRequest{Profile: ProfileStandard, CardID: "c2", IdempotencyKey: "c2:attempt:1:create"}); err == nil {
				t.Fatal("invalid receipt bypassed admission after restart")
			}
		})
	}
}

func TestAttemptPersistedEvidenceValidation(t *testing.T) {
	t.Parallel()
	for _, variant := range []string{"terminal-running", "terminal-foreign", "custody-foreign", "custody-without-terminal", "worker-foreign"} {
		t.Run(variant, func(t *testing.T) {
			ctx := context.Background()
			s, f, p, cfg := attemptFixture(t)
			create := CreateWorkerRequest{Profile: ProfileStandard, CardID: "c1", IdempotencyKey: "c1:attempt:1:create"}
			if _, err := s.CreateWorker(ctx, create); err != nil {
				t.Fatal(err)
			}
			req := attemptRequest("c1", 1, "worker-1")
			rec := attemptStart(t, s, req)
			rec.Status = RunStatusDone
			f.runs[rec.RunID], f.custody[rec.RunID] = rec, true
			if _, err := s.CollectRun(ctx, rec.RunID, "c1", "c1:attempt:1:collect"); err != nil {
				t.Fatal(err)
			}
			j := recoveryJournal(t, cfg.StatePath)
			o := j.Operations[req.IdempotencyKey]
			switch variant {
			case "terminal-running":
				o.Terminal.Status = RunStatusRunning
			case "terminal-foreign":
				o.Terminal.Host = "worker-2"
			case "custody-foreign":
				o.Custody.RunID = "another-run"
			case "custody-without-terminal":
				o.Terminal = nil
			case "worker-foreign":
				j.Operations[create.IdempotencyKey].Worker.CardID = "c2"
			}
			data, _ := json.Marshal(j)
			recoveryWrite(t, cfg.StatePath, data)
			if _, err := NewServer(p, f, cfg, NullAudit()).CreateWorker(ctx, create); !errors.Is(err, ErrOutcomeUncertain) {
				t.Fatal("corrupt evidence accepted", err)
			}
			if string(recoveryRead(t, cfg.StatePath)) != string(data) || p.createCalls != 1 {
				t.Fatal("corrupt journal changed or replayed")
			}
		})
	}
}

// B2 and the delayed-readback gap: historical creates are immutable receipts,
// including when their VMID is already assigned to the next attempt.
func TestAttemptDelayedCreateAfterDestruction(t *testing.T) {
	t.Parallel()
	for _, withRun := range []bool{true} {
		for _, afterNext := range []bool{false, true} {
			for _, readback := range []bool{false, true} {
				t.Run(fmt.Sprintf("run=%t/next=%t/readback=%t", withRun, afterNext, readback), func(t *testing.T) {
					ctx := context.Background()
					_, f, base, cfg := attemptFixture(t)
					p := &recoveryPlatform{fakeProxmox: base}
					s := NewServer(p, f, cfg, NullAudit())
					create := CreateWorkerRequest{Profile: ProfileStandard, CardID: "c1", IdempotencyKey: "c1:attempt:1:create"}
					original, err := s.CreateWorker(ctx, create)
					if err != nil {
						t.Fatal(err)
					}
					if withRun {
						rec := attemptStart(t, s, attemptRequest("c1", 1, "worker-1"))
						original = *s.operations[create.IdempotencyKey].Worker
						rec.Status = RunStatusDone
						f.runs[rec.RunID], f.custody[rec.RunID] = rec, true
						if _, err := s.CollectRun(ctx, rec.RunID, "c1", "c1:attempt:1:collect"); err != nil {
							t.Fatal(err)
						}
					}
					if err := s.DestroyWorker(ctx, DestroyWorkerParams{original.VMID, "c1", "c1:attempt:1:destroy"}); err != nil {
						t.Fatal(err)
					}
					cfg.WorkerHosts[3000] = x2Host("worker-2")
					if withRun && afterNext {
						if _, err := s.CreateWorker(ctx, CreateWorkerRequest{Profile: ProfileStandard, CardID: "c1", IdempotencyKey: "c1:attempt:2:create"}); err != nil {
							t.Fatal(err)
						}
					}
					before := recoveryRead(t, cfg.StatePath)
					p.reads = nil
					s = NewServer(p, f, cfg, NullAudit())
					var got WorkerView
					if readback {
						got, err = s.ReconcileCreate(ctx, "c1", 1)
					} else {
						got, err = s.CreateWorker(ctx, create)
					}
					if err != nil || got != original {
						t.Fatalf("historical create receipt changed: got %+v, err %v", got, err)
					}
					if len(p.reads) != 0 || string(recoveryRead(t, cfg.StatePath)) != string(before) {
						t.Fatal("historical create consulted inventory or changed the journal")
					}
					// Exercise both entry points sequentially, across another restart.
					s = NewServer(p, f, cfg, NullAudit())
					if _, err := s.CreateWorker(ctx, create); err != nil {
						t.Fatal(err)
					}
					if _, err := s.ReconcileCreate(ctx, "c1", 1); err != nil {
						t.Fatal(err)
					}
					if _, err := s.CreateWorker(ctx, CreateWorkerRequest{Profile: ProfileStandard, CardID: "c2", IdempotencyKey: "c2:attempt:1:create"}); err != nil {
						t.Fatalf("old create poisoned an unrelated card: %v", err)
					}
					if withRun && afterNext {
						attemptStart(t, s, attemptRequest("c1", 2, "worker-2"))
					}
				})
			}
		}
	}
}

func TestAttemptDestroyRequiresDurableSettlement(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"running", "terminal-without-custody", "custody-error", "unknown"} {
		t.Run(state, func(t *testing.T) {
			ctx := context.Background()
			s, f, p, cfg := attemptFixture(t)
			worker, err := s.CreateWorker(ctx, CreateWorkerRequest{Profile: ProfileStandard, CardID: "c1", IdempotencyKey: "c1:attempt:1:create"})
			if err != nil {
				t.Fatal(err)
			}
			req := attemptRequest("c1", 1, "worker-1")
			prepareBoundStart(t, s, req)
			f.lost = state == "unknown"
			_, err = s.StartRun(ctx, req)
			if err != nil && !errors.Is(err, ErrOutcomeUncertain) {
				t.Fatal(err)
			}
			rec := f.runs[runIdentity(req)]
			if state != "running" {
				rec.Status = RunStatusDone
			}
			f.runs[rec.RunID] = rec
			f.custody[rec.RunID] = state != "terminal-without-custody"
			if state == "custody-error" {
				f.custodyErr = io.EOF
			}
			s = NewServer(p, f, cfg, NullAudit())
			if err := s.DestroyWorker(ctx, DestroyWorkerParams{worker.VMID, "c1", "c1:attempt:1:destroy"}); err == nil {
				t.Fatal("destroy accepted without persisted terminal confirmation and custody")
			}
			if len(p.destroyCalls) != 0 {
				t.Fatal("unsettled destroy reached the platform")
			}
		})
	}
}
func (f *attemptSSH) FindRun(ctx context.Context, req StartRunRequest) (RunRecord, error) {
	return f.GetRun(ctx, runIdentity(req))
}
func attemptRequest(card string, n int, host string) StartRunRequest {
	return StartRunRequest{Budget: testBudget(), Host: host, Harness: HarnessCodex, Repo: "/work/example", WorkerID: 3000, ObjectiveSHA256: strings.Repeat("a", 64), BaseRef: strings.Repeat("b", 40), ObjectiveFile: "objective.md", CardID: card, IdempotencyKey: fmt.Sprintf("%s:attempt:%d:start", card, n)}
}
func attemptFixture(t *testing.T) (*Server, *attemptSSH, *fakeProxmox, Config) {
	t.Helper()
	cfg := testConfig(t)
	cfg.SSHHosts = []string{"worker-1", "worker-2", "worker-3"}
	p := newFakeProxmox()
	f := &attemptSSH{fakeSSH: newFakeSSH(), custody: map[string]bool{}}
	return NewServer(p, f, cfg, NullAudit()), f, p, cfg
}
func attemptStart(t *testing.T, s *Server, r StartRunRequest) RunRecord {
	t.Helper()
	prepareBoundStart(t, s, r)
	rec, err := s.StartRun(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}
func TestAttemptRequeueSameIdentityAcrossRestart(t *testing.T) {
	t.Parallel()
	s, f, p, cfg := attemptFixture(t)
	req := attemptRequest("c1", 1, "worker-1")
	prepareBoundStart(t, s, req)
	f.lost = true
	if _, err := s.StartRun(context.Background(), req); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal(err)
	}
	// Exit 75 requeues the same step; it neither increments attempt nor resubmits.
	s = NewServer(p, f, cfg, NullAudit())
	if _, err := s.StartRun(context.Background(), req); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal(err)
	}
	if _, err := s.reconcile(context.Background(), req.CardID, req.IdempotencyKey); err != nil {
		t.Fatal(err)
	}
	got := attemptStart(t, s, req)
	if got.RunID != runIdentity(req) || f.startCalls != 1 {
		t.Fatal("requeue changed identity or repeated start")
	}
	var j map[string]any
	if err := json.Unmarshal(recoveryRead(t, cfg.StatePath), &j); err != nil {
		t.Fatal(err)
	}
	op := j["Operations"].(map[string]any)[req.IdempotencyKey].(map[string]any)
	if j["Version"] != float64(3) || op["Attempt"] != float64(1) {
		t.Fatal("attempt not durably versioned")
	}
}
func TestAttemptCannotEscapeUnsettled(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"unknown", "running", "terminal-without-custody", "custody-without-terminal", "custody-error"} {
		t.Run(state, func(t *testing.T) {
			s, f, p, cfg := attemptFixture(t)
			original := attemptRequest("c1", 1, "worker-1")
			prepareBoundStart(t, s, original)
			spare := attemptRequest("c2", 1, "worker-2")
			spare.WorkerID = 3001
			prepareBoundStart(t, s, spare)
			f.lost = state == "unknown"
			_, err := s.StartRun(context.Background(), original)
			if err != nil && !errors.Is(err, ErrOutcomeUncertain) {
				t.Fatal(err)
			}
			rec := f.runs[runIdentity(original)]
			if state == "terminal-without-custody" || state == "custody-error" {
				rec.Status = RunStatusFailed
			}
			f.runs[rec.RunID] = rec
			if state == "custody-without-terminal" || state == "custody-error" {
				f.custody[rec.RunID] = true
			}
			if state == "custody-error" {
				f.custodyErr = io.EOF
			}
			s = NewServer(p, f, cfg, NullAudit())
			want := ErrAttemptUnsettled
			if state == "unknown" {
				want = ErrOutcomeUncertain
			}
			requireBoundStartRefusal(t, s, spare, want)
			// These identities lack a matching completed create. The bound
			// spare above separately exercises the journal-wide settlement fence.
			variants := []StartRunRequest{
				attemptRequest("c1", 2, "worker-1"), attemptRequest("c1", 2, "worker-2"),
				attemptRequest("c2", 1, "worker-1"), attemptRequest("c2", 1, "worker-2"),
			}
			for _, req := range variants {
				if _, err := s.StartRun(context.Background(), req); !errors.Is(err, ErrOutcomeUncertain) {
					t.Fatalf("unbound identity escaped: %v", err)
				}
			}
			changed := original
			changed.Host = "worker-2"
			if _, err := s.StartRun(context.Background(), changed); !errors.Is(err, ErrIdempotencyConflict) {
				t.Fatal("changed original request escaped", err)
			}
			for _, req := range []CreateWorkerRequest{
				{Profile: ProfileStandard, CardID: "c1", IdempotencyKey: "c1:attempt:2:create"},
				{Profile: ProfileStandard, CardID: "c3", IdempotencyKey: "c3:attempt:1:create"},
			} {
				if _, err := s.CreateWorker(context.Background(), req); !errors.Is(err, want) {
					t.Fatal("escaped by creating replacement worker", err)
				}
			}
			if f.startCalls != 1 || p.createCalls != 2 {
				t.Fatal("refusal submitted a mutation")
			}
		})
	}
}
func TestAttemptPostSettlementAndLateReplies(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, f, p, cfg := attemptFixture(t)
	first := attemptRequest("c1", 1, "worker-1")
	prepareBoundStart(t, s, first)
	cfg.WorkerHosts[3001] = x2Host("worker-3")
	spare := attemptRequest("c2", 1, "worker-3")
	spare.WorkerID = 3001
	prepareBoundStart(t, s, spare)
	old := attemptStart(t, s, first)
	old.Status = RunStatusFailed
	f.runs[old.RunID] = old
	f.custody[old.RunID] = true
	if err := s.DestroyWorker(ctx, DestroyWorkerParams{3000, "c1", "c1:attempt:1:destroy"}); err != nil {
		t.Fatal(err)
	}
	cfg.WorkerHosts[3000] = x2Host("worker-2")
	s = NewServer(p, f, cfg, NullAudit())
	next := attemptRequest("c1", 2, "worker-2")
	next.Harness = HarnessOpencode // Fresh post-settlement selection, no thread switch.
	rec := attemptStart(t, s, next)
	if rec.RunID == old.RunID || rec.RunID != RunIdentity(next) {
		t.Fatal("new attempt has wrong identity")
	}
	if again := attemptStart(t, NewServer(p, f, cfg, NullAudit()), next); again.RunID != rec.RunID || f.startCalls != 2 {
		t.Fatal("non-deterministic attempt")
	}
	// Old key paired with new run ID may neither cancel nor collect the new run.
	if err := s.CancelRun(ctx, rec.RunID, "c1", "c1:attempt:1:cancel"); err == nil {
		t.Fatal("old cancel targeted new run")
	}
	if _, err := s.CollectRun(ctx, rec.RunID, "c1", "c1:attempt:1:collect"); err == nil {
		t.Fatal("old collect targeted new run")
	}
	// Completed start readbacks use their original receipt. Stale platform
	// replies cannot replace it or release the current attempt.
	f.reply = &old
	reads := len(f.reads)
	if got, err := s.reconcile(ctx, "c1", next.IdempotencyKey); err != nil || got != rec || len(f.reads) != reads {
		t.Fatal("late reply replaced the completed start receipt", err)
	}
	f.reply = nil
	if _, err := s.reconcile(ctx, "c1", first.IdempotencyKey); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CollectRun(ctx, old.RunID, "c1", "c1:attempt:1:collect"); err != nil {
		t.Fatal(err)
	}
	requireBoundStartRefusal(t, s, spare, ErrAttemptUnsettled)
	if _, err := s.CreateWorker(ctx, CreateWorkerRequest{ProfileStandard, "c1", "c1:attempt:3:create"}); !errors.Is(err, ErrAttemptUnsettled) {
		t.Fatal("old terminal reply released new attempt")
	}
	if len(f.cancelCalls) != 0 || f.startCalls != 2 {
		t.Fatal("late reply caused mutation")
	}
}
func TestAttemptSequenceAndLegacyRefusal(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"c1:start", "c1:attempt:0:start", "c1:attempt:01:start", "c1:attempt:+1:start", "c1:attempt:1:start:again", "c1:attempt:1:attempt:1:start", "c2:attempt:1:start", "c1:attempt:999999999999999999999:start", "c1:attempt:2:start"} {
		t.Run(key, func(t *testing.T) {
			s, f, _, _ := attemptFixture(t)
			req := attemptRequest("c1", 1, "worker-1")
			req.IdempotencyKey = key
			want := ErrInvalidArguments
			if key == "c1:attempt:2:start" {
				// A canonical future start first fails its missing-create guard;
				// the paired create must still reject the skipped attempt number.
				want = ErrOutcomeUncertain
				if _, err := s.CreateWorker(context.Background(), CreateWorkerRequest{ProfileStandard, "c1", "c1:attempt:2:create"}); !errors.Is(err, ErrInvalidArguments) {
					t.Fatal("skipped create attempt accepted", err)
				}
			}
			if _, err := s.StartRun(context.Background(), req); !errors.Is(err, want) || f.startCalls != 0 {
				t.Fatal("invalid/legacy/skipped attempt accepted", err)
			}
		})
	}
	for _, version := range []int{0, 1, 3} {
		t.Run(fmt.Sprint("journal-", version), func(t *testing.T) {
			s, f, _, cfg := attemptFixture(t)
			original := []byte(fmt.Sprintf(`{"Version":%d,"Operations":{}}`, version))
			recoveryWrite(t, cfg.StatePath, original)
			if _, err := s.StartRun(context.Background(), attemptRequest("c1", 1, "worker-1")); err == nil || f.startCalls != 0 {
				t.Fatal("incompatible journal accepted")
			}
			if string(recoveryRead(t, cfg.StatePath)) != string(original) {
				t.Fatal("silently migrated journal")
			}
		})
	}
}
func TestAttemptWorkerOwnershipAndReuseRefusal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, f, p, cfg := attemptFixture(t)
	create := CreateWorkerRequest{Profile: ProfileStandard, CardID: "c1", IdempotencyKey: "c1:attempt:1:create"}
	worker, err := s.CreateWorker(ctx, create)
	if err != nil {
		t.Fatal(err)
	}
	first := attemptRequest("c1", 1, "worker-1")
	rec := attemptStart(t, s, first)
	rec.Status = RunStatusDone
	f.runs[rec.RunID] = rec
	f.custody[rec.RunID] = true
	// Idle/terminal alone is not permission to adopt a previous attempt's worker.
	create.IdempotencyKey = "c1:attempt:2:create"
	if _, err := s.CreateWorker(ctx, create); err == nil {
		t.Fatal("reused undestroyed worker")
	}
	if _, err := s.StartRun(ctx, attemptRequest("c2", 1, "worker-1")); err == nil {
		t.Fatal("foreign-card worker reuse accepted", err)
	}
	if err := s.DestroyWorker(ctx, DestroyWorkerParams{VMID: worker.VMID, CardID: "c1", IdempotencyKey: "c1:attempt:1:destroy"}); err != nil {
		t.Fatal(err)
	}
	cfg.WorkerHosts[3000] = x2Host("worker-2")
	if _, err := NewServer(p, f, cfg, NullAudit()).CreateWorker(ctx, create); err != nil {
		t.Fatal(err)
	}
	if p.createCalls != 2 {
		t.Fatal("did not create a fresh worker per attempt")
	}
}
func TestAttemptCompetingLeasesAcrossServers(t *testing.T) {
	t.Parallel()
	s, f, p, cfg := attemptFixture(t)
	prepareBoundStart(t, s, attemptRequest("c0", 1, "worker-1"))
	second := attemptRequest("c1", 1, "worker-2")
	second.WorkerID = 3001
	prepareBoundStart(t, s, second)
	servers := []*Server{s, NewServer(p, f, cfg, NullAudit())}
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for i, srv := range servers {
		wg.Add(1)
		go func(i int, srv *Server) {
			defer wg.Done()
			req := attemptRequest(fmt.Sprintf("c%d", i), 1, fmt.Sprintf("worker-%d", i+1))
			req.WorkerID = 3000 + i
			_, err := srv.StartRun(context.Background(), req)
			results <- err
		}(i, srv)
	}
	wg.Wait()
	close(results)
	accepted := 0
	for err := range results {
		if err == nil {
			accepted++
		}
	}
	if accepted != 1 || f.startCalls != 1 {
		t.Fatal("competing leases admitted")
	}
}
func TestAttemptExplicitUnsupportedOptions(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"reuse_worker", "switch_harness"} {
		s, f, p, _ := attemptFixture(t)
		for _, tool := range []string{name, "start_run", "create_worker"} {
			args := json.RawMessage(fmt.Sprintf(`{"%s":true}`, name))
			if _, err := s.CallTool(context.Background(), tool, args); err == nil || !strings.Contains(err.Error(), "v1") {
				t.Fatalf("%s/%s did not name v1 limit: %v", tool, name, err)
			}
		}
		if p.createCalls != 0 || f.startCalls != 0 {
			t.Fatal("unsupported option reached adapter")
		}
	}
}
func TestAttemptProductionCustodyUnavailable(t *testing.T) {
	t.Parallel()
	// Even a full terminal fake without the custody interface must fail closed.
	s, f, p, cfg := attemptFixture(t)
	first := attemptRequest("c1", 1, "worker-1")
	prepareBoundStart(t, s, first)
	spare := attemptRequest("c2", 1, "worker-2")
	spare.WorkerID = 3001
	prepareBoundStart(t, s, spare)
	rec := attemptStart(t, s, first)
	rec.Status = RunStatusDone
	f.runs[rec.RunID] = rec
	s = NewServer(p, f.fakeSSH, cfg, NullAudit())
	requireBoundStartRefusal(t, s, spare, ErrAttemptUnsettled)
	if _, err := s.CreateWorker(context.Background(), CreateWorkerRequest{ProfileStandard, "c1", "c1:attempt:2:create"}); !errors.Is(err, ErrAttemptUnsettled) {
		t.Fatal("terminal metadata substituted for custody")
	}
	cfg.SSHBinary = "/usr/bin/ssh"
	production, err := newFixtureSSHExecutor(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	checker, ok := any(production).(interface {
		Settled(context.Context, StartRunRequest, RunRecord) (bool, error)
	})
	if !ok {
		t.Fatal("production settlement predicate not wired")
	}
	if settled, err := checker.Settled(context.Background(), attemptRequest("c1", 1, "worker-1"), rec); settled || !errors.Is(err, ErrUnsupportedRunContract) {
		t.Fatal("production claimed custody")
	}
	// No pins or SSH command are created by the existing start fence.
	cfg.StatePath = cfg.StatePath + "-production"
	if _, err := NewServer(p, production, cfg, NullAudit()).StartRun(context.Background(), attemptRequest("c1", 1, "worker-1")); !errors.Is(err, ErrUnsupportedRunContract) {
		t.Fatal(err)
	}
	if _, err := os.Stat(cfg.StatePath); !os.IsNotExist(err) {
		t.Fatal("production fence wrote intent")
	}
}

func TestAttemptToolKeyExactlyOnce(t *testing.T) {
	t.Parallel()
	s, f, _, _ := attemptFixture(t)
	args := `{"host":"worker-1","harness":"codex","repo":"/work/example","base_ref":"main","objective_file":"objective.md","card_id":"c1","idempotency_key":"c1:attempt:1:start","idempotency_key":"c1:attempt:1:start"}`
	if _, err := s.CallTool(context.Background(), "start_run", json.RawMessage(args)); err == nil || f.startCalls != 0 {
		t.Fatal("duplicate step key accepted")
	}
}
func TestAttemptJournalNumberMustMatchKey(t *testing.T) {
	t.Parallel()
	s, f, p, cfg := attemptFixture(t)
	req := attemptRequest("c1", 1, "worker-1")
	attemptStart(t, s, req)
	var raw map[string]any
	if err := json.Unmarshal(recoveryRead(t, cfg.StatePath), &raw); err != nil {
		t.Fatal(err)
	}
	op := raw["Operations"].(map[string]any)[req.IdempotencyKey].(map[string]any)
	op["Attempt"] = 2
	corrupted, _ := json.Marshal(raw)
	recoveryWrite(t, cfg.StatePath, corrupted)
	if _, err := NewServer(p, f, cfg, NullAudit()).StartRun(context.Background(), req); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal("inconsistent journal admitted", err)
	}
	if f.startCalls != 1 || string(recoveryRead(t, cfg.StatePath)) != string(corrupted) {
		t.Fatal("corrupt journal replayed or rewritten")
	}
}
func TestAttemptUnknownCreateBlocksReplacement(t *testing.T) {
	t.Parallel()
	s, f, p, cfg := attemptFixture(t)
	spare := attemptRequest("c2", 1, "worker-1")
	prepareBoundStart(t, s, spare)
	p.createErr = io.EOF
	if _, err := s.CreateWorker(context.Background(), CreateWorkerRequest{Profile: ProfileStandard, CardID: "c1", IdempotencyKey: "c1:attempt:1:create"}); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal(err)
	}
	s = NewServer(p, f, cfg, NullAudit())
	if _, err := s.CreateWorker(context.Background(), CreateWorkerRequest{Profile: ProfileStandard, CardID: "c3", IdempotencyKey: "c3:attempt:1:create"}); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal("new card bypassed unknown create", err)
	}
	requireBoundStartRefusal(t, s, spare, ErrOutcomeUncertain)
	if p.createCalls != 2 || f.startCalls != 0 {
		t.Fatal("replacement effect")
	}
}

type staleAttemptCreate struct{ *fakeProxmox }

func (p staleAttemptCreate) CreateGuest(ctx context.Context, req CreateWorkerRequest, id int) (ProxmoxGuest, error) {
	rec, err := p.fakeProxmox.CreateGuest(ctx, req, id)
	// The response has the expected card/VMID but belongs to another attempt.
	rec.IdempotencyKey = "c1:attempt:2:create"
	return rec, err
}
func TestAttemptCreateRejectsWrongAttemptReply(t *testing.T) {
	t.Parallel()
	p := staleAttemptCreate{newFakeProxmox()}
	cfg := testConfig(t)
	s := NewServer(p, newFakeSSH(), cfg, NullAudit())
	req := CreateWorkerRequest{Profile: ProfileStandard, CardID: "c1", IdempotencyKey: "c1:attempt:1:create"}
	if _, err := s.CreateWorker(context.Background(), req); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal("wrong-attempt create reply accepted", err)
	}
	if !recoveryJournal(t, cfg.StatePath).Operations[req.IdempotencyKey].Unknown || p.createCalls != 1 {
		t.Fatal("wrong reply cleared reservation")
	}
}
func TestAttemptInRunHarnessSwitchNamesV1Refusal(t *testing.T) {
	t.Parallel()
	s, f, _, _ := attemptFixture(t)
	req := attemptRequest("c1", 1, "worker-1")
	attemptStart(t, s, req)
	req.Harness = HarnessOpencode
	if _, err := s.StartRun(context.Background(), req); err == nil || !strings.Contains(err.Error(), "v1") {
		t.Fatal("switch did not name v1 limit", err)
	}
	if f.startCalls != 1 {
		t.Fatal("switch submitted a start")
	}
}

// Unit-only settlement stub. W2's custody tests separately exercise real Git
// bytes and the filesystem adapter, including corruption after receipt issuance.
func syntheticCustody(req StartRunRequest, rec RunRecord) CustodyReceipt {
	n := nativeRequest(req)
	return resultcustody.Seal(CustodyReceipt{RunID: rec.RunID, Key: stepKey(req.CardID, int(n.Attempt), "collect"), RequestHash: n.Hash(), CardID: req.CardID, Attempt: n.Attempt, Status: string(rec.Status), Base: req.BaseRef, Result: rec.ResultCommit, SHA256: strings.Repeat("c", 64), Size: 1})
}
func (f *attemptSSH) VerifyCustody(_ context.Context, req StartRunRequest, rec RunRecord, r CustodyReceipt) error {
	if f.custodyErr != nil || !f.custody[rec.RunID] || r != syntheticCustody(req, rec) {
		return ErrOutcomeUncertain
	}
	return nil
}

func unitCustody(t *testing.T, s *Server) *attemptSSH {
	t.Helper()
	f, ok := s.ssh.(*attemptSSH)
	if !ok {
		f = &attemptSSH{fakeSSH: newFakeSSH(), custody: map[string]bool{}}
		s.ssh = f
	}
	rec := attemptStart(t, s, attemptRequest("c1", 1, "worker-1"))
	rec.Status = RunStatusDone
	f.runs[rec.RunID], f.custody[rec.RunID] = rec, true
	return f
}
