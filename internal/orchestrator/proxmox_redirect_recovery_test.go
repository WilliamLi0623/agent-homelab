package orchestrator

import (
	"context"
	"errors"
	"github.com/WilliamLi0623/agent-homelab/internal/capacity"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestProxmoxRedirectRetainsDestroyIntentAcrossReopen(t *testing.T) {
	t.Parallel()
	for _, code := range []int{301, 302, 307, 308} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			// Native ledger + actual destroy/task-status client; preceding lifecycle
			// operations are scripted and perform no guest/network mutation.
			db, path, task, attempt := p18Fixture(t)
			manager := capacity.NewManager(&adapterRuntime{}, capacity.VMIDRange{Min: 3000, Max: 3899})
			config := CapacityAdapterConfig{TemplateVMID: 3900, Priority: 1, ReleaseOperations: &overlapOps{}}
			claim, err := NewCapacityAdapterWithConfig(db, manager, config).Create(context.Background(), ClaimRequest{TaskID: task.ID, AttemptID: attempt.ID})
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := db.EnsureReleaseProgress(context.Background(), store.ReleaseProgressRequest{TaskID: claim.TaskID, AttemptID: claim.AttemptID, VMID: claim.VMID, Generation: claim.Generation, KubeNode: claim.KubeNode}); err != nil {
				t.Fatal(err)
			}
			if err := db.UpdateReleaseProgress(context.Background(), claim.TaskID, claim.AttemptID, store.ReleaseStepVerifyStopped, store.ReleaseStateCompleted, ""); err != nil {
				t.Fatal(err)
			}
			deletes := 0
			var arrivals atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/redirected" {
					arrivals.Add(1)
					w.WriteHeader(403)
					return
				}
				if r.Method == http.MethodDelete {
					deletes++
					w.Header().Set("Location", "/redirected")
					w.WriteHeader(code)
					return
				}
				w.WriteHeader(403)
			}))
			defer server.Close()
			runtime := capacity.NewProxmoxRuntime(capacity.ProxmoxConfig{BaseURL: server.URL, Node: "pve-node", Range: capacity.VMIDRange{Min: 3000, Max: 3899}, Client: server.Client()})
			config.ReleaseOperations = &proxmoxDestroyOps{runtime: runtime}
			ctx := context.Background()
			firstErr := NewCapacityAdapterWithConfig(db, manager, config).Release(ctx, claim)
			before, perr := db.GetReleaseProgress(ctx, claim.TaskID, claim.AttemptID)
			handleBefore, herr := db.GetExecutionHandle(ctx, claim.AttemptID)
			claimBefore, cerr := db.GetCapacityClaim(ctx, claim.TaskID, claim.AttemptID)
			if firstErr == nil || perr != nil || herr != nil || cerr != nil || before.Step != store.ReleaseStepDestroy || before.State != store.ReleaseStateUnknown {
				t.Fatalf("malformed destroy freed claim: err=%v progress=%+v/%v handle=%v claim=%v", firstErr, before, perr, herr, cerr)
			}
			db = p18Reopen(t, db, path)
			secondErr := NewCapacityAdapterWithConfig(db, manager, config).Release(ctx, claim)
			after, perr := db.GetReleaseProgress(ctx, claim.TaskID, claim.AttemptID)
			handleAfter, herr := db.GetExecutionHandle(ctx, claim.AttemptID)
			claimAfter, cerr := db.GetCapacityClaim(ctx, claim.TaskID, claim.AttemptID)
			if secondErr == nil || perr != nil || herr != nil || cerr != nil || after != before || handleAfter != handleBefore || claimAfter != claimBefore || deletes != 1 || arrivals.Load() != 0 {
				t.Fatalf("restart changed intent: err=%v progress=%+v/%v handle=%v claim=%v deletes=%d", secondErr, after, perr, herr, cerr, deletes)
			}
			reserved, _, err := db.ClaimCapacity(ctx, store.CapacityClaimRequest{TaskID: "other", AttemptID: "other", Generation: "other", Priority: 1, VMID: claim.VMID})
			if !errors.Is(err, store.ErrCapacityClaimConflict) {
				t.Fatalf("VMID no longer reserved: %+v err=%v", reserved, err)
			}
		})
	}
}
