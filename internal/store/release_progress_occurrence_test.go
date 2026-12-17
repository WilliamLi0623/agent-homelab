package store

import (
	"context"
	"errors"
	"testing"
)

func occurrenceFixture(t *testing.T) (*Store, ReleaseOccurrence) {
	t.Helper()
	s := newTestStore(t)
	progress, _, err := s.EnsureReleaseProgress(context.Background(), ReleaseProgressRequest{TaskID: "t", AttemptID: "a", VMID: 3000, Generation: "gen", KubeNode: "node"})
	if err != nil {
		t.Fatal(err)
	}
	return s, progress.Occurrence()
}

func TestAdvanceReleaseProgressIsConditionalOnTheObservedOccurrence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, observed := occurrenceFixture(t)
	// Two callers observed the same occurrence: only one write is admitted.
	first, err := s.AdvanceReleaseProgress(ctx, "t", "a", observed, ReleaseStepCordon, ReleaseStateRunning, "")
	if err != nil {
		t.Fatal(err)
	}
	if first == observed || first.UpdatedAt == observed.UpdatedAt {
		t.Fatalf("the written occurrence %+v is indistinguishable from the observed one %+v", first, observed)
	}
	if _, err := s.AdvanceReleaseProgress(ctx, "t", "a", observed, ReleaseStepCordon, ReleaseStateRunning, ""); !errors.Is(err, ErrReleaseProgressConflict) {
		t.Fatalf("second write from the same observation = %v, want ErrReleaseProgressConflict", err)
	}
	// The owner continues from the occurrence it was returned.
	second, err := s.AdvanceReleaseProgress(ctx, "t", "a", first, ReleaseStepCordon, ReleaseStateCompleted, "")
	if err != nil {
		t.Fatalf("owner outcome write: %v", err)
	}
	// An owner's older token cannot write once the row moved on, even to a
	// state the row already holds.
	if _, err := s.AdvanceReleaseProgress(ctx, "t", "a", first, ReleaseStepCordon, ReleaseStateCompleted, ""); !errors.Is(err, ErrReleaseProgressConflict) {
		t.Fatalf("stale owner token = %v, want ErrReleaseProgressConflict", err)
	}
	progress, err := s.GetReleaseProgress(ctx, "t", "a")
	if err != nil {
		t.Fatal(err)
	}
	if progress.Occurrence() != second {
		t.Fatalf("durable occurrence %+v, want the owner's last write %+v", progress.Occurrence(), second)
	}
}

func TestAdvanceReleaseProgressStillRefusesWhatUpdateRefuses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, observed := occurrenceFixture(t)
	running, err := s.AdvanceReleaseProgress(ctx, "t", "a", observed, ReleaseStepStop, ReleaseStateRunning, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AdvanceReleaseProgress(ctx, "t", "a", running, ReleaseStepDrain, ReleaseStateRunning, ""); !errors.Is(err, ErrReleaseProgressRegress) {
		t.Fatalf("backward step = %v, want ErrReleaseProgressRegress", err)
	}
	unknown, err := s.AdvanceReleaseProgress(ctx, "t", "a", running, ReleaseStepStop, ReleaseStateUnknown, "lost")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AdvanceReleaseProgress(ctx, "t", "a", unknown, ReleaseStepStop, ReleaseStateCompleted, ""); !errors.Is(err, ErrReleaseProgressReconcile) {
		t.Fatalf("completing an UNKNOWN step by checkpoint = %v, want ErrReleaseProgressReconcile", err)
	}
	// Repeating the unresolved step returns the very same occurrence.
	again, err := s.AdvanceReleaseProgress(ctx, "t", "a", unknown, ReleaseStepStop, ReleaseStateUnknown, "lost again")
	if err != nil || again != unknown {
		t.Fatalf("repeated UNKNOWN = %+v, %v; want the unchanged occurrence %+v", again, err, unknown)
	}
}
