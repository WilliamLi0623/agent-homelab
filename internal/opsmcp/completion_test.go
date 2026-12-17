package opsmcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"testing"
)

// B3 probe 1: a completed destroy belongs to the original allocation, not to
// whichever guest now owns the numeric VMID.
func TestReviewNewDelayedDestroy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, f, p, cfg := attemptFixture(t)
	worker, err := s.CreateWorker(ctx, CreateWorkerRequest{ProfileStandard, "c1", "c1:attempt:1:create"})
	if err != nil {
		t.Fatal(err)
	}
	unitCustody(t, s)
	destroy := DestroyWorkerParams{worker.VMID, "c1", "c1:attempt:1:destroy"}
	if err := s.DestroyWorker(ctx, destroy); err != nil {
		t.Fatal(err)
	}
	cfg.WorkerHosts[3000] = x2Host("worker-2")
	next, err := s.CreateWorker(ctx, CreateWorkerRequest{ProfileStandard, "c2", "c2:attempt:1:create"})
	if err != nil || next.VMID != worker.VMID {
		t.Fatal("expected freed VMID to be reassigned", next, err)
	}
	if err := s.DestroyWorker(ctx, destroy); err != nil {
		t.Errorf("completed destroy was reopened: %v", err)
	}
	s = NewServer(p, f, cfg, NullAudit())
	if _, err := s.CreateWorker(ctx, CreateWorkerRequest{ProfileStandard, "c3", "c3:attempt:1:create"}); err != nil {
		t.Errorf("historical destroy poisoned a new card: %v", err)
	}
	if len(p.destroyCalls) != 1 || p.guests[next.VMID].CardID != "c2" {
		t.Fatal("historical destroy affected the replacement worker")
	}
}

// B3 probe 2: cancellation and destruction remain completed after the old SSH
// endpoint disappears and the same card allocates its next attempt.
func TestReviewNewDelayedCancel(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, f, p, cfg := attemptFixture(t)
	worker, err := s.CreateWorker(ctx, CreateWorkerRequest{ProfileStandard, "c1", "c1:attempt:1:create"})
	if err != nil {
		t.Fatal(err)
	}
	old := attemptStart(t, s, attemptRequest("c1", 1, "worker-1"))
	f.custody[old.RunID] = true
	if err := s.CancelRun(ctx, old.RunID, "c1", "c1:attempt:1:cancel"); err != nil {
		t.Fatal(err)
	}
	if !persistedSettlement(recoveryJournal(t, cfg.StatePath).Operations["c1:attempt:1:start"]) {
		t.Fatal("cancel did not retain terminal and custody evidence")
	}
	destroy := DestroyWorkerParams{worker.VMID, "c1", "c1:attempt:1:destroy"}
	if err := s.DestroyWorker(ctx, destroy); err != nil {
		t.Fatal(err)
	}
	delete(f.runs, old.RunID)
	cfg.WorkerHosts[3000] = x2Host("worker-2")
	if _, err := s.CreateWorker(ctx, CreateWorkerRequest{ProfileStandard, "c1", "c1:attempt:2:create"}); err != nil {
		t.Fatal(err)
	}
	if err := s.CancelRun(ctx, old.RunID, "c1", "c1:attempt:1:cancel"); err != nil {
		t.Errorf("completed cancel was reopened: %v", err)
	}
	if err := s.DestroyWorker(ctx, destroy); err != nil {
		t.Errorf("completed destroy was reopened: %v", err)
	}
	s = NewServer(p, f, cfg, NullAudit())
	for _, step := range []string{"cancel", "destroy"} {
		if _, err := s.reconcile(ctx, "c1", stepKey("c1", 1, step)); err != nil {
			t.Errorf("historical %s readback failed: %v", step, err)
		}
	}
	if _, err := s.CreateWorker(ctx, CreateWorkerRequest{ProfileStandard, "c2", "c2:attempt:1:create"}); err != nil {
		t.Errorf("historical cancel poisoned another card: %v", err)
	}
	next := attemptRequest("c1", 2, "worker-2")
	next.Harness = HarnessOpencode
	prepareBoundStart(t, s, next)
	if _, err := s.StartRun(ctx, next); err != nil {
		t.Errorf("historical cancel poisoned attempt 2: %v", err)
	}
	if len(f.cancelCalls) != 1 || len(p.destroyCalls) != 1 {
		t.Fatal("completed mutation was resubmitted")
	}
}

func TestCompletedOperationsSurviveLifecycle(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"create", "start", "cancel", "collect", "destroy"} {
		for _, boundary := range []string{"cleanup", "vmid-reuse", "restart"} {
			t.Run(step+"/"+boundary, func(t *testing.T) {
				ctx := context.Background()
				_, f, base, cfg := attemptFixture(t)
				p := &recoveryPlatform{fakeProxmox: base}
				s := NewServer(p, f, cfg, NullAudit())
				create := CreateWorkerRequest{ProfileStandard, "c1", "c1:attempt:1:create"}
				worker, err := s.CreateWorker(ctx, create)
				if err != nil {
					t.Fatal(err)
				}
				req := attemptRequest("c1", 1, "worker-1")
				started := attemptStart(t, s, req)
				worker = *s.operations[create.IdempotencyKey].Worker
				f.custody[started.RunID] = true
				if err := s.CancelRun(ctx, started.RunID, "c1", "c1:attempt:1:cancel"); err != nil {
					t.Fatal(err)
				}
				collected, err := s.CollectRun(ctx, started.RunID, "c1", "c1:attempt:1:collect")
				if err != nil {
					t.Fatal(err)
				}
				destroy := DestroyWorkerParams{worker.VMID, "c1", "c1:attempt:1:destroy"}
				if err := s.DestroyWorker(ctx, destroy); err != nil {
					t.Fatal(err)
				}
				delete(f.runs, started.RunID)
				if boundary != "cleanup" {
					cfg.WorkerHosts[3000] = x2Host("worker-2")
					next, err := s.CreateWorker(ctx, CreateWorkerRequest{ProfileStandard, "c1", "c1:attempt:2:create"})
					if err != nil || next.VMID != worker.VMID {
						t.Fatal("VMID was not reassigned", next, err)
					}
				}
				if boundary == "restart" {
					s = NewServer(p, f, cfg, NullAudit())
				}
				before := recoveryRead(t, cfg.StatePath)
				p.reads, f.reads = nil, nil
				var got, want any
				switch step {
				case "create":
					got, err = s.CreateWorker(ctx, create)
					want = worker
				case "start":
					got, err = s.StartRun(ctx, req)
					want = started
				case "cancel":
					err = s.CancelRun(ctx, started.RunID, "c1", "c1:attempt:1:cancel")
					got = s.LastReplyForTest()
					want = map[string]any{"run_id": started.RunID, "canceled": true}
				case "collect":
					got, err = s.CollectRun(ctx, started.RunID, "c1", "c1:attempt:1:collect")
					want = collected
				case "destroy":
					err = s.DestroyWorker(ctx, destroy)
					got = s.LastReplyForTest()
					want = map[string]any{"vmid": worker.VMID, "destroyed": true}
				}
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Errorf("repeat lost immutable response: got %#v, want %#v, err %v", got, want, err)
				}
				got, err = s.reconcile(ctx, "c1", stepKey("c1", 1, step))
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Errorf("readback lost immutable response: got %#v, want %#v, err %v", got, want, err)
				}
				failedAudit := context.WithValue(ctx, auditFenceContext{}, func(any) error { return io.ErrClosedPipe })
				if _, err := s.reconcile(failedAudit, "c1", stepKey("c1", 1, step)); !errors.Is(err, ErrOutcomeUncertain) {
					t.Error("completed readback ignored audit failure", err)
				}
				got, err = NewServer(p, f, cfg, NullAudit()).reconcile(ctx, "c1", stepKey("c1", 1, step))
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Error("audit failure poisoned completed receipt", err)
				}
				if len(p.reads) != 0 || len(f.reads) != 0 || string(recoveryRead(t, cfg.StatePath)) != string(before) {
					t.Error("completed operation reobserved live state or rewrote journal")
				}
				if f.startCalls != 1 || len(f.cancelCalls) != 1 || len(p.destroyCalls) != 1 {
					t.Fatal("repeat submitted a mutation")
				}
			})
		}
	}
}

func TestCompletionReceiptValidation(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"create", "start", "cancel", "collect", "destroy", "snapshot", "rollback"} {
		t.Run(step, func(t *testing.T) {
			ctx := context.Background()
			s, f, p, cfg := attemptFixture(t)
			worker, err := s.CreateWorker(ctx, CreateWorkerRequest{ProfileStandard, "c1", "c1:attempt:1:create"})
			if err != nil {
				t.Fatal(err)
			}
			rec := attemptStart(t, s, attemptRequest("c1", 1, "worker-1"))
			f.custody[rec.RunID] = true
			if err := s.CancelRun(ctx, rec.RunID, "c1", "c1:attempt:1:cancel"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.CollectRun(ctx, rec.RunID, "c1", "c1:attempt:1:collect"); err != nil {
				t.Fatal(err)
			}
			if err := s.DestroyWorker(ctx, DestroyWorkerParams{worker.VMID, "c1", "c1:attempt:1:destroy"}); err != nil {
				t.Fatal(err)
			}
			if err := s.SnapshotVM101(ctx, "c1", "c1:attempt:1:snapshot", "synthetic"); err != nil {
				t.Fatal(err)
			}
			if err := s.RollbackVM101(ctx, RollbackParams{"c1", "c1:attempt:1:rollback", true, "rollback-vm101:c1", "synthetic"}); err != nil {
				t.Fatal(err)
			}
			key := stepKey("c1", 1, step)
			original := recoveryRead(t, cfg.StatePath)
			for _, variant := range []string{"foreign-request", "unknown", "invalid-result", "extra-result-field", "foreign-identity"} {
				t.Run(variant, func(t *testing.T) {
					var j journal
					if err := json.Unmarshal(original, &j); err != nil {
						t.Fatal(err)
					}
					o := j.Operations[key]
					if o.Completed == nil {
						t.Fatal("operation has no saved completion receipt")
					}
					switch variant {
					case "foreign-request":
						o.Completed.RequestDigest = "another-request"
					case "unknown":
						o.Unknown = true
					case "invalid-result":
						o.Completed.Result = json.RawMessage(`{}`)
					case "extra-result-field":
						var result map[string]any
						if err := json.Unmarshal(o.Completed.Result, &result); err != nil {
							t.Fatal(err)
						}
						result["unexpected"] = true
						o.Completed.Result, _ = json.Marshal(result)
					case "foreign-identity":
						o.Card, o.Key = "c2", stepKey("c2", 1, step)
						delete(j.Operations, key)
						j.Operations[o.Key] = o
					}
					corrupt, _ := json.Marshal(j)
					recoveryWrite(t, cfg.StatePath, corrupt)
					if _, err := NewServer(p, f, cfg, NullAudit()).reconcile(ctx, "c1", key); !errors.Is(err, ErrOutcomeUncertain) {
						t.Fatal("invalid completion evidence accepted", err)
					}
					if string(recoveryRead(t, cfg.StatePath)) != string(corrupt) {
						t.Fatal("invalid receipt was rewritten")
					}
				})
			}
		})
	}
}

func TestCompletionSaveFailureKeepsUnknown(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, f, p, cfg := attemptFixture(t)
	req := CreateWorkerRequest{ProfileStandard, "c1", "c1:attempt:1:create"}
	// Fail the final completion save, after intent and audit succeeded.
	ctx = context.WithValue(ctx, auditFenceContext{}, func(any) error {
		s.config.StatePath = cfg.StatePath + "/missing"
		return nil
	})
	if _, err := s.CreateWorker(ctx, req); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal(err)
	}
	o := recoveryJournal(t, cfg.StatePath).Operations[req.IdempotencyKey]
	if !o.Unknown || o.Completed != nil {
		t.Fatal("failed save published a completed receipt")
	}
	s = NewServer(p, f, cfg, NullAudit())
	if _, err := s.CreateWorker(context.Background(), req); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal("restart accepted an unsaved receipt", err)
	}
	if _, err := s.ReconcileCreate(context.Background(), "c1", 1); err != nil {
		t.Fatal(err)
	}
	o = recoveryJournal(t, cfg.StatePath).Operations[req.IdempotencyKey]
	if o.Unknown || o.Completed == nil || p.createCalls != 1 {
		t.Fatal("readback did not retain completion without replay")
	}
}

func TestCompletionCollectKeyConflict(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, f, p, cfg := attemptFixture(t)
	rec := attemptStart(t, s, attemptRequest("c1", 1, "worker-1"))
	rec.Status = RunStatusDone
	f.runs[rec.RunID], f.custody[rec.RunID] = rec, true
	key := "c1:attempt:1:collect"
	if _, err := s.CollectRun(ctx, rec.RunID, "c1", key); err != nil {
		t.Fatal(err)
	}
	before := recoveryRead(t, cfg.StatePath)
	f.reads = nil
	if _, err := NewServer(p, f, cfg, NullAudit()).CollectRun(ctx, "another-run", "c1", key); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatal("collect key accepted another run", err)
	}
	if len(f.reads) != 0 || string(recoveryRead(t, cfg.StatePath)) != string(before) {
		t.Fatal("conflicting collect read live state or changed evidence")
	}
}

func TestCompletionLegacyMissingReceiptRefusesWithoutReopening(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, f, base, cfg := attemptFixture(t)
	p := &recoveryPlatform{fakeProxmox: base}
	s = NewServer(p, f, cfg, NullAudit())
	worker, err := s.CreateWorker(ctx, CreateWorkerRequest{ProfileStandard, "c1", "c1:attempt:1:create"})
	if err != nil {
		t.Fatal(err)
	}
	rec := attemptStart(t, s, attemptRequest("c1", 1, "worker-1"))
	rec.Status = RunStatusDone
	f.runs[rec.RunID], f.custody[rec.RunID] = rec, true
	key := "c1:attempt:1:destroy"
	if err := s.DestroyWorker(ctx, DestroyWorkerParams{worker.VMID, "c1", key}); err != nil {
		t.Fatal(err)
	}
	j := recoveryJournal(t, cfg.StatePath)
	j.Operations[key].Completed = nil // Prior v2 completed destroy lacks a receipt.
	before, _ := json.Marshal(j)
	installRecoveryJournal(t, cfg, j)
	before = recoveryRead(t, cfg.StatePath)
	p.reads = nil
	s = NewServer(p, f, cfg, NullAudit())
	if err := s.DestroyWorker(ctx, DestroyWorkerParams{worker.VMID, "c1", key}); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal("legacy destroy manufactured a completion receipt", err)
	}
	if _, err := s.reconcile(ctx, "c1", key); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal("legacy readback manufactured a completion receipt", err)
	}
	if len(p.reads) != 0 || string(recoveryRead(t, cfg.StatePath)) != string(before) {
		t.Fatal("missing legacy receipt reopened history")
	}
	cfg.WorkerHosts[3000] = x2Host("worker-2")
	if _, err := s.CreateWorker(ctx, CreateWorkerRequest{ProfileStandard, "c2", "c2:attempt:1:create"}); err != nil {
		t.Fatal("legacy completed destroy poisoned new admission", err)
	}
}

func TestUnresolvedDestroyStillBlocks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, f, p, cfg := attemptFixture(t)
	worker, err := s.CreateWorker(ctx, CreateWorkerRequest{ProfileStandard, "c1", "c1:attempt:1:create"})
	if err != nil {
		t.Fatal(err)
	}
	spare := attemptRequest("c2", 1, "worker-2")
	spare.WorkerID = 3001
	prepareBoundStart(t, s, spare)
	unitCustody(t, s)
	p.destroyErr = io.EOF // Never observed complete; the guest remains.
	destroy := DestroyWorkerParams{worker.VMID, "c1", "c1:attempt:1:destroy"}
	if err := s.DestroyWorker(ctx, destroy); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		s = NewServer(p, f, cfg, NullAudit())
		if err := s.DestroyWorker(ctx, destroy); !errors.Is(err, ErrOutcomeUncertain) {
			t.Fatal("unresolved destroy repeat was accepted", err)
		}
		if _, err := s.reconcile(ctx, "c1", destroy.IdempotencyKey); !errors.Is(err, ErrOutcomeUncertain) {
			t.Fatal("present guest settled an unresolved destroy", err)
		}
		if _, err := s.CreateWorker(ctx, CreateWorkerRequest{ProfileStandard, "c3", "c3:attempt:1:create"}); !errors.Is(err, ErrOutcomeUncertain) {
			t.Fatal("unresolved destroy allowed a new create", err)
		}
		requireBoundStartRefusal(t, s, spare, ErrOutcomeUncertain)
	}
	if len(p.destroyCalls) != 1 || p.createCalls != 2 || f.startCalls != 1 {
		t.Fatal("UNKNOWN allowed a new submission")
	}
}
