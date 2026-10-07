package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

var ErrSessionLoginFenced = errors.New("session login cleanup is unresolved")
var ErrSessionLoginIdentityPinned = errors.New("session login identity is pinned")
var ErrSessionThreadIdentityUnverified = errors.New("session thread account identity has no trusted mapping")

// GuardSessionDestructiveAdmission rejects unresolved login ownership before
// replacement or deletion can change state or send a successor mutation.
func (s *Store) GuardSessionDestructiveAdmission(ctx context.Context, sessionID, epochID string) error {
	tuple, err := s.ReadLifecycleTuple(ctx, sessionID)
	if err != nil {
		return err
	}
	if tuple.Epoch.ID != epochID {
		return ErrLifecycleConflict
	}
	if tupleQuarantined(tuple) {
		return ErrIssuanceQuarantined
	}
	if !loginFenceAbsent(tuple.Epoch) {
		return ErrSessionLoginFenced
	}
	return nil
}

func (s *Store) GuardSessionReplacementAdmission(ctx context.Context, sessionID, epochID string) error {
	if err := s.GuardSessionDestructiveAdmission(ctx, sessionID, epochID); err != nil {
		return err
	}
	tuple, err := s.ReadLifecycleTuple(ctx, sessionID)
	if err != nil {
		return err
	}
	if !tuple.Epoch.ThreadStartIntentAtNull || !tuple.Epoch.ProviderThreadIDNull || !tuple.Epoch.ThreadStartStrayIDNull {
		return ErrLifecycleConflict
	}
	return nil
}

// RequireSessionThreadIdentity fails closed until a trusted account fingerprint
// registry is connected. ReadAccount metadata, parsed JWT claims and the
// operator's identity_id are insufficient proof of the guest account identity.
// Test adapters can model that registry; the production Store cannot yet do so.
func (s *Store) RequireSessionThreadIdentity(context.Context, string, string) error {
	return ErrSessionThreadIdentityUnverified
}

// BeginSessionLogin writes the exact READY binding fence before a child can be
// opened. The returned capability belongs only to this admitted login. Invoke
// it only after definite completion/cancellation and successful child reaping,
// or a failure before any child was opened. It is never recreated at startup.
func (s *Store) BeginSessionLogin(ctx context.Context, sessionID, epochID string) (func(context.Context) error, error) {
	owned, err := s.BeginOwnedSessionLogin(ctx, sessionID, epochID)
	if err != nil {
		return nil, err
	}
	return owned.ClearCleanEnd, nil
}

type loginFenceKey struct{ sessionID, epochID string }

// OwnedSessionLogin belongs to the process that actually wrote this fence.
// It cannot be reconstructed from durable tuple values after restart.
type OwnedSessionLogin struct {
	owner    *Store
	tuple    LifecycleTuple
	reaped   bool
	stopOpID string
}

func (o *OwnedSessionLogin) ClearCleanEnd(ctx context.Context) error {
	if o == nil || o.owner == nil {
		return ErrLifecycleConflict
	}
	return o.owner.clearOwnedSessionLogin(ctx, o)
}

// ConfirmSenderReaped is called by the owning service only after actual Close
// returned nil. A timeout or attempted cancellation is never sufficient.
func (o *OwnedSessionLogin) ConfirmSenderReaped() {
	if o == nil || o.owner == nil {
		return
	}
	s := o.owner
	s.loginOwnersMu.Lock()
	defer s.loginOwnersMu.Unlock()
	if s.loginOwners[loginFenceKey{o.tuple.Session.ID, o.tuple.Epoch.ID}] == o {
		o.reaped = true
	}
}

func (s *Store) BeginOwnedSessionLogin(ctx context.Context, sessionID, epochID string) (*OwnedSessionLogin, error) {
	conn, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return nil, err
	}
	defer finish(false)
	tuple, err := readLifecycleTupleConn(ctx, conn, sessionID)
	if err != nil {
		return nil, err
	}
	if err := loginGuestAdmission(tuple, epochID); err != nil {
		return nil, err
	}
	if tuple.Epoch.State != "STARTING" || !tuple.Epoch.ThreadStartIntentAtNull || !tuple.Epoch.ProviderThreadIDNull || !tuple.Epoch.ThreadStartStrayIDNull {
		return nil, ErrSessionLoginIdentityPinned
	}
	result, err := conn.ExecContext(ctx, `UPDATE session_epochs SET login_fence_generation=?,login_fence_vmid=?,login_fence_binding_revision=?,revision=revision+1 WHERE id=? AND session_id=? AND revision=? AND foreign_write=0 AND login_fence_generation IS NULL`, tuple.Binding.Generation, tuple.Binding.VMID, tuple.Binding.Revision, epochID, sessionID, tuple.Epoch.Revision)
	if err != nil {
		return nil, fmt.Errorf("write login fence: %w", err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return nil, err
	}
	if rows != 1 {
		return nil, ErrLifecycleConflict
	}
	owned := &OwnedSessionLogin{owner: s, tuple: tuple}
	s.loginOwnersMu.Lock()
	defer s.loginOwnersMu.Unlock()
	if s.loginOwners == nil {
		s.loginOwners = make(map[loginFenceKey]*OwnedSessionLogin)
	}
	key := loginFenceKey{sessionID, epochID}
	previous := s.loginOwners[key]
	s.loginOwners[key] = owned
	// Publish the private owner with the durable fence. All database paths
	// acquire the transaction before loginOwnersMu, so a stale capability
	// cannot observe a successor fence under its predecessor's ownership.
	if err := finish(true); err != nil {
		if previous == nil {
			delete(s.loginOwners, key)
		} else {
			s.loginOwners[key] = previous
		}
		return nil, err
	}
	return owned, nil
}

func (s *Store) loginSenderBeforeStop(binding BindingTuple) *OwnedSessionLogin {
	s.loginOwnersMu.Lock()
	defer s.loginOwnersMu.Unlock()
	owned := s.loginOwners[loginFenceKey{binding.SessionID, binding.EpochID}]
	if owned == nil || !owned.reaped || owned.tuple.Binding.ID != binding.ID || owned.tuple.Binding.Generation != binding.Generation || owned.tuple.Binding.VMID != binding.VMID {
		return nil
	}
	return owned
}

func (s *Store) recordOwnedLoginStop(owned *OwnedSessionLogin, opID string) {
	if owned == nil {
		return
	}
	s.loginOwnersMu.Lock()
	defer s.loginOwnersMu.Unlock()
	if s.loginOwners[loginFenceKey{owned.tuple.Session.ID, owned.tuple.Epoch.ID}] == owned && owned.reaped {
		owned.stopOpID = opID
	}
}

func (s *Store) clearOwnedLoginAfterStop(ctx context.Context, conn *sql.Conn, binding BindingTuple, stopOpID string, now time.Time) (*OwnedSessionLogin, error) {
	s.loginOwnersMu.Lock()
	defer s.loginOwnersMu.Unlock()
	owned := s.loginOwners[loginFenceKey{binding.SessionID, binding.EpochID}]
	eligible := owned != nil && owned.reaped && owned.stopOpID == stopOpID
	if !eligible {
		return nil, nil
	}
	current, err := readLifecycleTupleConn(ctx, conn, binding.SessionID)
	if err != nil {
		return nil, err
	}
	if tupleQuarantined(current) || current.Epoch.ID != owned.tuple.Epoch.ID || !current.HasBinding || current.Binding.ID != owned.tuple.Binding.ID || current.Binding.Generation != owned.tuple.Binding.Generation || current.Binding.VMID != owned.tuple.Binding.VMID || current.Binding.State != "STOPPED" || current.Binding.PendingOperation != "" || !current.Binding.PendingOpIDNull || current.Binding.StoppedRevisionNull || current.Binding.StoppedRevision <= owned.tuple.Binding.Revision || current.Epoch.LoginFenceGenerationNull || current.Epoch.LoginFenceGeneration != owned.tuple.Binding.Generation || current.Epoch.LoginFenceVMID != owned.tuple.Binding.VMID || current.Epoch.LoginFenceBindingRevision != owned.tuple.Binding.Revision {
		return nil, nil
	}
	var settled bool
	if err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM session_op_settlements WHERE op_id=? AND table_name='session_runtime_bindings' AND row_id=? AND row_generation=? AND vmid=? AND kind='stop' AND outcome='succeeded' AND issued_revision>? AND settled_revision<=?)`, stopOpID, current.Binding.ID, current.Binding.Generation, current.Binding.VMID, owned.tuple.Binding.Revision, current.Binding.StoppedRevision).Scan(&settled); err != nil {
		return nil, err
	}
	if !settled {
		return nil, ErrIssuanceInvalid
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO session_login_fence_clearances(epoch_id,generation,vmid,binding_revision,cleared_epoch_revision,reason,actor,cleared_at) VALUES(?,?,?,?,?,'fenced_stop','controller-stop',?)`, current.Epoch.ID, owned.tuple.Binding.Generation, owned.tuple.Binding.VMID, owned.tuple.Binding.Revision, current.Epoch.Revision, formatSessionTime(now)); err != nil {
		return nil, err
	}
	result, err := conn.ExecContext(ctx, `UPDATE session_epochs SET login_fence_generation=NULL,login_fence_vmid=NULL,login_fence_binding_revision=NULL,revision=revision+1 WHERE id=? AND revision=? AND foreign_write=0`, current.Epoch.ID, current.Epoch.Revision)
	if err != nil {
		return nil, err
	}
	if err := requireOneLifecycleRow(result); err != nil {
		return nil, err
	}
	return owned, nil
}

func loginGuestAdmission(tuple LifecycleTuple, epochID string) error {
	if tuple.Epoch.ID != epochID || tupleQuarantined(tuple) || !tuple.HasBinding || tuple.Binding.State != "READY" || tuple.Binding.PendingOperation != "" || !tuple.Binding.PendingOpIDNull || tuple.HasReplacement {
		return ErrLifecycleConflict
	}
	if !loginFenceAbsent(tuple.Epoch) {
		return ErrSessionLoginFenced
	}
	return nil
}

func (s *Store) GuardSessionAccountAccess(ctx context.Context, sessionID, epochID string) error {
	tuple, err := s.ReadLifecycleTuple(ctx, sessionID)
	if err != nil {
		return err
	}
	if err := loginGuestAdmission(tuple, epochID); err != nil {
		return err
	}
	if tuple.Epoch.State != "STARTING" && tuple.Epoch.State != "ACTIVE" {
		return ErrLifecycleConflict
	}
	return nil
}

func (s *Store) GuardSessionThreadAccess(ctx context.Context, sessionID, epochID string) error {
	tuple, err := s.ReadLifecycleTuple(ctx, sessionID)
	if err != nil {
		return err
	}
	if err := loginGuestAdmission(tuple, epochID); err != nil {
		return err
	}
	if tuple.Epoch.State != "STARTING" && tuple.Epoch.State != "ACTIVE" && tuple.Epoch.State != "UNKNOWN" {
		return ErrLifecycleConflict
	}
	return nil
}

func (s *Store) clearOwnedSessionLogin(ctx context.Context, capability *OwnedSessionLogin) error {
	conn, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return err
	}
	defer finish(false)
	s.loginOwnersMu.Lock()
	defer s.loginOwnersMu.Unlock()
	if capability == nil || capability.owner != s {
		return ErrLifecycleConflict
	}
	owned := capability.tuple
	key := loginFenceKey{owned.Session.ID, owned.Epoch.ID}
	if s.loginOwners[key] != capability {
		return ErrLifecycleConflict
	}
	current, err := readLifecycleTupleConn(ctx, conn, owned.Session.ID)
	if err != nil {
		return err
	}
	if current.Epoch.ID != owned.Epoch.ID || tupleQuarantined(current) || !current.HasBinding || current.Binding.ID != owned.Binding.ID || current.Binding.Generation != owned.Binding.Generation || current.Binding.VMID != owned.Binding.VMID || current.Epoch.LoginFenceGenerationNull || current.Epoch.LoginFenceGeneration != owned.Binding.Generation || current.Epoch.LoginFenceVMID != owned.Binding.VMID || current.Epoch.LoginFenceBindingRevision != owned.Binding.Revision {
		return ErrLifecycleConflict
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO session_login_fence_clearances(epoch_id,generation,vmid,binding_revision,cleared_epoch_revision,reason,actor,cleared_at) VALUES(?,?,?,?,?,'clean_end','controller-login',?)`, current.Epoch.ID, owned.Binding.Generation, owned.Binding.VMID, owned.Binding.Revision, current.Epoch.Revision, formatSessionTime(time.Now().UTC())); err != nil {
		return err
	}
	result, err := conn.ExecContext(ctx, `UPDATE session_epochs SET login_fence_generation=NULL,login_fence_vmid=NULL,login_fence_binding_revision=NULL,revision=revision+1 WHERE id=? AND revision=? AND foreign_write=0`, current.Epoch.ID, current.Epoch.Revision)
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rows != 1 {
		return ErrLifecycleConflict
	}
	if err := finish(true); err != nil {
		return err
	}
	delete(s.loginOwners, key)
	return nil
}

// Consume private ownership only after the clearance transaction commits.
func (s *Store) forgetOwnedSessionLogin(owned *OwnedSessionLogin) {
	if owned == nil {
		return
	}
	s.loginOwnersMu.Lock()
	defer s.loginOwnersMu.Unlock()
	key := loginFenceKey{owned.tuple.Session.ID, owned.tuple.Epoch.ID}
	if s.loginOwners[key] == owned {
		delete(s.loginOwners, key)
	}
}
