package store

import (
	"context"
	"errors"
	"testing"
)

// UNKNOWN is settled only through ReconcileReleaseObservation. The checkpoint
// API must not turn an unresolved step into a completed one, whatever step the
// caller names, or a later Release would skip the unresolved mutation.
func TestUpdateReleaseProgressCannotCompleteOrSkipPastUnknown(t *testing.T) {
	for _, target := range []struct {
		name, step string
	}{
		{"same_step", ReleaseStepStop},
		{"next_step", ReleaseStepVerifyStopped},
		{"skipped_steps", ReleaseStepDestroy},
		{"done", ReleaseStepDone},
	} {
		t.Run(target.name, func(t *testing.T) {
			s := openCapacityTestStore(t)
			ctx := context.Background()
			if _, _, err := s.EnsureReleaseProgress(ctx, ReleaseProgressRequest{TaskID: "task", AttemptID: "attempt", VMID: 3010, Generation: "gen", KubeNode: "node"}); err != nil {
				t.Fatal(err)
			}
			if err := s.UpdateReleaseProgress(ctx, "task", "attempt", ReleaseStepStop, ReleaseStateUnknown, "external outcome unknown"); err != nil {
				t.Fatal(err)
			}
			err := s.UpdateReleaseProgress(ctx, "task", "attempt", target.step, ReleaseStateCompleted, "")
			if !errors.Is(err, ErrReleaseProgressReconcile) {
				t.Fatalf("UpdateReleaseProgress(%s, COMPLETED) from UNKNOWN STOP error = %v, want ErrReleaseProgressReconcile", target.step, err)
			}
			got, err := s.GetReleaseProgress(ctx, "task", "attempt")
			if err != nil {
				t.Fatal(err)
			}
			if got.Step != ReleaseStepStop || got.State != ReleaseStateUnknown {
				t.Fatalf("progress after refused checkpoint = %s/%s, want STOP/UNKNOWN", got.Step, got.State)
			}
		})
	}
}
