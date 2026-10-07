// Package sessionthread creates and verifies the single provider thread of a
// Session epoch on that epoch's own guest App Server (decisions D8, D12-D14).
package sessionthread

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/WilliamLi0623/codex-homelab/internal/codexsession"
	"github.com/WilliamLi0623/codex-homelab/internal/sessionadmission"
	"github.com/WilliamLi0623/codex-homelab/internal/store"
)

// WorkspaceDir is the guest mount point of the Session workspace.
const WorkspaceDir = "/workspace"

// reconcileSkew tolerates clock skew between the Controller and the guest
// when matching a thread to its persisted start intent.
const reconcileSkew = 10 * time.Minute

const reconcilePages = 20

var (
	ErrNotLoggedIn     = errors.New("the guest Codex is not logged in")
	ErrRuntimeNotReady = errors.New("Session runtime is not READY")
	// ErrThreadUnknown means a thread start outcome is unresolved; the epoch
	// is UNKNOWN and needs observation, never a second thread/start.
	ErrThreadUnknown = errors.New("Session epoch thread outcome is unknown")
	ErrEpochState    = errors.New("Session epoch is not in a state that can start a thread")
)

type AppServer interface {
	ReadAccount(context.Context) (codexsession.AppServerAccount, error)
	StartThread(context.Context, codexsession.ThreadStartOptions) (codexsession.AppServerThread, error)
	ListThreads(context.Context, int, string) (codexsession.ThreadPage, error)
	ResumeThread(context.Context, string) (codexsession.AppServerThread, error)
	Close(context.Context) error
}

type Opener func(context.Context, codexsession.SSHAppServerConfig) (AppServer, error)

type Store interface {
	GuardSessionThreadAccess(context.Context, string, string) error
	RequireSessionThreadIdentity(context.Context, string, string) error
	GetSessionRuntimeBinding(ctx context.Context, sessionID, epochID string) (store.SessionRuntimeBinding, error)
	GetSessionEpochThread(ctx context.Context, sessionID, epochID string) (store.SessionEpochThread, error)
	RecordSessionEpochThreadIntent(ctx context.Context, sessionID, epochID string, pin store.SessionThreadPin, at time.Time) error
	ActivateSessionEpochThread(ctx context.Context, sessionID, epochID, threadID string) error
	MarkSessionEpochThreadUnknown(ctx context.Context, sessionID, epochID string) error
	ClearSessionEpochThreadIntent(ctx context.Context, sessionID, epochID string) error
}

type ConfigResolver interface {
	Resolve(context.Context, store.SessionRuntimeBinding) (codexsession.SSHAppServerConfig, error)
}

// Thread is the bound thread of an epoch as reported to the operator.
type Thread struct {
	ThreadID string
	State    string
	Pin      store.SessionThreadPin
}

type Service struct {
	store    Store
	resolver ConfigResolver
	open     Opener
	pin      store.SessionThreadPin
	now      func() time.Time

	admission *sessionadmission.Registry
}

func NewService(s Store, resolver ConfigResolver, open Opener, pin store.SessionThreadPin, registries ...*sessionadmission.Registry) (*Service, error) {
	if s == nil || resolver == nil || open == nil || pin.ModelProvider == "" || pin.Model == "" || pin.Effort == "" {
		return nil, errors.New("Session thread service configuration is invalid")
	}
	registry := sessionadmission.NewRegistry()
	if len(registries) > 1 || (len(registries) == 1 && registries[0] == nil) {
		return nil, errors.New("invalid admission registry")
	}
	if len(registries) == 1 {
		registry = registries[0]
	}
	return &Service{store: s, resolver: resolver, open: open, pin: pin, now: time.Now, admission: registry}, nil
}

// SSHOpener opens a guest App Server over the pinned SSH transport.
func SSHOpener(ctx context.Context, config codexsession.SSHAppServerConfig) (AppServer, error) {
	process, err := codexsession.StartSSHAppServerProcess(ctx, config)
	if err != nil {
		return nil, err
	}
	return processAppServer{process: process}, nil
}

type processAppServer struct {
	process *codexsession.AppServerProcess
}

func (p processAppServer) ReadAccount(ctx context.Context) (codexsession.AppServerAccount, error) {
	return p.process.Client.ReadAccount(ctx)
}

func (p processAppServer) StartThread(ctx context.Context, options codexsession.ThreadStartOptions) (codexsession.AppServerThread, error) {
	return p.process.Client.StartThread(ctx, options)
}

func (p processAppServer) ListThreads(ctx context.Context, limit int, cursor string) (codexsession.ThreadPage, error) {
	return p.process.Client.ListThreads(ctx, limit, cursor)
}

func (p processAppServer) ResumeThread(ctx context.Context, threadID string) (codexsession.AppServerThread, error) {
	return p.process.Client.ResumeThread(ctx, threadID)
}

func (p processAppServer) Close(ctx context.Context) error { return p.process.Close(ctx) }

type guestOperation struct {
	lease  *sessionadmission.Lease
	retain bool
}

func (o *guestOperation) finish() {
	if !o.retain {
		o.lease.Release()
	}
}
func (o *guestOperation) close(server AppServer) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err := server.Close(ctx)
	if err != nil {
		o.retain = true
	}
	return err
}
func (s *Service) admit(ctx context.Context, sessionID, epochID string) (*guestOperation, error) {
	lease, err := s.admission.TryAcquire(sessionID, epochID)
	if err != nil {
		return nil, err
	}
	if err := s.store.GuardSessionThreadAccess(ctx, sessionID, epochID); err != nil {
		lease.Release()
		return nil, err
	}
	if err := s.store.RequireSessionThreadIdentity(ctx, sessionID, epochID); err != nil {
		lease.Release()
		return nil, err
	}
	return &guestOperation{lease: lease}, nil
}

func (s *Service) openGuest(ctx context.Context, sessionID, epochID string) (AppServer, error) {
	binding, err := s.store.GetSessionRuntimeBinding(ctx, sessionID, epochID)
	if err != nil {
		return nil, err
	}
	if binding.State != "READY" || binding.PendingOperation != "" {
		return nil, ErrRuntimeNotReady
	}
	config, err := s.resolver.Resolve(ctx, binding)
	if err != nil {
		return nil, err
	}
	server, err := s.open(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("open guest App Server: %w", err)
	}
	return server, nil
}

func threadView(thread store.SessionEpochThread) Thread {
	return Thread{ThreadID: thread.ProviderThreadID, State: thread.State, Pin: thread.Pin}
}

// StartThread creates the epoch's thread exactly once. The model pin and
// start intent are persisted before thread/start; any failure after that
// point is resolved by observing the guest's thread list, never by a second
// thread/start. Calling it on an ACTIVE epoch returns the bound thread.
func (s *Service) StartThread(ctx context.Context, sessionID, epochID string) (result Thread, resultErr error) {
	op, err := s.admit(ctx, sessionID, epochID)
	if err != nil {
		return Thread{}, err
	}
	defer op.finish()
	current, err := s.store.GetSessionEpochThread(ctx, sessionID, epochID)
	if err != nil {
		return Thread{}, err
	}
	if current.ProviderThreadID != "" {
		return threadView(current), nil
	}
	if !current.IntentAt.IsZero() {
		return s.reconcileLocked(ctx, sessionID, epochID, op)
	}
	if current.State != "STARTING" {
		return Thread{}, ErrEpochState
	}
	server, err := s.openGuest(ctx, sessionID, epochID)
	if err != nil {
		return Thread{}, err
	}
	defer func() { resultErr = errors.Join(resultErr, op.close(server)) }()
	if _, err := server.ReadAccount(ctx); errors.Is(err, codexsession.ErrAccountNotLoggedIn) {
		return Thread{}, ErrNotLoggedIn
	} else if err != nil {
		return Thread{}, fmt.Errorf("read guest account: %w", err)
	}
	if err := s.store.RecordSessionEpochThreadIntent(ctx, sessionID, epochID, s.pin, s.now()); err != nil {
		return Thread{}, err
	}
	thread, startErr := server.StartThread(ctx, codexsession.ThreadStartOptions{
		CWD:           WorkspaceDir,
		ModelProvider: s.pin.ModelProvider,
		Model:         s.pin.Model,
		Effort:        s.pin.Effort,
		Config:        map[string]any{"sandbox_mode": "danger-full-access", "approval_policy": "never"},
	})
	// D12 is set as the thread default here but must also be passed on every
	// turn: thread/resume and turn/start re-apply approval and sandbox policy.
	if startErr == nil && thread.CWD == WorkspaceDir {
		if err := s.store.ActivateSessionEpochThread(ctx, sessionID, epochID, thread.ID); err != nil {
			return Thread{}, fmt.Errorf("bind guest thread: %w", err)
		}
		return s.current(ctx, sessionID, epochID)
	}
	// The thread may exist (lost response) or may exist outside the
	// workspace. Either way the outcome needs observation.
	if err := s.store.MarkSessionEpochThreadUnknown(ctx, sessionID, epochID); err != nil {
		return Thread{}, fmt.Errorf("record UNKNOWN thread start: %w", err)
	}
	if startErr == nil {
		return Thread{}, fmt.Errorf("%w: guest thread was not created in the Session workspace", ErrThreadUnknown)
	}
	if resolved, err := s.observe(ctx, server, sessionID, epochID); err == nil {
		return resolved, nil
	}
	return Thread{}, fmt.Errorf("%w: thread/start failed: %v", ErrThreadUnknown, startErr)
}

// Reconcile resolves an epoch whose thread start intent has no bound thread
// by observing the guest's thread list.
func (s *Service) Reconcile(ctx context.Context, sessionID, epochID string) (Thread, error) {
	op, err := s.admit(ctx, sessionID, epochID)
	if err != nil {
		return Thread{}, err
	}
	defer op.finish()
	return s.reconcileLocked(ctx, sessionID, epochID, op)
}

func (s *Service) reconcileLocked(ctx context.Context, sessionID, epochID string, op *guestOperation) (result Thread, resultErr error) {
	current, err := s.store.GetSessionEpochThread(ctx, sessionID, epochID)
	if err != nil {
		return Thread{}, err
	}
	if current.ProviderThreadID != "" {
		return threadView(current), nil
	}
	if current.IntentAt.IsZero() {
		return Thread{}, ErrEpochState
	}
	server, err := s.openGuest(ctx, sessionID, epochID)
	if err != nil {
		return Thread{}, err
	}
	defer func() { resultErr = errors.Join(resultErr, op.close(server)) }()
	return s.observe(ctx, server, sessionID, epochID)
}

// observe binds the single matching thread, clears the intent when none
// exists, and leaves the epoch UNKNOWN when the observation is ambiguous.
func (s *Service) observe(ctx context.Context, server AppServer, sessionID, epochID string) (Thread, error) {
	current, err := s.store.GetSessionEpochThread(ctx, sessionID, epochID)
	if err != nil {
		return Thread{}, err
	}
	since := current.IntentAt.Add(-reconcileSkew).Unix()
	var matches []codexsession.AppServerThread
	cursor := ""
	complete := false
	for page := 0; page < reconcilePages; page++ {
		result, err := server.ListThreads(ctx, 100, cursor)
		if err != nil {
			return Thread{}, fmt.Errorf("%w: list guest threads: %v", ErrThreadUnknown, err)
		}
		older := false
		for _, thread := range result.Threads {
			if thread.CreatedAt < since {
				older = true
				continue
			}
			if thread.CWD == WorkspaceDir && thread.ThreadSource != nil && *thread.ThreadSource == codexsession.SessionThreadSource && thread.ModelProvider == current.Pin.ModelProvider && thread.Model == current.Pin.Model {
				matches = append(matches, thread)
			}
		}
		if result.NextCursor == "" || older {
			complete = true
			break
		}
		cursor = result.NextCursor
	}
	switch {
	case !complete:
		return Thread{}, fmt.Errorf("%w: guest thread list too long to observe", ErrThreadUnknown)
	case len(matches) == 1:
		if err := s.store.ActivateSessionEpochThread(ctx, sessionID, epochID, matches[0].ID); err != nil {
			return Thread{}, fmt.Errorf("bind observed guest thread: %w", err)
		}
		return s.current(ctx, sessionID, epochID)
	case len(matches) == 0:
		if err := s.store.ClearSessionEpochThreadIntent(ctx, sessionID, epochID); err != nil {
			return Thread{}, fmt.Errorf("clear unmatched thread intent: %w", err)
		}
		return s.current(ctx, sessionID, epochID)
	default:
		return Thread{}, fmt.Errorf("%w: %d candidate guest threads", ErrThreadUnknown, len(matches))
	}
}

func (s *Service) current(ctx context.Context, sessionID, epochID string) (Thread, error) {
	thread, err := s.store.GetSessionEpochThread(ctx, sessionID, epochID)
	if err != nil {
		return Thread{}, err
	}
	return threadView(thread), nil
}

// VerifyThread resumes the bound thread in a fresh guest App Server and
// checks that it is the same thread with the same model pin, proving that it
// survives the App Server process.
func (s *Service) VerifyThread(ctx context.Context, sessionID, epochID string) (result Thread, resultErr error) {
	op, err := s.admit(ctx, sessionID, epochID)
	if err != nil {
		return Thread{}, err
	}
	defer op.finish()
	current, err := s.store.GetSessionEpochThread(ctx, sessionID, epochID)
	if err != nil {
		return Thread{}, err
	}
	if current.ProviderThreadID == "" {
		return threadView(current), nil
	}
	server, err := s.openGuest(ctx, sessionID, epochID)
	if err != nil {
		return Thread{}, err
	}
	defer func() { resultErr = errors.Join(resultErr, op.close(server)) }()
	resumed, err := server.ResumeThread(ctx, current.ProviderThreadID)
	if err != nil {
		return Thread{}, fmt.Errorf("resume guest thread: %w", err)
	}
	if resumed.ID != current.ProviderThreadID || resumed.ModelProvider != current.Pin.ModelProvider || resumed.Model != current.Pin.Model {
		return Thread{}, errors.New("resumed guest thread does not match the epoch's thread and model pin")
	}
	return threadView(current), nil
}
