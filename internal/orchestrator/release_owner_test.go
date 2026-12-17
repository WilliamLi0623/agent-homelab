package orchestrator

import (
	"context"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestFreshNativeSameAdapterLoserCannotEraseLiveOwner(t *testing.T) {
	t.Parallel()
	ops := &overlapOps{holdOn: "stop", entered: make(chan struct{}, 2), release: make(chan struct{})}
	db, manager, config, claim := overlapFixture(t, store.ReleaseStepVerifyIdentity, ops)
	a := NewCapacityAdapterWithConfig(db, manager, config)
	var arrived sync.WaitGroup
	arrived.Add(2)
	var n atomic.Int32
	proceed := make(chan struct{})
	a.beforeReleaseIntent = func() {
		arrived.Done()
		arrived.Wait()
		if n.Add(1) > 1 {
			<-proceed
		}
	}
	results := make(chan error, 2)
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(ops.release) })
	for i := 0; i < 2; i++ {
		go func() { results <- a.Release(context.Background(), claim) }()
	}
	select {
	case <-ops.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("owner did not enter STOP")
	}
	close(proceed)
	select {
	case err := <-results:
		if err == nil {
			t.Fatal("contender unexpectedly succeeded")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("contender did not lose admission")
	}
	third := a.Release(context.Background(), claim)
	progress, err := db.GetReleaseProgress(context.Background(), claim.TaskID, claim.AttemptID)
	releaseOnce.Do(func() { close(ops.release) })
	var ownerErr error
	select {
	case ownerErr = <-results:
	case <-time.After(10 * time.Second):
		t.Fatal("owner did not finish")
	}
	if err != nil || progress.State != store.ReleaseStateRunning || ownerErr != nil {
		t.Fatalf("loser erased the live owner: third=%v progress=%s/%s read=%v owner=%v STOPs=%d", third, progress.Step, progress.State, err, ownerErr, ops.count("stop"))
	}
}
