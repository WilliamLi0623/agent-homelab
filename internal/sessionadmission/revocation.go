package sessionadmission

import (
	"errors"
	"fmt"
	"strings"
)

var (
	// ErrRevocationInvalid indicates an invalid or malformed sender revocation proof.
	ErrRevocationInvalid = errors.New("sender revocation proof is invalid")
)

// SenderRevocationKind specifies the mechanism that proved sender revocation.
type SenderRevocationKind string

const (
	// SenderRevocationSameProcessSlot indicates revocation proved by same-process admission slot retention.
	SenderRevocationSameProcessSlot SenderRevocationKind = "same_process_admission_slot"
	// SenderRevocationInstanceLock indicates revocation proved by holding the exclusive instance lock across restart.
	SenderRevocationInstanceLock SenderRevocationKind = "instance_lock_restart"
)

// SenderRevocationProof is a capability token proving that any prior sender
// for an epoch was definitely revoked before a guest Stop committed.
// All fields are unexported to prevent forging.
type SenderRevocationProof struct {
	kind            SenderRevocationKind
	sessionID       string
	epochID         string
	bindingID       string
	stoppedRevision int64
	valid           bool
}

// Valid reports whether the capability token is valid and verified.
func (p SenderRevocationProof) Valid() bool {
	return p.valid
}

// Kind returns the provenance kind of the revocation proof.
func (p SenderRevocationProof) Kind() SenderRevocationKind {
	return p.kind
}

// SessionID returns the session ID bound to this proof.
func (p SenderRevocationProof) SessionID() string {
	return p.sessionID
}

// EpochID returns the epoch ID bound to this proof.
func (p SenderRevocationProof) EpochID() string {
	return p.epochID
}

// BindingID returns the binding ID bound to this proof.
func (p SenderRevocationProof) BindingID() string {
	return p.bindingID
}

// StoppedRevision returns the binding stopped revision bound to this proof.
func (p SenderRevocationProof) StoppedRevision() int64 {
	return p.stoppedRevision
}

// Matches verifies that this proof matches the exact identity and stopped revision
// of the given session, epoch, and binding tuple.
func (p SenderRevocationProof) Matches(sessionID, epochID, bindingID string, stoppedRevision int64) bool {
	return p.valid &&
		p.sessionID == sessionID &&
		p.epochID == epochID &&
		p.bindingID == bindingID &&
		p.stoppedRevision == stoppedRevision &&
		stoppedRevision > 0
}

// NewSenderRevocationProof constructs a validated capability token.
// Callers must supply non-empty IDs, positive stoppedRevision, and an explicit kind.
func NewSenderRevocationProof(kind SenderRevocationKind, sessionID, epochID, bindingID string, stoppedRevision int64) (SenderRevocationProof, error) {
	if kind != SenderRevocationSameProcessSlot && kind != SenderRevocationInstanceLock {
		return SenderRevocationProof{}, fmt.Errorf("%w: invalid revocation kind %q", ErrRevocationInvalid, kind)
	}
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(epochID) == "" || strings.TrimSpace(bindingID) == "" {
		return SenderRevocationProof{}, fmt.Errorf("%w: session, epoch and binding IDs are required", ErrRevocationInvalid)
	}
	if stoppedRevision <= 0 {
		return SenderRevocationProof{}, fmt.Errorf("%w: stopped revision must be positive, got %d", ErrRevocationInvalid, stoppedRevision)
	}
	return SenderRevocationProof{
		kind:            kind,
		sessionID:       sessionID,
		epochID:         epochID,
		bindingID:       bindingID,
		stoppedRevision: stoppedRevision,
		valid:           true,
	}, nil
}
