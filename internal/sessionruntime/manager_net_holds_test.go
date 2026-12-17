package sessionruntime

import (
	"context"
	"database/sql"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
	"path/filepath"
	"testing"
	"time"
)

func insertHistoricalNetHold(t *testing.T, path string, vmid int) {
	t.Helper()
	s, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Now().UTC()
	if err := s.CreateSession(ctx, store.Session{ID: "historical-session", Title: "historical", State: "DELETED", PreferredBackend: "codex-a", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateSessionEpoch(ctx, store.SessionEpoch{ID: "historical-epoch", SessionID: "historical-session", Sequence: 1, Backend: "codex-a", IdentityID: "historical-identity", State: "STOPPED", StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateSessionRuntimeBinding(ctx, store.SessionRuntimeBinding{ID: "historical-binding", SessionID: "historical-session", EpochID: "historical-epoch", VMID: vmid, Generation: "historical-generation", State: "ALLOCATING", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	db, err := sql.Open("sqlite", path+"?_pragma=foreign_keys%3d1")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE session_runtime_bindings SET state='DELETED',pending_operation='',revision=revision+1 WHERE id='historical-binding'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO session_runtime_binding_history(runtime_binding_id,session_id,epoch_id,vmid,generation,final_state,created_at,deleted_at) VALUES('historical-binding','historical-session','historical-epoch',?,'historical-generation','DELETED',?,?)`, vmid, now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO session_net_holds(runtime_binding_id,generation,seq,vmid) VALUES('historical-binding','historical-generation',?,?)`, vmid, vmid); err != nil {
		t.Fatal(err)
	}
}

func TestCreateSkipsHistoricalNetHoldBeforeRemoteProbe(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "holds.sqlite")
	runtime := &fakeRuntime{available: true}
	_, manager := setupManagerAt(t, path, runtime)
	insertHistoricalNetHold(t, path, 4000)
	got, err := manager.Create(context.Background(), CreateRequest{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"})
	if err != nil || got.VMID != 4001 || got.State != "READY" {
		t.Fatalf("create=%+v %v", got, err)
	}
	for _, vmid := range runtime.availableCalls {
		if vmid == 4000 {
			t.Fatal("held VMID reached remote probe")
		}
	}
}

func TestCreateHoldArrivingDuringRemoteProbeIsReservedConflict(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "holds.sqlite")
	runtime := &fakeRuntime{available: true}
	db, manager := setupManagerAt(t, path, runtime)
	raced := &holdArrivalRuntime{fakeRuntime: runtime, onProbe: func(vmid int) {
		if vmid == 4000 {
			insertHistoricalNetHold(t, path, vmid)
		}
	}}
	manager.runtime = raced
	manager.mutations = raced
	got, err := manager.Create(context.Background(), CreateRequest{ID: "binding-a", SessionID: "session-a", EpochID: "epoch-a", Generation: "gen-1"})
	if err != nil || got.VMID != 4001 {
		t.Fatalf("hold race=%+v %v", got, err)
	}
	if _, err := db.GetSessionRuntimeBindingByVMID(context.Background(), 4000); err != store.ErrSessionRuntimeBindingNotFound {
		t.Fatal("raced held VMID was reserved")
	}
}

type holdArrivalRuntime struct {
	*fakeRuntime
	onProbe func(int)
}

func (r *holdArrivalRuntime) TargetAvailable(ctx context.Context, vmid int) (bool, error) {
	if r.onProbe != nil {
		r.onProbe(vmid)
	}
	return r.fakeRuntime.TargetAvailable(ctx, vmid)
}

func TestReplacementSkipsHistoricalNetHoldBeforeRemoteProbe(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "holds.sqlite")
	runtime := &fakeRuntime{available: true}
	_, manager := setupManagerAt(t, path, runtime)
	createReadyRuntime(t, manager)
	insertHistoricalNetHold(t, path, 4001)
	runtime.availableCalls = nil
	got, err := manager.Replace(context.Background(), "session-a", "epoch-a", "gen-2")
	if err != nil || got.VMID != 4002 || got.State != "READY" {
		t.Fatalf("replace=%+v %v", got, err)
	}
	for _, vmid := range runtime.availableCalls {
		if vmid == 4001 {
			t.Fatal("held replacement target reached remote probe")
		}
	}
}

func TestReplacementHoldArrivingDuringRemoteProbeIsReservedConflict(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "holds.sqlite")
	runtime := &fakeRuntime{available: true}
	_, manager := setupManagerAt(t, path, runtime)
	createReadyRuntime(t, manager)
	raced := &holdArrivalRuntime{fakeRuntime: runtime, onProbe: func(vmid int) {
		if vmid == 4001 {
			insertHistoricalNetHold(t, path, vmid)
		}
	}}
	manager.runtime, manager.mutations = raced, raced
	got, err := manager.Replace(context.Background(), "session-a", "epoch-a", "gen-2")
	if err != nil || got.VMID != 4002 || got.State != "READY" {
		t.Fatalf("replacement hold race: %+v %v", got, err)
	}
}
