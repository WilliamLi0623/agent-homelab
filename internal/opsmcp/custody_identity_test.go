package opsmcp

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func TestW2FakeCustodyIdentityDomain(t *testing.T) {
	t.Parallel()
	for _, length := range []int{64, 65, 96} {
		for _, format := range []string{"sha1", "sha256"} {
			t.Run(fmt.Sprintf("card%d/%s", length, format), func(t *testing.T) {
				ctx := context.Background()
				card := strings.Repeat("c", length)
				s, f, p, cfg, src, storage, _, req, rec := custodyIdentityFixture(t, card, format)
				if nativeRequest(req).Validate() != nil {
					t.Fatal("W1 refused valid card")
				}
				key := stepKey(card, 1, "collect")
				if _, err := s.TransferRun(ctx, rec.RunID, card, key); err != nil {
					t.Fatal("transfer", err)
				}
				if settled, err := f.Settled(ctx, req, rec); err != nil || !settled {
					t.Fatal("verified custody did not settle", err)
				}
				o := recoveryJournal(t, cfg.StatePath).Operations[req.IdempotencyKey]
				if !persistedSettlement(o) || !o.Released || *o.Custody != src.receipt {
					t.Fatal("journal lost exact custody binding")
				}
				s = NewServer(p, f, cfg, NullAudit())
				if _, err := s.CollectRun(ctx, rec.RunID, card, key); err != nil {
					t.Fatal("restart custody readback", err)
				}
				if _, err := s.TransferRun(ctx, rec.RunID, card, key); err != nil {
					t.Fatal("repeat collection", err)
				}
				if src.opens != 1 || storage.puts != 1 {
					t.Fatal("readback repeated transfer")
				}
				if err := s.DestroyWorker(ctx, DestroyWorkerParams{3000, card, stepKey(card, 1, "destroy")}); err != nil {
					t.Fatal("fake cleanup after custody", err)
				}
				if len(p.destroyCalls) != 1 {
					t.Fatal("wrong fake destroy count")
				}
			})
		}
	}
}

func TestW2FakeCustodyRefusesCard97(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, f, p, _, src, storage, _, _, _ := custodyFixture(t)
	card := strings.Repeat("c", 97)
	req := attemptRequest(card, 1, "worker-1")
	rec := RunRecord{RunID: runIdentity(req), CardID: card, Status: RunStatusDone,
		Host: req.Host, Harness: req.Harness, ResultCommit: req.BaseRef}
	if nativeRequest(req).Validate() == nil || f.ValidateStart(req) == nil {
		t.Fatal("invalid card accepted")
	}
	if _, err := s.CreateWorker(ctx, CreateWorkerRequest{Profile: ProfileStandard, CardID: card, IdempotencyKey: stepKey(card, 1, "create")}); err == nil {
		t.Fatal("invalid card created a worker")
	}
	if _, err := s.StartRun(ctx, req); err == nil {
		t.Fatal("invalid card started")
	}
	if _, err := s.TransferRun(ctx, rec.RunID, card, stepKey(card, 1, "collect")); err == nil {
		t.Fatal("invalid card transferred")
	}
	if settled, _ := f.Settled(ctx, req, rec); settled {
		t.Fatal("invalid card settled")
	}
	if src.opens != 0 || storage.puts != 0 || p.createCalls != 1 || f.SSHExecutor.(*fakeSSH).startCalls != 1 {
		t.Fatal("invalid card reached a backend effect")
	}
}
