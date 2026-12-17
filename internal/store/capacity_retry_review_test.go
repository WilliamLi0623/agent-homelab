package store_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/capacity"
	"github.com/WilliamLi0623/agent-homelab/internal/orchestrator"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

type reviewCapacityRuntime struct {
	calls   []string
	mode    string
	creates int
}

func (r *reviewCapacityRuntime) call(name string, vmid int) {
	r.calls = append(r.calls, fmt.Sprintf("%s:%d", name, vmid))
}
func (r *reviewCapacityRuntime) Create(_ context.Context, q capacity.CreateRequest) (capacity.Node, error) {
	r.call("create", q.VMID)
	r.creates++
	if r.creates == 1 {
		switch r.mode {
		case "collision":
			return capacity.Node{}, capacity.ErrVMIDOccupied
		case "refusal":
			return capacity.Node{}, capacity.ErrRejected
		case "unknown":
			return capacity.Node{}, capacity.ErrUnknown
		}
	}
	return capacity.Node{VMID: q.VMID, Generation: q.Generation, TaskID: q.TaskID, State: capacity.NodeCreating}, nil
}
func (r *reviewCapacityRuntime) Observe(_ context.Context, vmid int) (capacity.Node, error) {
	r.call("observe", vmid)
	if r.mode == "occupied" && vmid == 3000 {
		return capacity.Node{VMID: vmid, State: capacity.NodeStopped}, nil
	}
	return capacity.Node{}, capacity.ErrNotFound
}
func (r *reviewCapacityRuntime) Start(_ context.Context, vmid int) error {
	r.call("start", vmid)
	return nil
}
func (r *reviewCapacityRuntime) Join(_ context.Context, vmid int) error {
	r.call("join", vmid)
	return nil
}
func (r *reviewCapacityRuntime) Stop(_ context.Context, vmid int) error {
	r.call("stop", vmid)
	return nil
}
func (r *reviewCapacityRuntime) Destroy(_ context.Context, vmid int) error {
	r.call("destroy", vmid)
	return nil
}

func TestReviewCapacityRetryAfterDefiniteRefusal(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"occupied", "collision", "refusal", "unknown", "success"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			path := filepath.Join(t.TempDir(), "capacity.sqlite")
			db, err := store.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			runtime := &reviewCapacityRuntime{mode: mode}
			adapter := orchestrator.NewCapacityAdapter(db, capacity.NewManager(runtime, capacity.VMIDRange{Min: 3000, Max: 3899}), 3900)
			request := orchestrator.CapacityClaimRequest{TaskID: "review-task", AttemptID: "review-attempt", Generation: "generation", Priority: 1}
			claim, err := adapter.Claim(ctx, request)
			if mode == "refusal" || mode == "unknown" {
				want := capacity.ErrRejected
				if mode == "unknown" {
					want = capacity.ErrUnknown
				}
				if !errors.Is(err, want) {
					t.Fatalf("initial claim: %v", err)
				}
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
				db, err = store.Open(path)
				if err != nil {
					t.Fatal(err)
				}
				adapter = orchestrator.NewCapacityAdapter(db, capacity.NewManager(runtime, capacity.VMIDRange{Min: 3000, Max: 3899}), 3900)
				claim, err = adapter.Claim(ctx, request)
			}
			want := []string{"observe:3000", "create:3000", "start:3000"}
			vmid := 3000
			switch mode {
			case "occupied":
				want = []string{"observe:3000", "observe:3001", "create:3001", "start:3001"}
				vmid = 3001
			case "collision":
				want = []string{"observe:3000", "create:3000", "observe:3001", "create:3001", "start:3001"}
				vmid = 3001
			case "refusal":
				want = []string{"observe:3000", "create:3000", "observe:3000", "create:3000", "start:3000"}
			case "unknown":
				want = []string{"observe:3000", "create:3000"}
			}
			if mode == "unknown" {
				if !errors.Is(err, orchestrator.ErrCapacityUnknown) || claim.State != store.CapacityUnknown {
					t.Errorf("UNKNOWN replay escaped: %v", err)
				}
			} else if err != nil || claim.VMID != vmid {
				t.Errorf("retry did not claim expected target: vmid=%d err=%v", claim.VMID, err)
			}
			if !reflect.DeepEqual(runtime.calls, want) {
				t.Errorf("platform calls=%v want=%v", runtime.calls, want)
			}
		})
	}
}
