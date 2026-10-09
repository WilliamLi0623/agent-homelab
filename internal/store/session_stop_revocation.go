package store

import (
	"context"
	"database/sql"

	"github.com/WilliamLi0623/codex-homelab/internal/sessionadmission"
)

// ownedStopRevocation is process-local provenance, never reconstructed from
// persisted stopped revisions or supplied tuple values.
type ownedStopRevocation struct {
	tuple        LifecycleTuple
	binding      BindingTuple
	instanceLock *sessionadmission.InstanceLock
	lease        *sessionadmission.Lease
	databasePath string
	opID         string
}

func (s *Store) stopSenderBeforeIssuance(ctx context.Context, conn *sql.Conn, binding BindingTuple) (*ownedStopRevocation, error) {
	s.stopRevocationsMu.Lock()
	defer s.stopRevocationsMu.Unlock()
	owned := s.stopRevocations[loginFenceKey{binding.SessionID, binding.EpochID}]
	if owned == nil || owned.opID != "" || owned.binding != binding ||
		!owned.instanceLock.OwnsEpochLeaseForDatabase(owned.lease, owned.databasePath, binding.SessionID, binding.EpochID) {
		return nil, nil
	}
	current, err := readLifecycleTupleConn(ctx, conn, binding.SessionID)
	if err != nil {
		return nil, err
	}
	if current != owned.tuple {
		return nil, nil
	}
	return owned, nil
}

func (s *Store) recordOwnedStopIssuance(owned *ownedStopRevocation, opID string) {
	if owned == nil {
		return
	}
	s.stopRevocationsMu.Lock()
	defer s.stopRevocationsMu.Unlock()
	if s.stopRevocations[loginFenceKey{owned.tuple.Session.ID, owned.tuple.Epoch.ID}] == owned {
		owned.opID = opID
	}
}

func (s *Store) ownedStopForE5(ctx context.Context, conn *sql.Conn, current LifecycleTuple) (*ownedStopRevocation, error) {
	s.stopRevocationsMu.Lock()
	defer s.stopRevocationsMu.Unlock()
	owned := s.stopRevocations[loginFenceKey{current.Session.ID, current.Epoch.ID}]
	if owned == nil || owned.opID == "" || owned.tuple.Epoch != current.Epoch ||
		owned.tuple.Binding.ID != current.Binding.ID || owned.tuple.Binding.Generation != current.Binding.Generation ||
		owned.tuple.Binding.VMID != current.Binding.VMID || !canReconcileFencedZeroThreadTuple(current) {
		return nil, nil
	}
	// The lease had to be live before issuance. It is normally released by
	// now: Stop and Resume cannot overlap, and Resume takes a successor lease.
	// Match the exact successful stop receipt, never just a stopped revision.
	// Ledger settled_revision is the OLD revision: direct settlement advances
	// once; settlement followed by tail finalization advances twice.
	var settled bool
	err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM session_op_settlements WHERE op_id=? AND table_name='session_runtime_bindings' AND row_id=? AND row_generation=? AND vmid=? AND kind='stop' AND outcome='succeeded' AND issued_revision=? AND issued_revision>? AND (settled_revision+1=? OR settled_revision+2=?))`,
		owned.opID, current.Binding.ID, current.Binding.Generation, current.Binding.VMID,
		owned.binding.Revision+1, current.Epoch.ThreadStartBindingRevision, current.Binding.StoppedRevision, current.Binding.StoppedRevision).Scan(&settled)
	if err != nil {
		return nil, err
	}
	if !settled {
		return nil, nil
	}
	return owned, nil
}

func (s *Store) forgetOwnedStop(owned *ownedStopRevocation) {
	if owned == nil {
		return
	}
	s.stopRevocationsMu.Lock()
	defer s.stopRevocationsMu.Unlock()
	key := loginFenceKey{owned.tuple.Session.ID, owned.tuple.Epoch.ID}
	if s.stopRevocations[key] == owned {
		delete(s.stopRevocations, key)
	}
}

// PrepareSessionStopRevocation captures genuine admission before Stop's first
// write. It does not settle Stop or turn an old stopped revision into proof.
func (s *Store) PrepareSessionStopRevocation(ctx context.Context, lock *sessionadmission.InstanceLock, lease *sessionadmission.Lease, sessionID, epochID string) error {
	if lock == nil || lock.AdmissionRegistry() == nil {
		return sessionadmission.ErrRevocationInvalid
	}
	conn, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return err
	}
	defer finish(false)
	var path string
	if err := conn.QueryRowContext(ctx, `SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&path); err != nil {
		return err
	}
	if !lock.OwnsEpochLeaseForDatabase(lease, path, sessionID, epochID) {
		return sessionadmission.ErrRevocationInvalid
	}
	tuple, err := readLifecycleTupleConn(ctx, conn, sessionID)
	if err != nil {
		return err
	}
	if tuple.Epoch.ID != epochID {
		return ErrLifecycleConflict
	}
	if tupleQuarantined(tuple) {
		return ErrIssuanceQuarantined
	}
	var binding BindingTuple
	if tuple.HasBinding {
		binding, err = readBindingTupleConn(ctx, conn, tuple.Binding.ID)
		if err != nil {
			return err
		}
	}
	var capture *ownedStopRevocation
	if tuple.Epoch.State == "UNKNOWN" && !tuple.Epoch.HigherSequenceExists &&
		!tuple.Epoch.ThreadStartIntentAtNull && tuple.Epoch.ThreadStartIntentAt != "" &&
		tuple.Epoch.ProviderThreadIDNull && tuple.Epoch.ThreadStartStrayIDNull && loginFenceAbsent(tuple.Epoch) &&
		tuple.HasBinding && tuple.Binding.State == "READY" && tuple.Binding.PendingOperation == "" &&
		tuple.Binding.PendingOpIDNull && tuple.Binding.PendingTaskUPIDNull && !tuple.HasReplacement &&
		!tuple.Epoch.ThreadStartGenerationNull && tuple.Epoch.ThreadStartGeneration == tuple.Binding.Generation &&
		!tuple.Epoch.ThreadStartBindingRevNull {
		capture = &ownedStopRevocation{tuple: tuple, binding: binding, instanceLock: lock, lease: lease, databasePath: path}
	}
	s.stopRevocationsMu.Lock()
	defer s.stopRevocationsMu.Unlock()
	if s.stopRevocations == nil {
		s.stopRevocations = make(map[loginFenceKey]*ownedStopRevocation)
	}
	key := loginFenceKey{sessionID, epochID}
	previous := s.stopRevocations[key]
	if capture == nil {
		delete(s.stopRevocations, key)
	} else {
		s.stopRevocations[key] = capture
	}
	if err := finish(true); err != nil {
		if previous == nil {
			delete(s.stopRevocations, key)
		} else {
			s.stopRevocations[key] = previous
		}
		return err
	}
	return nil
}
