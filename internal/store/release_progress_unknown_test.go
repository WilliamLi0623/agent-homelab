package store

import (
	"context"
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// UNKNOWN is settled only through ReconcileReleaseObservation. The checkpoint
// API must not turn an unresolved step into a completed one, whatever step the
// caller names, or a later Release would skip the unresolved mutation.
func TestUpdateReleaseProgressCannotCompleteOrSkipPastUnknown(t *testing.T) {
	t.Parallel()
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

// An unresolved occurrence is bound to its exact step. A checkpoint may not
// replace it with another step, even one that is itself UNKNOWN: that would
// drop the original mutation without a settlement and hand its occurrence
// marker to a different step.
func TestUpdateReleaseProgressKeepsTheExactUnresolvedStep(t *testing.T) {
	t.Parallel()
	for _, target := range []string{ReleaseStepVerifyStopped, ReleaseStepDestroy, ReleaseStepDone} {
		t.Run(target, func(t *testing.T) {
			s := openCapacityTestStore(t)
			ctx := context.Background()
			if _, _, err := s.EnsureReleaseProgress(ctx, ReleaseProgressRequest{TaskID: "task", AttemptID: "attempt", VMID: 3010, Generation: "gen", KubeNode: "node"}); err != nil {
				t.Fatal(err)
			}
			if err := s.UpdateReleaseProgress(ctx, "task", "attempt", ReleaseStepStop, ReleaseStateUnknown, "external outcome unknown"); err != nil {
				t.Fatal(err)
			}
			before, err := s.GetReleaseProgress(ctx, "task", "attempt")
			if err != nil {
				t.Fatal(err)
			}
			err = s.UpdateReleaseProgress(ctx, "task", "attempt", target, ReleaseStateUnknown, "unknown later step")
			if !errors.Is(err, ErrReleaseProgressReconcile) {
				t.Fatalf("UpdateReleaseProgress(%s, UNKNOWN) from UNKNOWN STOP error = %v, want ErrReleaseProgressReconcile", target, err)
			}
			after, err := s.GetReleaseProgress(ctx, "task", "attempt")
			if err != nil {
				t.Fatal(err)
			}
			if after != before {
				t.Fatalf("progress changed by a refused update: before=%+v after=%+v", before, after)
			}
			audit := ReconcileAudit{Operator: "task-recovery-operator", Confirmation: "observed", EvidenceRef: "evidence-1"}
			if err := s.ReconcileReleaseObservation(ctx, "task", "attempt", 3010, "gen", "node", target, ReleaseResolutionObserved, "nonce-other-step", before.UpdatedAt, audit, "proof"); err == nil {
				t.Fatalf("a receipt for %s settled the unresolved STOP", target)
			}
		})
	}
}

// Re-recording the same unresolved step is idempotent and keeps its occurrence
// marker, so an observation prepared against it stays valid.
func TestUpdateReleaseProgressRepeatingTheUnresolvedStepKeepsItsOccurrence(t *testing.T) {
	t.Parallel()
	s := openCapacityTestStore(t)
	ctx := context.Background()
	if _, _, err := s.EnsureReleaseProgress(ctx, ReleaseProgressRequest{TaskID: "task", AttemptID: "attempt", VMID: 3010, Generation: "gen", KubeNode: "node"}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateReleaseProgress(ctx, "task", "attempt", ReleaseStepStop, ReleaseStateUnknown, "external outcome unknown"); err != nil {
		t.Fatal(err)
	}
	before, err := s.GetReleaseProgress(ctx, "task", "attempt")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateReleaseProgress(ctx, "task", "attempt", ReleaseStepStop, ReleaseStateUnknown, "unknown again"); err != nil {
		t.Fatal(err)
	}
	after, err := s.GetReleaseProgress(ctx, "task", "attempt")
	if err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("progress changed by repeating the unresolved step: before=%+v after=%+v", before, after)
	}
}

// An UNKNOWN mutation is settled only through the exact observation contract
// (step, occurrence marker, single-use nonce, audit). No other exported Store
// method may reopen a release step from a proof string.
func TestReleaseProgressHasOnlyTheObservationReconciliationPath(t *testing.T) {
	t.Parallel()
	storeType := reflect.TypeOf(&Store{})
	var reconcilers []string
	for i := 0; i < storeType.NumMethod(); i++ {
		if name := storeType.Method(i).Name; strings.HasPrefix(name, "ReconcileRelease") {
			reconcilers = append(reconcilers, name)
		}
	}
	sort.Strings(reconcilers)
	if len(reconcilers) != 1 || reconcilers[0] != "ReconcileReleaseObservation" {
		t.Fatalf("release reconciliation methods = %v, want only ReconcileReleaseObservation", reconcilers)
	}
}

func TestUnknownMutationSettlesOnlyThroughAnObservedEffect(t *testing.T) {
	t.Parallel()
	for _, step := range []string{ReleaseStepCordon, ReleaseStepDrain, ReleaseStepRemoveNode, ReleaseStepStop, ReleaseStepDestroy} {
		t.Run(step, func(t *testing.T) {
			s := openCapacityTestStore(t)
			ctx := context.Background()
			unknownReleaseFixtureAt(t, s, step)
			before, err := s.GetReleaseProgress(ctx, "task", "attempt")
			if err != nil {
				t.Fatal(err)
			}
			audit := ReconcileAudit{Operator: "task-recovery-operator", Confirmation: "observed", EvidenceRef: "evidence-1"}
			// An absent effect is not a settlement of a mutation: it stays UNKNOWN.
			if err := s.ReconcileReleaseObservation(ctx, "task", "attempt", 3010, "gen", "node", step, ReleaseResolutionAbsent, "nonce-absent-"+step, before.UpdatedAt, audit, "proof"); !errors.Is(err, ErrReleaseProgressReconcile) {
				t.Fatalf("absent-effect settlement error = %v, want ErrReleaseProgressReconcile", err)
			}
			if err := s.ReconcileReleaseObservation(ctx, "task", "attempt", 3010, "gen", "node", step, ReleaseResolutionObserved, "nonce-observed-"+step, before.UpdatedAt, audit, "proof"); err != nil {
				t.Fatalf("observed-effect settlement: %v", err)
			}
			got, err := s.GetReleaseProgress(ctx, "task", "attempt")
			if err != nil || got.Step != step || got.State != ReleaseStateCompleted {
				t.Fatalf("settled progress = %+v, %v; want %s/COMPLETED", got, err, step)
			}
		})
	}
}
