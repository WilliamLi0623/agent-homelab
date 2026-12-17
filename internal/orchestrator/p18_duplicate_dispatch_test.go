package orchestrator

import (
	"context"
	"errors"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/capacity"
	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// P18 cell (c) duplicate dispatch / lost dispatch response: the same attempt
// dispatched twice must reach the K3s runtime once and keep one capacity claim.
func TestP18DuplicateDispatchSubmitsOneJobAndKeepsTheClaim(t *testing.T) {
	t.Parallel()
	database, _, task, attempt := p18Fixture(t)
	capacity := &fakeCapacity{}
	runtime := &p18Runtime{}
	broker := New(capacity, k3s.New(runtime, database))
	first, err := broker.Dispatch(context.Background(), p18Request(task, attempt))
	if err != nil {
		t.Fatal(err)
	}
	second, err := broker.Dispatch(context.Background(), p18Request(task, attempt))
	if err != nil {
		t.Fatalf("duplicate Dispatch() error = %v", err)
	}
	if runtime.created != 1 || first.Job.ID != second.Job.ID || len(capacity.released) != 0 {
		t.Fatalf("runtime creates=%d first=%q second=%q released=%v; want one submission, same job, no release", runtime.created, first.Job.ID, second.Job.ID, capacity.released)
	}
}

// P18 cell (c) retry while UNKNOWN: a Job create whose outcome is unknown may
// be running. A repeated dispatch must neither resubmit nor release the
// capacity claim that hosts that possibly running Job.
//
// KNOWN DEFECT P18-D2: Broker.Dispatch only guards k3s.ErrUnknown, but the
// executor answers the repeated dispatch with k3s.ErrUnknownUnresolved, which
// falls into the generic-error branch and releases the claim.
func TestP18RedispatchWhileCreateIsUnknownNeitherResubmitsNorReleasesClaim(t *testing.T) {
	t.Parallel()
	p18KnownDefect(t, "P18-D2")
	database, _, task, attempt := p18Fixture(t)
	capacity := &fakeCapacity{}
	runtime := &p18Runtime{createErr: k3s.ErrUnknown}
	broker := New(capacity, k3s.New(runtime, database))
	if _, err := broker.Dispatch(context.Background(), p18Request(task, attempt)); !errors.Is(err, k3s.ErrUnknown) {
		t.Fatalf("first Dispatch() error = %v, want ErrUnknown", err)
	}
	if _, err := broker.Dispatch(context.Background(), p18Request(task, attempt)); err == nil {
		t.Fatal("second Dispatch() succeeded while the first create is UNKNOWN")
	}
	if runtime.created != 1 {
		t.Fatalf("runtime creates = %d, want 1 (UNKNOWN is never replayed)", runtime.created)
	}
	if len(capacity.released) != 0 {
		t.Fatalf("capacity released = %v; the claim hosting a possibly running Job must be kept", capacity.released)
	}
}

// P18 cell (c) definite create failure: a rejected (non-UNKNOWN) create
// releases the claim exactly once and records no handle, so a later dispatch
// is a fresh submission rather than a replay of a known-failed one.
func TestP18DefiniteCreateFailureReleasesClaimOnceAndAllowsFreshDispatch(t *testing.T) {
	t.Parallel()
	database, _, task, attempt := p18Fixture(t)
	capacity := &fakeCapacity{}
	runtime := &p18Runtime{createErr: k3s.ErrRejected}
	broker := New(capacity, k3s.New(runtime, database))
	if _, err := broker.Dispatch(context.Background(), p18Request(task, attempt)); err == nil {
		t.Fatal("Dispatch() succeeded on a rejected create")
	}
	if len(capacity.released) != 1 {
		t.Fatalf("released = %v, want exactly one release", capacity.released)
	}
	runtime.createErr = nil
	if _, err := broker.Dispatch(context.Background(), p18Request(task, attempt)); err != nil {
		t.Fatalf("fresh Dispatch() after definite failure = %v", err)
	}
	if runtime.created != 2 {
		t.Fatalf("runtime creates = %d, want 2 (one rejected, one accepted)", runtime.created)
	}
}

// P18 cell C18 (rejection -> cleanup -> re-dispatch, release lineage): a
// rejected Job create releases the first worker (full teardown, release
// progress DONE). Release progress is keyed by (task, attempt) and the
// deterministic generation and lowest free VMID would give a second worker the
// same identity, so its release could be mistaken for the first one's
// (formerly known defect P18-D8: the second claim was deleted without
// teardown). Re-dispatching a released attempt is therefore refused before any
// second worker is claimed or created; a new attempt is required.
func TestP18RedispatchAfterRejectedCreateClaimsNoSecondWorker(t *testing.T) {
	t.Parallel()
	database, _, task, attempt := p18Fixture(t)
	proxmox := &adapterRuntime{}
	teardown := &adapterReleaseOps{}
	adapter := NewCapacityAdapterWithConfig(database, capacity.NewManager(proxmox, capacity.VMIDRange{Min: 3000, Max: 3899}), CapacityAdapterConfig{TemplateVMID: 3900, Priority: 1, ReleaseOperations: teardown})
	kubernetes := &p18Runtime{createErr: k3s.ErrRejected}
	broker := New(adapter, k3s.New(kubernetes, database))
	if _, err := broker.Dispatch(context.Background(), p18Request(task, attempt)); !errors.Is(err, k3s.ErrRejected) {
		t.Fatalf("setup: Dispatch() = %v, want the definite create refusal", err)
	}
	firstTeardown := len(teardown.order)
	if proxmox.createCalls != 1 || firstTeardown == 0 || kubernetes.created != 1 {
		t.Fatalf("setup: worker creates=%d teardown steps=%d job creates=%d, want one worker created and torn down", proxmox.createCalls, firstTeardown, kubernetes.created)
	}
	if _, err := database.GetCapacityClaim(context.Background(), task.ID, attempt.ID); !errors.Is(err, store.ErrCapacityClaimNotFound) {
		t.Fatalf("setup: first claim not released: %v", err)
	}
	kubernetes.createErr = nil
	if _, err := broker.Dispatch(context.Background(), p18Request(task, attempt)); !errors.Is(err, store.ErrCapacityAttemptReleased) {
		t.Fatalf("re-dispatch of a released attempt = %v, want ErrCapacityAttemptReleased", err)
	}
	if proxmox.createCalls != 1 || proxmox.startCalls != 1 || kubernetes.created != 1 || len(teardown.order) != firstTeardown {
		t.Fatalf("re-dispatch reached the platform: worker creates=%d starts=%d job creates=%d teardown=%v", proxmox.createCalls, proxmox.startCalls, kubernetes.created, teardown.order)
	}
	if _, err := database.GetCapacityClaim(context.Background(), task.ID, attempt.ID); !errors.Is(err, store.ErrCapacityClaimNotFound) {
		t.Fatalf("refused re-dispatch left a claim: %v", err)
	}
}
