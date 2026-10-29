package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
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
	unknownReleaseFixtureAt(t, s, ReleaseStepCordon)
}

func unknownReleaseFixtureAt(t *testing.T, s *Store, step string) {
	t.Helper()
	ctx := context.Background()
	if _, _, err := s.CreateTask(ctx, domain.NewTask("task", "owner/repository", "main", "objective", "idempotency-task")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.EnsureReleaseProgress(ctx, ReleaseProgressRequest{TaskID: "task", AttemptID: "attempt", VMID: 3010, Generation: "gen", KubeNode: "node"}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateReleaseProgress(ctx, "task", "attempt", step, ReleaseStateUnknown, "external outcome unknown"); err != nil {
		t.Fatal(err)
	}
}

func settleReleaseObservation(t *testing.T, s *Store, step, resolution, nonce string, audit ReconcileAudit, proof string) error {
	t.Helper()
	cur, err := s.GetReleaseProgress(context.Background(), "task", "attempt")
	if err != nil {
		t.Fatal(err)
	}
	return s.ReconcileReleaseObservation(context.Background(), "task", "attempt", 3010, "gen", "node", step, resolution, nonce, cur.UpdatedAt, audit, proof)
}

func TestReconcileReleaseObservationBindsStepAndAudit(t *testing.T) {
	s := openCapacityTestStore(t)
	unknownReleaseFixture(t, s)
	audit := ReconcileAudit{Operator: "task-recovery-operator", Confirmation: "observed cordon fence", EvidenceRef: "evidence-1"}
	if err := settleReleaseObservation(t, s, ReleaseStepCordon, ReleaseResolutionObserved, "n-"+t.Name(), audit, "cordon fence holds"); err != nil {
		t.Fatalf("reconcile observation: %v", err)
	}
	got, err := s.GetReleaseProgress(context.Background(), "task", "attempt")
	if err != nil {
		t.Fatal(err)
	}
	if got.State != ReleaseStateCompleted || got.Step != ReleaseStepCordon {
		t.Fatalf("progress = %+v; want COMPLETED at CORDON, sequence preserved", got)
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
	for _, want := range []string{"CORDON", "COMPLETED", "effect_observed", "cordon fence holds", "task-recovery-operator", "observed cordon fence", "evidence-1", "3010", "gen", "node"} {
		if !strings.Contains(last.Payload, want) {
			t.Fatalf("release audit %q misses %q", last.Payload, want)
		}
	}
}

func TestReconcileReleaseObservationCompletesObservedEffect(t *testing.T) {
	s := openCapacityTestStore(t)
	unknownReleaseFixture(t, s)
	audit := ReconcileAudit{Operator: "task-recovery-operator", Confirmation: "guest verified stopped", EvidenceRef: "evidence-1"}
	cur, err := s.GetReleaseProgress(context.Background(), "task", "attempt")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileReleaseObservation(context.Background(), "task", "attempt", 3010, "gen", "node", ReleaseStepCordon, "effect_observed", "n-observed", cur.UpdatedAt, audit, "guest already stopped"); err != nil {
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
		if err := settleReleaseObservation(t, s, ReleaseStepCordon, resolution, "n-"+t.Name(), audit, "proof"); err == nil {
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
	unknownReleaseFixtureAt(t, s, ReleaseStepVerifyIdentity)
	audit := ReconcileAudit{Operator: "task-recovery-operator", Confirmation: "observed", EvidenceRef: "evidence-1"}
	first, err := s.GetReleaseProgress(context.Background(), "task", "attempt")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileReleaseObservation(context.Background(), "task", "attempt", 3010, "gen", "node", ReleaseStepVerifyIdentity, ReleaseResolutionAbsent, "nonce-once-1", first.UpdatedAt, audit, "proof"); err != nil {
		t.Fatalf("first settlement: %v", err)
	}
	// The check becomes UNKNOWN again for a new ambiguous issuance.
	if err := s.UpdateReleaseProgress(context.Background(), "task", "attempt", ReleaseStepVerifyIdentity, ReleaseStateUnknown, "ambiguous again"); err != nil {
		t.Fatalf("reopen step: %v", err)
	}
	second, err := s.GetReleaseProgress(context.Background(), "task", "attempt")
	if err != nil {
		t.Fatal(err)
	}
	if second.UpdatedAt == first.UpdatedAt {
		t.Fatal("reopened occurrence kept its marker")
	}
	// The identical confirmation (same nonce) is refused...
	if err := s.ReconcileReleaseObservation(context.Background(), "task", "attempt", 3010, "gen", "node", ReleaseStepVerifyIdentity, ReleaseResolutionAbsent, "nonce-once-1", second.UpdatedAt, audit, "proof"); !errors.Is(err, ErrReleaseProgressReconcile) {
		t.Fatalf("consumed nonce error = %v; want reconcile refusal", err)
	}
	// ...while a fresh observation for the new occurrence settles.
	if err := s.ReconcileReleaseObservation(context.Background(), "task", "attempt", 3010, "gen", "node", ReleaseStepVerifyIdentity, ReleaseResolutionAbsent, "nonce-once-2", second.UpdatedAt, audit, "proof"); err != nil {
		t.Fatalf("fresh nonce settlement: %v", err)
	}
	got, err := s.GetReleaseProgress(context.Background(), "task", "attempt")
	if err != nil || got.State != ReleaseStatePending {
		t.Fatalf("progress = %+v, %v", got, err)
	}
}

func TestReconcileReleaseObservationRefusesAbsentEffect(t *testing.T) {
	s := openCapacityTestStore(t)
	unknownReleaseFixture(t, s)
	audit := ReconcileAudit{Operator: "task-recovery-operator", Confirmation: "observed", EvidenceRef: "evidence-1"}
	cur, err := s.GetReleaseProgress(context.Background(), "task", "attempt")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileReleaseObservation(context.Background(), "task", "attempt", 3010, "gen", "node", ReleaseStepCordon, ReleaseResolutionAbsent, "nonce-absent-1", cur.UpdatedAt, audit, "proof"); !errors.Is(err, ErrReleaseProgressReconcile) {
		t.Fatalf("absent effect error = %v; want reconcile refusal with UNKNOWN retained", err)
	}
	got, err := s.GetReleaseProgress(context.Background(), "task", "attempt")
	if err != nil || got.State != ReleaseStateUnknown {
		t.Fatalf("refused absent effect changed progress = %+v, %v", got, err)
	}
}

func TestReconcileReleaseObservationRefusesObservedVerification(t *testing.T) {
	s := openCapacityTestStore(t)
	unknownReleaseFixtureAt(t, s, ReleaseStepVerifyIdentity)
	audit := ReconcileAudit{Operator: "task-recovery-operator", Confirmation: "observed", EvidenceRef: "evidence-1"}
	cur, err := s.GetReleaseProgress(context.Background(), "task", "attempt")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileReleaseObservation(context.Background(), "task", "attempt", 3010, "gen", "node", ReleaseStepVerifyIdentity, ReleaseResolutionObserved, "nonce-verify-observed-1", cur.UpdatedAt, audit, "proof"); !errors.Is(err, ErrReleaseProgressReconcile) {
		t.Fatalf("observed verification error = %v; want reconcile refusal, checks are re-run not asserted", err)
	}
	got, err := s.GetReleaseProgress(context.Background(), "task", "attempt")
	if err != nil || got.State != ReleaseStateUnknown {
		t.Fatalf("refused verification changed progress = %+v, %v", got, err)
	}
}

func TestReconcileReleaseObservationRejectsStaleOccurrence(t *testing.T) {
	s := openCapacityTestStore(t)
	unknownReleaseFixtureAt(t, s, ReleaseStepVerifyIdentity)
	audit := ReconcileAudit{Operator: "task-recovery-operator", Confirmation: "observed", EvidenceRef: "evidence-1"}
	before, err := s.GetReleaseProgress(context.Background(), "task", "attempt")
	if err != nil {
		t.Fatal(err)
	}
	if err := settleReleaseObservation(t, s, ReleaseStepVerifyIdentity, ReleaseResolutionAbsent, "nonce-occ-1", audit, "proof"); err != nil {
		t.Fatalf("first settlement: %v", err)
	}
	// The check becomes UNKNOWN again for a new ambiguous issuance.
	if err := s.UpdateReleaseProgress(context.Background(), "task", "attempt", ReleaseStepVerifyIdentity, ReleaseStateUnknown, "ambiguous again"); err != nil {
		t.Fatalf("reopen step: %v", err)
	}
	now, err := s.GetReleaseProgress(context.Background(), "task", "attempt")
	if err != nil {
		t.Fatal(err)
	}
	if now.UpdatedAt == before.UpdatedAt {
		t.Fatal("reopened occurrence kept its marker")
	}
	// The first observation (bound to the old onset) is refused...
	if err := s.ReconcileReleaseObservation(context.Background(), "task", "attempt", 3010, "gen", "node", ReleaseStepVerifyIdentity, ReleaseResolutionAbsent, "nonce-occ-1", before.UpdatedAt, audit, "proof"); !errors.Is(err, ErrReleaseProgressReconcile) {
		t.Fatalf("stale occurrence error = %v; want reconcile refusal", err)
	}
	// ...while an observation bound to the current onset settles.
	if err := s.ReconcileReleaseObservation(context.Background(), "task", "attempt", 3010, "gen", "node", ReleaseStepVerifyIdentity, ReleaseResolutionAbsent, "nonce-occ-2", now.UpdatedAt, audit, "proof"); err != nil {
		t.Fatalf("current occurrence settlement: %v", err)
	}
}

func TestLegacyReconcileReleaseProgressStillWorksOnV19(t *testing.T) {
	s := openCapacityTestStore(t)
	unknownReleaseFixture(t, s)
	if err := s.ReconcileReleaseProgress(context.Background(), ReleaseProgressRequest{TaskID: "task", AttemptID: "attempt", VMID: 3010, Generation: "gen", KubeNode: "node"}, "legacy proof path"); err != nil {
		t.Fatalf("legacy reconcile: %v", err)
	}
	got, err := s.GetReleaseProgress(context.Background(), "task", "attempt")
	if err != nil || got.State != ReleaseStatePending || got.Step != ReleaseStepCordon {
		t.Fatalf("legacy reconciled progress = %+v, %v", got, err)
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
		cur, cerr := s.GetReleaseProgress(context.Background(), "task", "attempt")
		if cerr != nil {
			t.Fatal(cerr)
		}
		err := s.ReconcileReleaseObservation(context.Background(), "task", "attempt", 3010, "gen", "node", step, ReleaseResolutionAbsent, "n-"+t.Name(), cur.UpdatedAt, audit, "proof")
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
	cur, err := s.GetReleaseProgress(context.Background(), "task", "attempt")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileReleaseObservation(context.Background(), "task", "attempt", 3011, "gen", "node", ReleaseStepCordon, ReleaseResolutionAbsent, "n-"+t.Name(), cur.UpdatedAt, audit, "proof"); !errors.Is(err, ErrReleaseProgressReconcile) {
		t.Fatalf("wrong VMID error = %v; want reconcile refusal", err)
	}
	if err := s.ReconcileReleaseObservation(context.Background(), "task", "attempt", 3010, "gen", "node", ReleaseStepCordon, ReleaseResolutionAbsent, "n-"+t.Name(), cur.UpdatedAt, audit, "   "); !errors.Is(err, ErrReleaseProgressReconcile) {
		t.Fatalf("blank proof error = %v; want reconcile refusal", err)
	}
}

func TestReconcileReleaseObservationAtomicOnAuditFailure(t *testing.T) {
	s := openCapacityTestStore(t)
	unknownReleaseFixtureAt(t, s, ReleaseStepVerifyIdentity)
	if _, err := s.db.Exec(`CREATE TRIGGER test_block_release_audit BEFORE INSERT ON task_events WHEN NEW.event_type='release.reconciled' BEGIN SELECT RAISE(ABORT,'fixture audit failure'); END`); err != nil {
		t.Fatal(err)
	}
	audit := ReconcileAudit{Operator: "task-recovery-operator", Confirmation: "boom confirmation", EvidenceRef: "evidence-1"}
	cur, err := s.GetReleaseProgress(context.Background(), "task", "attempt")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileReleaseObservation(context.Background(), "task", "attempt", 3010, "gen", "node", ReleaseStepVerifyIdentity, ReleaseResolutionAbsent, "n-"+t.Name(), cur.UpdatedAt, audit, "proof"); err == nil {
		t.Fatal("audit failure accepted")
	}
	got, err := s.GetReleaseProgress(context.Background(), "task", "attempt")
	if err != nil || got.State != ReleaseStateUnknown || got.Step != ReleaseStepVerifyIdentity {
		t.Fatalf("failed audit changed progress = %+v, %v; UNKNOWN fence must survive", got, err)
	}
}
