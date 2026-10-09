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
	ReadLifecycleTuple(context.Context, string) (store.LifecycleTuple, error)
	RecordLifecycleEpochThreadIntent(context.Context, store.SessionEpochThreadIntentInput) (store.SessionEpochThreadTransitionResult, error)
	ResolveSessionEpochThreadStart(context.Context, store.SessionEpochThreadStartInput) (store.SessionEpochThreadTransitionResult, error)
	ReconcileSessionEpochThreadObservation(context.Context, store.SessionEpochThreadObservationInput) (store.SessionEpochThreadObservationResult, error)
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
	return p.process.Client.ListSessionThreads(ctx, limit, cursor)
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
	before, err := s.store.ReadLifecycleTuple(ctx, sessionID)
	if err != nil {
		return Thread{}, err
	}
	if before.Epoch.ID != epochID {
		return Thread{}, store.ErrLifecycleConflict
	}
	intent, err := s.store.RecordLifecycleEpochThreadIntent(ctx, store.SessionEpochThreadIntentInput{Expect: before, Pin: s.pin, At: s.now()})
	if err != nil {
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
	input := store.SessionEpochThreadStartInput{Expect: intent.Tuple, Outcome: store.SessionEpochThreadStartAmbiguous, Now: s.now()}
	var refusal *codexsession.ProtocolRPCError
	if errors.As(startErr, &refusal) && refusal != nil && refusal.Method == "thread/start" {
		input.Outcome = store.SessionEpochThreadStartDefiniteError
	}
	if startErr == nil && thread.ID != "" {
		input.Outcome = store.SessionEpochThreadStartSucceeded
		input.ThreadID, input.ExpectedCWD, input.ReportedCWD = thread.ID, WorkspaceDir, thread.CWD
		input.Pin = observedThreadPin(thread)
	}
	resolved, err := s.store.ResolveSessionEpochThreadStart(ctx, input)
	if err != nil {
		// Invalid response metadata is uncertainty, never a definite refusal.
		if input.Outcome == store.SessionEpochThreadStartSucceeded && errors.Is(err, store.ErrSessionInvalid) {
			_, markErr := s.store.ResolveSessionEpochThreadStart(ctx, store.SessionEpochThreadStartInput{Expect: intent.Tuple, Outcome: store.SessionEpochThreadStartAmbiguous, Now: s.now()})
			return Thread{}, errors.Join(ErrThreadUnknown, err, markErr)
		}
		return Thread{}, errors.Join(ErrThreadUnknown, err)
	}
	if startErr == nil && resolved.Tuple.Epoch.State == "ACTIVE" {
		return s.current(ctx, sessionID, epochID)
	}
	if input.Outcome == store.SessionEpochThreadStartDefiniteError {
		return Thread{}, fmt.Errorf("guest thread/start refused: %w", startErr)
	}
	if startErr == nil {
		return Thread{}, fmt.Errorf("%w: guest start response does not match the epoch workspace and model pin", ErrThreadUnknown)
	}
	if observed, observeErr := s.observe(ctx, server, sessionID, epochID); observeErr == nil {
		return observed, nil
	} else {
		return Thread{}, errors.Join(fmt.Errorf("%w: thread/start failed: %v", ErrThreadUnknown, startErr), observeErr)
	}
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

// observe counts every thread in the epoch's unique CODEX_HOME. A zero result
// leaves the intent UNKNOWN: it cannot revoke an outstanding sender.
func (s *Service) observe(ctx context.Context, server AppServer, sessionID, epochID string) (Thread, error) {
	before, err := s.store.ReadLifecycleTuple(ctx, sessionID)
	if err != nil {
		return Thread{}, err
	}
	if before.Epoch.ID != epochID {
		return Thread{}, store.ErrLifecycleConflict
	}
	var matches []codexsession.AppServerThread
	cursor := ""
	complete := false
	for page := 0; page < reconcilePages; page++ {
		result, err := server.ListThreads(ctx, 100, cursor)
		if err != nil {
			return Thread{}, fmt.Errorf("%w: list guest threads: %v", ErrThreadUnknown, err)
		}
		for _, thread := range result.Threads {
			matches = append(matches, thread)
		}
		if result.NextCursor == "" {
			complete = true
			break
		}
		cursor = result.NextCursor
	}
	if !complete {
		return Thread{}, fmt.Errorf("%w: guest thread list too long to observe", ErrThreadUnknown)
	}
	observed := make([]store.ObservedSessionThread, 0, len(matches))
	for _, thread := range matches {
		observed = append(observed, store.ObservedSessionThread{ID: thread.ID, CWD: thread.CWD, Pin: observedThreadPin(thread)})
	}
	result, err := s.store.ReconcileSessionEpochThreadObservation(ctx, store.SessionEpochThreadObservationInput{
		Complete: true, Expect: before, Threads: observed, ExpectedCWD: WorkspaceDir, Now: s.now(),
	})
	if err != nil {
		return Thread{}, errors.Join(ErrThreadUnknown, err)
	}
	if result.Stray || result.Ambiguous || result.Unfenced {
		return Thread{}, ErrThreadUnknown
	}
	return s.current(ctx, sessionID, epochID)
}

func observedThreadPin(thread codexsession.AppServerThread) store.SessionThreadPin {
	pin := store.SessionThreadPin{ModelProvider: thread.ModelProvider, Model: thread.Model}
	if thread.ReasoningEffort != nil {
		pin.Effort = *thread.ReasoningEffort
	}
	return pin
}

func threadMatchesPin(thread codexsession.AppServerThread, pin store.SessionThreadPin) bool {
	return thread.ID != "" && thread.CWD == WorkspaceDir &&
		thread.ModelProvider == pin.ModelProvider && thread.Model == pin.Model &&
		thread.ReasoningEffort != nil && *thread.ReasoningEffort == pin.Effort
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
	if resumed.ID != current.ProviderThreadID || !threadMatchesPin(resumed, current.Pin) {
		return Thread{}, fmt.Errorf("%w: resumed guest thread does not match the epoch's thread and model pin", ErrThreadUnknown)
	}
	return threadView(current), nil
}
