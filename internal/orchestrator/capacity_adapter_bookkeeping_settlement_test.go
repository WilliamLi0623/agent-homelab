package orchestrator

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/capacity"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// An operator's DONE assertion must never let the real adapter delete a
// durable claim without running any release operation.
func TestBookkeepingDoneObservationCannotReleaseClaim(t *testing.T) {
	t.Parallel()
	for _, step := range []string{store.ReleaseStepDone, store.ReleaseStepNone} {
		for _, resolution := range []string{store.ReleaseResolutionObserved, store.ReleaseResolutionAbsent} {
			t.Run(step+"/"+resolution, func(t *testing.T) {
				database, err := store.Open(filepath.Join(t.TempDir(), "capacity.sqlite"))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = database.Close() })
				ops := &adapterReleaseOps{}
				adapter := NewCapacityAdapterWithConfig(database, capacity.NewManager(&adapterRuntime{}, capacity.VMIDRange{Min: 3000, Max: 3899}), CapacityAdapterConfig{TemplateVMID: 3900, Priority: 1, ReleaseOperations: ops})
				claim, err := adapter.Create(context.Background(), ClaimRequest{TaskID: "task", AttemptID: "attempt"})
				if err != nil {
					t.Fatal(err)
				}
				ctx := context.Background()
				if _, _, err := database.EnsureReleaseProgress(ctx, store.ReleaseProgressRequest{TaskID: claim.TaskID, AttemptID: claim.AttemptID, VMID: claim.VMID, Generation: claim.Generation, KubeNode: claim.KubeNode}); err != nil {
					t.Fatal(err)
				}
				if err := database.UpdateReleaseProgress(ctx, claim.TaskID, claim.AttemptID, step, store.ReleaseStateUnknown, "unknown bookkeeping row"); err != nil {
					t.Fatal(err)
				}
				progress, err := database.GetReleaseProgress(ctx, claim.TaskID, claim.AttemptID)
				if err != nil {
					t.Fatal(err)
				}
				observation := store.ReleaseObservation{Proof: "caller observes bookkeeping", ExpectedStep: step, Resolution: resolution, Nonce: "bookkeeping-" + step + resolution, ExpectedUpdatedAt: progress.UpdatedAt, Audit: store.ReconcileAudit{Operator: "test", Confirmation: "confirmed", EvidenceRef: "fixture"}}
				if err := adapter.ReconcileRelease(ctx, claim, observation); err == nil {
					t.Fatal("adapter accepted a bookkeeping settlement")
				}
				if err := adapter.Release(ctx, claim); err == nil {
					t.Fatal("release succeeded over an unresolved UNKNOWN bookkeeping row")
				}
				if _, err := database.GetCapacityClaim(ctx, claim.TaskID, claim.AttemptID); errors.Is(err, store.ErrCapacityClaimNotFound) || err != nil {
					t.Fatalf("durable claim lost: %v", err)
				}
				if len(ops.order) != 0 {
					t.Fatalf("release operations ran: %v", ops.order)
				}
				after, err := database.GetReleaseProgress(ctx, claim.TaskID, claim.AttemptID)
				if err != nil || after != progress {
					t.Fatalf("progress changed: %+v -> %+v (%v)", progress, after, err)
				}
			})
		}
	}
}
