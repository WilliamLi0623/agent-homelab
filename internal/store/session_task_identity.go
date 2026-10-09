package store

import (
	"context"
	"time"
)

// RecordTaskIdentityMismatch emits a non-identifying invariant observation for
// the still-open exact issuance. No lifecycle row or settlement is changed.
func (s *Store) RecordTaskIdentityMismatch(ctx context.Context, sessionID, epochID, opID string, now time.Time) error {
	if sessionID == "" || epochID == "" || opID == "" || now.IsZero() {
		return ErrIssuanceInvalid
	}
	conn, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return err
	}
	defer finish(false)
	tuple, err := readLifecycleTupleConn(ctx, conn, sessionID)
	if err != nil {
		return err
	}
	if tuple.Epoch.ID != epochID ||
		(!tuple.HasBinding || tuple.Binding.PendingOpID != opID) &&
			(!tuple.HasReplacement || tuple.Replacement.PhaseOpID != opID) {
		return ErrLifecycleConflict
	}
	// An issuance has one identity-invariant event even if recovery changes
	// lifecycle revisions while leaving this exact operation open.
	fingerprint := []string{"task_identity_mismatch", opID}
	id := SessionEventID("session.invariant_violation", sessionID, epochID, fingerprint...)
	if _, err := insertSessionEventTx(ctx, conn, id, sessionID, &epochID, "session.invariant_violation", `{"reason":"task_identity_mismatch"}`, now); err != nil {
		return err
	}
	return finish(true)
}
