package sessionadmission

import (
	"errors"
	"testing"
)

func TestSenderRevocationProof_ConstructionAndAccessors(t *testing.T) {
	proof, err := NewSenderRevocationProof(SenderRevocationSameProcessSlot, "s-1", "e-1", "b-1", 42)
	if err != nil {
		t.Fatalf("unexpected construction error: %v", err)
	}
	if !proof.Valid() {
		t.Fatal("expected proof.Valid() == true")
	}
	if proof.Kind() != SenderRevocationSameProcessSlot {
		t.Fatalf("kind=%q; want %q", proof.Kind(), SenderRevocationSameProcessSlot)
	}
	if proof.SessionID() != "s-1" || proof.EpochID() != "e-1" || proof.BindingID() != "b-1" || proof.StoppedRevision() != 42 {
		t.Fatalf("accessors mismatch: got (%q, %q, %q, %d)", proof.SessionID(), proof.EpochID(), proof.BindingID(), proof.StoppedRevision())
	}
	if !proof.Matches("s-1", "e-1", "b-1", 42) {
		t.Fatal("expected proof.Matches to return true on matching arguments")
	}
	if proof.Matches("s-wrong", "e-1", "b-1", 42) {
		t.Fatal("expected proof.Matches to return false on mismatched session")
	}
	if proof.Matches("s-1", "e-wrong", "b-1", 42) {
		t.Fatal("expected proof.Matches to return false on mismatched epoch")
	}
	if proof.Matches("s-1", "e-1", "b-wrong", 42) {
		t.Fatal("expected proof.Matches to return false on mismatched binding")
	}
	if proof.Matches("s-1", "e-1", "b-1", 41) {
		t.Fatal("expected proof.Matches to return false on mismatched stoppedRevision")
	}
}

func TestSenderRevocationProof_ZeroValueIsInvalid(t *testing.T) {
	var zero SenderRevocationProof
	if zero.Valid() {
		t.Fatal("zero value proof must not be valid")
	}
	if zero.Matches("", "", "", 0) {
		t.Fatal("zero value proof must not match anything")
	}
	if zero.Matches("s-1", "e-1", "b-1", 42) {
		t.Fatal("zero value proof must not match valid tuple")
	}
}

func TestSenderRevocationProof_ValidationErrors(t *testing.T) {
	cases := []struct {
		name      string
		kind      SenderRevocationKind
		sessionID string
		epochID   string
		bindingID string
		stopped   int64
	}{
		{"invalid_kind", SenderRevocationKind("unknown"), "s", "e", "b", 1},
		{"empty_session", SenderRevocationSameProcessSlot, "", "e", "b", 1},
		{"empty_epoch", SenderRevocationSameProcessSlot, "s", "", "b", 1},
		{"empty_binding", SenderRevocationSameProcessSlot, "s", "e", "", 1},
		{"zero_stopped_revision", SenderRevocationSameProcessSlot, "s", "e", "b", 0},
		{"negative_stopped_revision", SenderRevocationSameProcessSlot, "s", "e", "b", -1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, err := NewSenderRevocationProof(tc.kind, tc.sessionID, tc.epochID, tc.bindingID, tc.stopped)
			if !errors.Is(err, ErrRevocationInvalid) {
				t.Fatalf("err=%v; want ErrRevocationInvalid", err)
			}
			if p.Valid() {
				t.Fatal("failed construction must return invalid proof")
			}
		})
	}
}
