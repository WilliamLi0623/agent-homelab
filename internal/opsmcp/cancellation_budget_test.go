package opsmcp

import (
	"context"
	"errors"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/runcontract"
)

type cancellationFake struct {
	*fakeSSH
	lost, unproven bool
}

func (f *cancellationFake) CancelRun(ctx context.Context, id, key string) error {
	if err := f.fakeSSH.CancelRun(ctx, id, key); err != nil {
		return err
	}
	if f.lost {
		return ErrOutcomeUncertain
	}
	return nil
}
func (f *cancellationFake) ObserveCancellation(ctx context.Context, req StartRunRequest) (CancellationObservation, error) {
	p, err := f.fakeSSH.ObserveCancellation(ctx, req)
	if f.unproven {
		p.Quiescent = false
	}
	return p, err
}

func TestW3CancelLostReplyRestartOneSubmission(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := testConfig(t)
	f := &cancellationFake{fakeSSH: newFakeSSH(), lost: true, unproven: true}
	p := newFakeProxmox()
	s := NewServer(p, f, cfg, NullAudit())
	req := attemptRequest("c1", 1, "worker-1")
	prepareBoundStart(t, s, req)
	spare := attemptRequest("c2", 1, "worker-2")
	spare.WorkerID = 3001
	prepareBoundStart(t, s, spare)
	rec := attemptStart(t, s, req)
	key := "c1:attempt:1:cancel"
	if err := s.CancelRun(ctx, rec.RunID, "c1", key); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal(err)
	}
	s = NewServer(p, f, cfg, NullAudit())
	if err := s.CancelRun(ctx, rec.RunID, "c1", key); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal("restart replayed cancellation", err)
	}
	if _, err := s.reconcile(ctx, "c1", key); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal("terminal metadata without quiescence settled", err)
	}
	f.unproven = false
	if _, err := s.reconcile(ctx, "c1", key); err != nil {
		t.Fatal(err)
	}
	s = NewServer(p, f, cfg, NullAudit())
	if err := s.CancelRun(ctx, rec.RunID, "c1", key); err != nil {
		t.Fatal(err)
	}
	j := recoveryJournal(t, cfg.StatePath)
	if len(f.cancelCalls) != 1 || j.Operations[key].Receipt != nativeRequest(req).CancellationReceipt() ||
		j.Operations[req.IdempotencyKey].Released {
		t.Fatal("cancellation replayed or bypassed custody")
	}
	requireBoundStartRefusal(t, s, spare, ErrAttemptUnsettled)
	if _, err := s.CreateWorker(ctx, CreateWorkerRequest{ProfileStandard, "c1", "c1:attempt:2:create"}); !errors.Is(err, ErrAttemptUnsettled) {
		t.Fatal("cancellation bypassed SETTLED")
	}
	if f.startCalls != 1 || p.createCalls != 2 {
		t.Fatal("cancellation admitted another mutation")
	}
}

func TestW3DeploymentBudgetBeforeIntent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, budget := range []runcontract.Budget{
		{}, {RuntimeSeconds: -1, FileSizeBytes: 1 << 20},
		{RuntimeSeconds: 86401, FileSizeBytes: 1 << 20},
		{RuntimeSeconds: 60, FileSizeBytes: 1 << 40},
	} {
		cfg := testConfig(t)
		cfg.RunBudget = budget
		f := newFakeSSH()
		s := NewServer(newFakeProxmox(), f, cfg, NullAudit())
		if _, err := s.StartRun(ctx, attemptRequest("c1", 1, "worker-1")); !errors.Is(err, ErrInvalidArguments) || f.startCalls != 0 || len(s.operations) != 0 {
			t.Fatal("invalid deployment budget reached intent or transport", err)
		}
	}
	cfg := testConfig(t)
	f := newFakeSSH()
	s := NewServer(newFakeProxmox(), f, cfg, NullAudit())
	req := attemptRequest("c1", 1, "worker-1")
	req.Budget = runcontract.Budget{}
	rec := attemptStart(t, s, req)
	pinned := recoveryJournal(t, cfg.StatePath).Operations[req.IdempotencyKey].Start
	if pinned.Budget != cfg.RunBudget || nativeRequest(*pinned).Budget != cfg.RunBudget || rec.RunID != runIdentity(*pinned) {
		t.Fatal("deployment budget not pinned at worker boundary")
	}
	cfg.RunBudget.RuntimeSeconds++
	restarted := NewServer(newFakeProxmox(), f, cfg, NullAudit())
	if _, err := restarted.StartRun(ctx, req); !errors.Is(err, ErrIdempotencyConflict) || f.startCalls != 1 {
		t.Fatal("restart changed existing budget", err)
	}
}
