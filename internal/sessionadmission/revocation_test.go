package sessionadmission

import (
	"errors"
	"testing"
)

func TestSenderRevocationProof_TupleCannotAuthorizeEitherKind(t *testing.T) {
	for _, kind := range []SenderRevocationKind{SenderRevocationSameProcessSlot, SenderRevocationInstanceLock} {
		proof, err := NewSenderRevocationProof(kind, "s-1", "e-1", "b-1", 42)
		if !errors.Is(err, ErrRevocationInvalid) || proof.Valid() || proof.Matches("s-1", "e-1", "b-1", 42) {
			t.Fatalf("self-attested %s proof was accepted: proof=%+v err=%v", kind, proof, err)
		}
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
