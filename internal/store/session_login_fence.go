package store

import (
	"context"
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
	if err := finish(true); err != nil {
		return nil, err
	}
	return func(clearCtx context.Context) error { return s.clearOwnedSessionLogin(clearCtx, tuple) }, nil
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

func (s *Store) clearOwnedSessionLogin(ctx context.Context, owned LifecycleTuple) error {
	conn, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return err
	}
	defer finish(false)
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
	return finish(true)
}
