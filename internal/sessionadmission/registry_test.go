package sessionadmission

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRegistrySharedEpochSlotIsNonblocking(t *testing.T) {
	registry := NewRegistry()
	lease, err := registry.TryAcquire("session", "epoch")
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	done := make(chan error, 1)
	go func() { _, err := registry.TryAcquire("session", "epoch"); done <- err }()
	select {
	case err := <-done:
		if !errors.Is(err, ErrBusy) {
			t.Fatalf("got %v, want busy", err)
		}
	case <-time.After(time.Second):
		t.Fatal("admission waited for slot instead of refusing")
	}
	other, err := registry.TryAcquire("session", "other-epoch")
	if err != nil {
		t.Fatal(err)
	}
	other.Release()
	lease.Release()
	next, err := registry.TryAcquire("session", "epoch")
	if err != nil {
		t.Fatal(err)
	}
	// A stale lease must not release its successor's slot.
	lease.Release()
	if _, err := registry.TryAcquire("session", "epoch"); !errors.Is(err, ErrBusy) {
		t.Fatalf("stale release freed successor: %v", err)
	}
	next.Release()
}

func TestRegistryPairKeysDoNotAlias(t *testing.T) {
	registry := NewRegistry()
	first, err := registry.TryAcquire("a/b", "c")
	if err != nil {
		t.Fatal(err)
	}
	defer first.Release()
	second, err := registry.TryAcquire("a", "b/c")
	if err != nil {
		t.Fatal(err)
	}
	defer second.Release()
	for _, ids := range [][2]string{{"", "e"}, {"s", ""}, {" s", "e"}, {"s", "e\x00"}} {
		if _, err := registry.TryAcquire(ids[0], ids[1]); !errors.Is(err, ErrInvalidKey) {
			t.Fatalf("invalid key %q: %v", ids, err)
		}
	}
}

func TestRegistryConcurrentCallersHaveOneWinner(t *testing.T) {
	registry := NewRegistry()
	var winners atomic.Int32
	var wg, attempted sync.WaitGroup
	start, release := make(chan struct{}), make(chan struct{})
	for i := 0; i < 32; i++ {
		wg.Add(1)
		attempted.Add(1)
		go func() {
			defer wg.Done()
			<-start
			lease, err := registry.TryAcquire("s", "e")
			attempted.Done()
			if err == nil {
				winners.Add(1)
				<-release
				lease.Release()
			} else if !errors.Is(err, ErrBusy) {
				t.Error(err)
			}
		}()
	}
	close(start)
	// Release only after all acquisition attempts have completed.
	attempted.Wait()
	close(release)
	wg.Wait()
	if winners.Load() != 1 {
		t.Fatalf("got %d winners", winners.Load())
	}
}

func TestRegistryOnlyAdmittedLeaseCanRelease(t *testing.T) {
	registry := NewRegistry()
	lease, err := registry.TryAcquire("s", "e")
	if err != nil {
		t.Fatal(err)
	}
	copy := *lease
	copy.Release()
	var empty Lease
	empty.Release()
	var missing *Lease
	missing.Release()
	if _, err := registry.TryAcquire("s", "e"); !errors.Is(err, ErrBusy) {
		t.Fatalf("unauthorized release: %v", err)
	}
	lease.Release()
	next, err := registry.TryAcquire("s", "e")
	if err != nil {
		t.Fatal(err)
	}
	defer next.Release()
	var absent *Registry
	if _, err := absent.TryAcquire("s", "e"); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("nil registry: %v", err)
	}
}
