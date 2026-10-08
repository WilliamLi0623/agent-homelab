package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/WilliamLi0623/codex-homelab/internal/domain"
)

func TestReleaseProgressIsIdempotentAndPreservesIdentity(t *testing.T) {
	s := openCapacityTestStore(t)
	request := ReleaseProgressRequest{TaskID: "task", AttemptID: "attempt", VMID: 3010, Generation: "gen-1", KubeNode: "node-3010"}
	first, created, err := s.EnsureReleaseProgress(context.Background(), request)
	if err != nil || !created || first.Step != ReleaseStepNone || first.State != ReleaseStatePending {
		t.Fatalf("first EnsureReleaseProgress() = (%+v, %t, %v)", first, created, err)
	}
	second, created, err := s.EnsureReleaseProgress(context.Background(), request)
	if err != nil || created || second.ID != first.ID {
		t.Fatalf("second EnsureReleaseProgress() = (%+v, %t, %v)", second, created, err)
	}
	request.Generation = "other"
	if _, _, err := s.EnsureReleaseProgress(context.Background(), request); !errors.Is(err, ErrReleaseProgressConflict) {
		t.Fatalf("conflict error = %v", err)
	}
}

func TestReleaseProgressDoesNotRegressAndPersistsUnknown(t *testing.T) {
	s := openCapacityTestStore(t)
	_, _, err := s.EnsureReleaseProgress(context.Background(), ReleaseProgressRequest{TaskID: "task", AttemptID: "attempt", VMID: 3010, Generation: "gen", KubeNode: "node"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateReleaseProgress(context.Background(), "task", "attempt", ReleaseStepDrain, ReleaseStateRunning, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateReleaseProgress(context.Background(), "task", "attempt", ReleaseStepDrain, ReleaseStateUnknown, "transport outcome unavailable"); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetReleaseProgress(context.Background(), "task", "attempt")
	if err != nil || got.State != ReleaseStateUnknown || got.ErrorSummary != "transport outcome unavailable" {
		t.Fatalf("stored progress = (%+v, %v)", got, err)
	}
	if err := s.UpdateReleaseProgress(context.Background(), "task", "attempt", ReleaseStepCordon, ReleaseStatePending, ""); !errors.Is(err, ErrReleaseProgressRegress) {
		t.Fatalf("regression error = %v", err)
	}
	if err := s.ReconcileReleaseProgress(context.Background(), ReleaseProgressRequest{TaskID: "task", AttemptID: "attempt", VMID: 3010, Generation: "gen", KubeNode: "node"}, "verified node still present"); err != nil {
		t.Fatalf("reconcile = %v", err)
	}
	got, err = s.GetReleaseProgress(context.Background(), "task", "attempt")
	if err != nil || got.State != ReleaseStatePending || got.Step != ReleaseStepDrain {
		t.Fatalf("reconciled progress = (%+v, %v)", got, err)
	}
}

func TestReleaseProgressRejectsUnsafeInputs(t *testing.T) {
	s := openCapacityTestStore(t)
	for _, request := range []ReleaseProgressRequest{{AttemptID: "a", VMID: 3010, Generation: "g", KubeNode: "n"}, {TaskID: "t", AttemptID: "a", VMID: 220, Generation: "g", KubeNode: "n"}} {
		if _, _, err := s.EnsureReleaseProgress(context.Background(), request); !errors.Is(err, ErrReleaseProgressInvalid) {
			t.Fatalf("request %+v error = %v", request, err)
		}
	}
}

func unknownReleaseFixture(t *testing.T, s *Store) {
	t.Helper()
	ctx := context.Background()
	if _, _, err := s.CreateTask(ctx, domain.NewTask("task", "owner/repository", "main", "objective", "idempotency-task")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.EnsureReleaseProgress(ctx, ReleaseProgressRequest{TaskID: "task", AttemptID: "attempt", VMID: 3010, Generation: "gen", KubeNode: "node"}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateReleaseProgress(ctx, "task", "attempt", ReleaseStepCordon, ReleaseStateUnknown, "external outcome unknown"); err != nil {
		t.Fatal(err)
	}
}

func TestReconcileReleaseObservationBindsStepAndAudit(t *testing.T) {
	s := openCapacityTestStore(t)
	unknownReleaseFixture(t, s)
	audit := ReconcileAudit{Operator: "task-recovery-operator", Confirmation: "observed cordon fence", EvidenceRef: "evidence-1"}
	if err := s.ReconcileReleaseObservation(context.Background(), "task", "attempt", 3010, "gen", "node", ReleaseStepCordon, ReleaseResolutionAbsent, "n-"+t.Name(), audit, "cordon fence holds"); err != nil {
		t.Fatalf("reconcile observation: %v", err)
	}
	got, err := s.GetReleaseProgress(context.Background(), "task", "attempt")
	if err != nil {
		t.Fatal(err)
	}
	if got.State != ReleaseStatePending || got.Step != ReleaseStepCordon {
		t.Fatalf("progress = %+v; want PENDING at CORDON, sequence preserved", got)
	}
	for _, want := range []string{"cordon fence holds", "task-recovery-operator", "observed cordon fence", "evidence-1"} {
		if !strings.Contains(got.ErrorSummary, want) {
			t.Fatalf("audit summary %q misses %q", got.ErrorSummary, want)
		}
	}
	events, err := s.ListTaskEvents(context.Background(), "task")
	if err != nil || len(events) == 0 {
		t.Fatalf("events = %+v, %v", events, err)
	}
	last := events[len(events)-1]
	if last.Type != "release.reconciled" {
		t.Fatalf("last event = %q, want release.reconciled", last.Type)
	}
	for _, want := range []string{"CORDON", "PENDING", "effect_absent", "cordon fence holds", "task-recovery-operator", "observed cordon fence", "evidence-1", "3010", "gen", "node"} {
		if !strings.Contains(last.Payload, want) {
			t.Fatalf("release audit %q misses %q", last.Payload, want)
		}
	}
}

func TestReconcileReleaseObservationCompletesObservedEffect(t *testing.T) {
	s := openCapacityTestStore(t)
	unknownReleaseFixture(t, s)
	audit := ReconcileAudit{Operator: "task-recovery-operator", Confirmation: "guest verified stopped", EvidenceRef: "evidence-1"}
	if err := s.ReconcileReleaseObservation(context.Background(), "task", "attempt", 3010, "gen", "node", ReleaseStepCordon, "effect_observed", "n-observed", audit, "guest already stopped"); err != nil {
		t.Fatalf("reconcile observed effect: %v", err)
	}
	got, err := s.GetReleaseProgress(context.Background(), "task", "attempt")
	if err != nil {
		t.Fatal(err)
	}
	if got.State != ReleaseStateCompleted || got.Step != ReleaseStepCordon {
		t.Fatalf("progress = %+v; want COMPLETED at CORDON with no replay", got)
	}
}

func TestReconcileReleaseObservationRejectsAmbiguousResolution(t *testing.T) {
	s := openCapacityTestStore(t)
	unknownReleaseFixture(t, s)
	audit := ReconcileAudit{Operator: "task-recovery-operator", Confirmation: "observed", EvidenceRef: "evidence-1"}
	for name, resolution := range map[string]string{
		"blank":   "",
		"unknown": "maybe",
		"camel":   "EffectObserved",
	} {
		if err := s.ReconcileReleaseObservation(context.Background(), "task", "attempt", 3010, "gen", "node", ReleaseStepCordon, resolution, "n-"+t.Name(), audit, "proof"); err == nil {
			t.Fatalf("%s resolution accepted", name)
		}
	}
	got, err := s.GetReleaseProgress(context.Background(), "task", "attempt")
	if err != nil || got.State != ReleaseStateUnknown {
		t.Fatalf("refused resolution changed progress = %+v, %v", got, err)
	}
}

func TestReconcileReleaseObservationConsumesNonceOnce(t *testing.T) {
	s := openCapacityTestStore(t)
	unknownReleaseFixture(t, s)
	audit := ReconcileAudit{Operator: "task-recovery-operator", Confirmation: "observed", EvidenceRef: "evidence-1"}
	if err := s.ReconcileReleaseObservation(context.Background(), "task", "attempt", 3010, "gen", "node", ReleaseStepCordon, ReleaseResolutionAbsent, "nonce-once-1", audit, "proof"); err != nil {
		t.Fatalf("first settlement: %v", err)
	}
	// The step becomes UNKNOWN again for a new ambiguous issuance.
	if err := s.UpdateReleaseProgress(context.Background(), "task", "attempt", ReleaseStepCordon, ReleaseStateUnknown, "ambiguous again"); err != nil {
		t.Fatalf("reopen step: %v", err)
	}
	// The identical confirmation (same nonce) is refused...
	if err := s.ReconcileReleaseObservation(context.Background(), "task", "attempt", 3010, "gen", "node", ReleaseStepCordon, ReleaseResolutionAbsent, "nonce-once-1", audit, "proof"); !errors.Is(err, ErrReleaseProgressReconcile) {
		t.Fatalf("consumed nonce error = %v; want reconcile refusal", err)
	}
	// ...while a fresh observation for the new occurrence settles.
	if err := s.ReconcileReleaseObservation(context.Background(), "task", "attempt", 3010, "gen", "node", ReleaseStepCordon, ReleaseResolutionAbsent, "nonce-once-2", audit, "proof"); err != nil {
		t.Fatalf("fresh nonce settlement: %v", err)
	}
	got, err := s.GetReleaseProgress(context.Background(), "task", "attempt")
	if err != nil || got.State != ReleaseStatePending {
		t.Fatalf("progress = %+v, %v", got, err)
	}
}

func TestReconcileReleaseObservationRejectsStaleStep(t *testing.T) {
	s := openCapacityTestStore(t)
	unknownReleaseFixture(t, s)
	audit := ReconcileAudit{Operator: "task-recovery-operator", Confirmation: "observed", EvidenceRef: "evidence-1"}
	for name, step := range map[string]string{
		"wrong_step":   ReleaseStepStop,
		"unknown_step": "NOPE",
		"blank_step":   "",
	} {
		err := s.ReconcileReleaseObservation(context.Background(), "task", "attempt", 3010, "gen", "node", step, ReleaseResolutionAbsent, "n-"+t.Name(), audit, "proof")
		if name == "wrong_step" && !errors.Is(err, ErrReleaseProgressReconcile) {
			t.Fatalf("%s error = %v; want reconcile refusal", name, err)
		}
		if name != "wrong_step" && !errors.Is(err, ErrReleaseProgressInvalid) {
			t.Fatalf("%s error = %v; want invalid input", name, err)
		}
	}
	got, err := s.GetReleaseProgress(context.Background(), "task", "attempt")
	if err != nil || got.State != ReleaseStateUnknown || got.Step != ReleaseStepCordon {
		t.Fatalf("refused observation changed progress = %+v, %v", got, err)
	}
}

func TestReconcileReleaseObservationRejectsIdentityMismatch(t *testing.T) {
	s := openCapacityTestStore(t)
	unknownReleaseFixture(t, s)
	audit := ReconcileAudit{Operator: "task-recovery-operator", Confirmation: "observed", EvidenceRef: "evidence-1"}
	if err := s.ReconcileReleaseObservation(context.Background(), "task", "attempt", 3011, "gen", "node", ReleaseStepCordon, ReleaseResolutionAbsent, "n-"+t.Name(), audit, "proof"); !errors.Is(err, ErrReleaseProgressReconcile) {
		t.Fatalf("wrong VMID error = %v; want reconcile refusal", err)
	}
	if err := s.ReconcileReleaseObservation(context.Background(), "task", "attempt", 3010, "gen", "node", ReleaseStepCordon, ReleaseResolutionAbsent, "n-"+t.Name(), audit, "   "); !errors.Is(err, ErrReleaseProgressReconcile) {
		t.Fatalf("blank proof error = %v; want reconcile refusal", err)
	}
}

func TestReconcileReleaseObservationAtomicOnAuditFailure(t *testing.T) {
	s := openCapacityTestStore(t)
	unknownReleaseFixture(t, s)
	if _, err := s.db.Exec(`CREATE TRIGGER test_block_release_audit BEFORE UPDATE OF state ON release_progress WHEN NEW.error_summary LIKE '%boom%' BEGIN SELECT RAISE(ABORT,'fixture audit failure'); END`); err != nil {
		t.Fatal(err)
	}
	audit := ReconcileAudit{Operator: "task-recovery-operator", Confirmation: "boom confirmation", EvidenceRef: "evidence-1"}
	if err := s.ReconcileReleaseObservation(context.Background(), "task", "attempt", 3010, "gen", "node", ReleaseStepCordon, ReleaseResolutionAbsent, "n-"+t.Name(), audit, "proof"); err == nil {
		t.Fatal("audit failure accepted")
	}
	got, err := s.GetReleaseProgress(context.Background(), "task", "attempt")
	if err != nil || got.State != ReleaseStateUnknown || got.Step != ReleaseStepCordon {
		t.Fatalf("failed audit changed progress = %+v, %v; UNKNOWN fence must survive", got, err)
	}
}
