package orchestrator

import (
	"context"
	"errors"
	"testing"

	"github.com/WilliamLi0623/codex-homelab/internal/executor/k3s"
)

// P18 cell (c) duplicate dispatch / lost dispatch response: the same attempt
// dispatched twice must reach the K3s runtime once and keep one capacity claim.
func TestP18DuplicateDispatchSubmitsOneJobAndKeepsTheClaim(t *testing.T) {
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
	database, _, task, attempt := p18Fixture(t)
	capacity := &fakeCapacity{}
	runtime := &p18Runtime{createErr: errors.New("admission rejected")}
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
