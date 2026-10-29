package orchestrator

import (
	"context"
	"errors"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/capacity"
	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// p18RealCapacity builds the real CapacityAdapter with valid release
// operations over a fake Proxmox runtime, so the adapter guards are reached
// instead of being short-circuited by missing configuration or identity.
func p18RealCapacity(database *store.Store, proxmox capacity.Runtime, teardown *adapterReleaseOps) *CapacityAdapter {
	return NewCapacityAdapterWithConfig(database, capacity.NewManager(proxmox, capacity.VMIDRange{Min: 3000, Max: 3899}), CapacityAdapterConfig{TemplateVMID: 3900, Priority: 1, ReleaseOperations: teardown})
}

// startUnknown makes the worker START answer UNKNOWN (create succeeds).
type startUnknown struct {
	*adapterRuntime
}

func (r *startUnknown) Start(context.Context, int) error {
	r.startCalls++
	return capacity.ErrUnknown
}

// P18 cell W6, capacity UNKNOWN reaches the release guard: a claim persisted
// UNKNOWN by an ambiguous worker create or start is refused by Release even
// with a valid claim identity and valid release operations, runs no teardown
// step, and a Controller restart neither repeats the create nor the start.
// The earlier cited tests release with an empty Generation/KubeNode or no
// release operations, so they were refused before the state guard and stayed
// green with the guard removed (mutation M25 in the matrix).
func TestP18UnknownCapacityClaimIsRefusedByReleaseGuardAndNeverReplayed(t *testing.T) {
	for _, phase := range []string{"create", "start"} {
		t.Run(phase, func(t *testing.T) {
			database, path, task, attempt := p18Fixture(t)
			ctx := context.Background()
			base := &adapterRuntime{}
			var proxmox capacity.Runtime = base
			if phase == "create" {
				base.createErr = capacity.ErrUnknown
			} else {
				proxmox = &startUnknown{adapterRuntime: base}
			}
			teardown := &adapterReleaseOps{}
			adapter := p18RealCapacity(database, proxmox, teardown)
			claim, err := adapter.Create(ctx, ClaimRequest{TaskID: task.ID, AttemptID: attempt.ID})
			if !errors.Is(err, capacity.ErrUnknown) {
				t.Fatalf("setup: Create() = %v, want UNKNOWN", err)
			}
			stored, err := database.GetCapacityClaim(ctx, task.ID, attempt.ID)
			if err != nil || stored.State != store.CapacityUnknown {
				t.Fatalf("setup: durable claim=%+v err=%v, want UNKNOWN", stored, err)
			}
			if claim.ID == "" || claim.Generation == "" || claim.KubeNode == "" {
				t.Fatalf("setup: claim %+v lacks the identity that lets Release reach the state guard", claim)
			}
			if err := adapter.Release(ctx, claim); !errors.Is(err, ErrCapacityReleaseUnsafe) || len(teardown.order) != 0 {
				t.Fatalf("Release() of an UNKNOWN claim = %v with teardown %v; want ErrCapacityReleaseUnsafe and no teardown step", err, teardown.order)
			}
			if _, err := database.GetCapacityClaim(ctx, task.ID, attempt.ID); err != nil {
				t.Fatalf("refused release must keep the UNKNOWN ledger row: %v", err)
			}
			database = p18Reopen(t, database, path)
			adapter = p18RealCapacity(database, proxmox, teardown)
			if _, err := adapter.Create(ctx, ClaimRequest{TaskID: task.ID, AttemptID: attempt.ID}); !errors.Is(err, ErrCapacityUnknown) {
				t.Fatalf("Create() after restart = %v, want ErrCapacityUnknown", err)
			}
			wantStarts := 0
			if phase == "start" {
				wantStarts = 1
			}
			if base.createCalls != 1 || base.startCalls != wantStarts {
				t.Fatalf("worker creates=%d starts=%d after restart, want 1 and %d (UNKNOWN is never replayed)", base.createCalls, base.startCalls, wantStarts)
			}
		})
	}
}

// P18 cell C8/C13, duplicate completion with the REAL capacity adapter. The
// first Complete collects, records the completion and tears the worker down,
// which deletes the ledger row. A duplicate Complete (lost response, client
// retry) must return the identical durable completion, collect nothing and
// release nothing; it also must survive a Controller restart.
//
// KNOWN DEFECT P18-D9: ResultConsumer.Complete and releaseCompletedAttempt
// load the capacity claim before they look at the durable completion. After a
// successful real release the claim no longer exists, so the duplicate fails
// with "capacity claim not found". The fakes used by the earlier C8 test keep
// the claim and could not see it.
func TestP18DuplicateCompleteAfterRealReleaseReturnsTheDurableCompletion(t *testing.T) {
	p18KnownDefect(t, "P18-D9")
	for _, restart := range []bool{false, true} {
		name := "same process"
		if restart {
			name = "after restart"
		}
		t.Run(name, func(t *testing.T) {
			database, path, task, attempt := p18Fixture(t)
			ctx := context.Background()
			proxmox := &adapterRuntime{}
			kubernetes := &p18Runtime{}
			teardown := &adapterReleaseOps{}
			adapter := p18RealCapacity(database, proxmox, teardown)
			if _, err := New(adapter, k3s.New(kubernetes, database)).Dispatch(ctx, p18Request(task, attempt)); err != nil {
				t.Fatalf("setup: Dispatch() = %v", err)
			}
			p18Spec(t, database, task, attempt)
			input := CompletionInput{TaskID: task.ID, AttemptID: attempt.ID, Branch: "refs/heads/codex/" + task.ID + "/" + attempt.ID, ValidationCommand: []string{"go", "test"}}
			first, err := NewResultConsumer(database, k3s.New(kubernetes, database), adapter).Complete(ctx, input)
			if err != nil {
				t.Fatalf("setup: first Complete() = %v", err)
			}
			steps := len(teardown.order)
			if kubernetes.collects != 1 || steps == 0 {
				t.Fatalf("setup: collections=%d teardown steps=%d, want 1 collection and a full teardown", kubernetes.collects, steps)
			}
			var second store.CompletionRecord
			if restart {
				database = p18Reopen(t, database, path)
				adapter = p18RealCapacity(database, proxmox, teardown)
				_, second, err = NewResultConsumer(database, k3s.New(kubernetes, database), adapter).ObserveAndCompleteStored(ctx, task.ID, attempt.ID)
			} else {
				second, err = NewResultConsumer(database, k3s.New(kubernetes, database), adapter).Complete(ctx, input)
			}
			if err != nil || second != first {
				t.Fatalf("duplicate completion = %+v, err = %v; want the identical durable completion and no error (first=%+v)", second, err, first)
			}
			if kubernetes.collects != 1 || len(teardown.order) != steps {
				t.Fatalf("duplicate completion collections=%d teardown steps=%d, want 1 and %d: nothing may be collected or released twice", kubernetes.collects, len(teardown.order), steps)
			}
		})
	}
}
