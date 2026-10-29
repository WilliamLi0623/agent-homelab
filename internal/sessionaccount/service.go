// Package sessionaccount drives the Codex ChatGPT device-code login of one
// persistent Session runtime's own guest App Server. The Controller never
// sees or stores the resulting credentials: they stay in the guest's
// CODEX_HOME. The one-time user code is returned to the operator only.
package sessionaccount

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/codexsession"
	"github.com/WilliamLi0623/agent-homelab/internal/sessionadmission"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

var (
	// ErrLoginInProgress means this epoch already has a pending login.
	ErrLoginInProgress = errors.New("a guest Codex login is already in progress")
	// ErrLoginNotFound means no login with this ID is known for the epoch.
	ErrLoginNotFound = errors.New("guest Codex login not found")
	// ErrRuntimeNotReady means the epoch's runtime binding is not READY.
	ErrRuntimeNotReady = errors.New("Session runtime is not READY")
)

// LoginStatus is the Controller's in-memory view of one device-code login.
// It is not durable: a Controller restart forgets pending logins, and the
// guest App Server serving them ends with the Controller's SSH connection.
type LoginStatus string

const (
	LoginPending   LoginStatus = "PENDING"
	LoginSucceeded LoginStatus = "SUCCEEDED"
	LoginFailed    LoginStatus = "FAILED"
	LoginExpired   LoginStatus = "EXPIRED"
)

// cleanupTimeout bounds cancel/close after a login ends, and ReadAccount.
const cleanupTimeout = 30 * time.Second

// AppServer is the subset of a guest App Server used by the login service.
type AppServer interface {
	StartDeviceCodeLogin(context.Context) (codexsession.DeviceCodeChallenge, error)
	WaitDeviceCodeLogin(context.Context, string) (bool, error)
	CancelDeviceCodeLogin(context.Context, string) (bool, error)
	ReadAccount(context.Context) (codexsession.AppServerAccount, error)
	DefaultModel(context.Context) (codexsession.AppServerModel, error)
	Close(context.Context) error
}

// Opener starts a guest App Server. The process lives as long as ctx.
type Opener func(context.Context, codexsession.SSHAppServerConfig) (AppServer, error)

type BindingReader interface {
	GetSessionRuntimeBinding(ctx context.Context, sessionID, epochID string) (store.SessionRuntimeBinding, error)
	BeginSessionLogin(context.Context, string, string) (func(context.Context) error, error)
	GuardSessionAccountAccess(context.Context, string, string) error
}

type ConfigResolver interface {
	Resolve(context.Context, store.SessionRuntimeBinding) (codexsession.SSHAppServerConfig, error)
}

// Challenge is returned to the authenticated operator once. It must not be
// logged or persisted.
type Challenge struct {
	LoginID         string
	VerificationURL string
	UserCode        string
	ExpiresAt       time.Time
}

func (Challenge) String() string   { return "Challenge{redacted}" }
func (Challenge) GoString() string { return "Challenge{redacted}" }

type epochKey struct{ sessionID, epochID string }

type login struct {
	id     string
	status LoginStatus
}

type Service struct {
	bindings  BindingReader
	resolver  ConfigResolver
	open      Opener
	timeout   time.Duration
	admission *sessionadmission.Registry

	mu sync.Mutex
	// logins keeps only the latest login per epoch, so memory stays bounded
	// by the number of epochs. An empty id marks a login still starting.
	logins map[epochKey]*login
}

func NewService(bindings BindingReader, resolver ConfigResolver, open Opener, timeout time.Duration, registries ...*sessionadmission.Registry) (*Service, error) {
	if bindings == nil || resolver == nil || open == nil || timeout <= 0 {
		return nil, errors.New("guest login service configuration is invalid")
	}
	registry := sessionadmission.NewRegistry()
	if len(registries) > 1 || (len(registries) == 1 && registries[0] == nil) {
		return nil, errors.New("invalid admission registry")
	}
	if len(registries) == 1 {
		registry = registries[0]
	}
	return &Service{bindings: bindings, resolver: resolver, open: open, timeout: timeout, admission: registry, logins: make(map[epochKey]*login)}, nil
}

// SSHOpener opens a guest App Server over the pinned SSH transport.
func SSHOpener(ctx context.Context, config codexsession.SSHAppServerConfig) (AppServer, error) {
	process, err := codexsession.StartSSHAppServerProcess(ctx, config)
	if err != nil {
		return nil, err
	}
	return processAppServer{process}, nil
}

type processAppServer struct {
	process *codexsession.AppServerProcess
}

func (p processAppServer) StartDeviceCodeLogin(ctx context.Context) (codexsession.DeviceCodeChallenge, error) {
	return p.process.Client.StartDeviceCodeLogin(ctx)
}

func (p processAppServer) WaitDeviceCodeLogin(ctx context.Context, loginID string) (bool, error) {
	return p.process.Client.WaitDeviceCodeLogin(ctx, loginID)
}

func (p processAppServer) CancelDeviceCodeLogin(ctx context.Context, loginID string) (bool, error) {
	return p.process.Client.CancelDeviceCodeLogin(ctx, loginID)
}

func (p processAppServer) ReadAccount(ctx context.Context) (codexsession.AppServerAccount, error) {
	return p.process.Client.ReadAccount(ctx)
}

func (p processAppServer) DefaultModel(ctx context.Context) (codexsession.AppServerModel, error) {
	return p.process.Client.DefaultModel(ctx)
}

func (p processAppServer) Close(ctx context.Context) error { return p.process.Close(ctx) }

func (s *Service) resolve(ctx context.Context, sessionID, epochID string) (codexsession.SSHAppServerConfig, error) {
	binding, err := s.bindings.GetSessionRuntimeBinding(ctx, sessionID, epochID)
	if err != nil {
		return codexsession.SSHAppServerConfig{}, err
	}
	if binding.State != "READY" || binding.PendingOperation != "" {
		return codexsession.SSHAppServerConfig{}, ErrRuntimeNotReady
	}
	return s.resolver.Resolve(ctx, binding)
}

// StartLogin starts a device-code login on the epoch's guest App Server and
// keeps that App Server running in the background until the login completes,
// fails, or expires. The App Server is deliberately detached from ctx: the
// HTTP request that started the login ends long before the operator finishes
// signing in.
func (s *Service) StartLogin(ctx context.Context, sessionID, epochID string) (Challenge, error) {
	lease, err := s.admission.TryAcquire(sessionID, epochID)
	if err != nil {
		if errors.Is(err, sessionadmission.ErrBusy) {
			return Challenge{}, errors.Join(ErrLoginInProgress, err)
		}
		return Challenge{}, err
	}
	releaseSlot := true
	defer func() {
		if releaseSlot {
			lease.Release()
		}
	}()
	key := epochKey{sessionID, epochID}
	s.mu.Lock()
	if current, ok := s.logins[key]; ok && (current.id == "" || current.status == LoginPending) {
		s.mu.Unlock()
		return Challenge{}, ErrLoginInProgress
	}
	reservation := &login{status: LoginPending}
	previous := s.logins[key]
	s.logins[key] = reservation
	s.mu.Unlock()
	release := func() {
		s.mu.Lock()
		if s.logins[key] == reservation {
			if previous != nil {
				s.logins[key] = previous
			} else {
				delete(s.logins, key)
			}
		}
		s.mu.Unlock()
	}
	var clearFence func(context.Context) error
	confirmSenderReaped := func() {}
	if owning, ok := s.bindings.(interface {
		BeginOwnedSessionLogin(context.Context, string, string) (*store.OwnedSessionLogin, error)
	}); ok {
		var owned *store.OwnedSessionLogin
		owned, err = owning.BeginOwnedSessionLogin(ctx, sessionID, epochID)
		if err == nil {
			clearFence = owned.ClearCleanEnd
			confirmSenderReaped = owned.ConfirmSenderReaped
		}
	} else {
		clearFence, err = s.bindings.BeginSessionLogin(ctx, sessionID, epochID)
	}
	if err != nil {
		release()
		return Challenge{}, err
	}
	clearBeforeOpen := func() error {
		clearCtx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cancel()
		return clearFence(clearCtx)
	}

	config, err := s.resolve(ctx, sessionID, epochID)
	if err != nil {
		release()
		return Challenge{}, errors.Join(err, clearBeforeOpen())
	}
	// The process context is cancelled only after Close; cancelling it first
	// would kill the guest App Server before the login could be cancelled.
	processCtx, stopProcess := context.WithCancel(context.Background())
	server, err := s.open(processCtx, config)
	if err != nil {
		stopProcess()
		release()
		return Challenge{}, errors.Join(fmt.Errorf("open guest App Server: %w", err), clearBeforeOpen())
	}
	waitCtx, stopWait := context.WithTimeout(processCtx, s.timeout)
	expiresAt := time.Now().Add(s.timeout)
	challenge, err := server.StartDeviceCodeLogin(waitCtx)
	if err != nil {
		stopWait()
		closeErr := closeServer(server, stopProcess)
		if closeErr != nil {
			releaseSlot = false
		} else {
			confirmSenderReaped()
		}
		release()
		// A lost start response may have sent a login. Keep its durable fence,
		// even if the child was reaped; no definite completion was received.
		return Challenge{}, errors.Join(fmt.Errorf("start guest device login: %w", err), closeErr)
	}
	s.mu.Lock()
	reservation.id = challenge.LoginID
	s.mu.Unlock()
	releaseSlot = false // ownership transfers to the detached await goroutine
	go s.await(reservation, server, challenge.LoginID, waitCtx, stopWait, stopProcess, lease, clearFence, confirmSenderReaped)
	return Challenge{LoginID: challenge.LoginID, VerificationURL: challenge.VerificationURL, UserCode: challenge.UserCode, ExpiresAt: expiresAt}, nil
}

func (s *Service) await(current *login, server AppServer, loginID string, waitCtx context.Context, stopWait, stopProcess context.CancelFunc, lease *sessionadmission.Lease, clearFence func(context.Context) error, confirmSenderReaped func()) {
	success, err := server.WaitDeviceCodeLogin(waitCtx, loginID)
	definite := err == nil && success
	status := LoginFailed
	switch {
	case err == nil && success:
		status = LoginSucceeded
	case err != nil && errors.Is(waitCtx.Err(), context.DeadlineExceeded):
		status = LoginExpired
		cancelCtx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
		cancelled, cancelErr := server.CancelDeviceCodeLogin(cancelCtx, loginID)
		definite = cancelErr == nil && cancelled
		cancel()
	}
	if !definite && status != LoginExpired {
		cancelCtx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
		cancelled, cancelErr := server.CancelDeviceCodeLogin(cancelCtx, loginID)
		definite = cancelErr == nil && cancelled
		cancel()
	}
	stopWait()
	closeErr := closeServer(server, stopProcess)
	if closeErr == nil {
		confirmSenderReaped()
		if definite {
			clearCtx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
			if err := clearFence(clearCtx); err != nil {
				status = LoginFailed
			}
			cancel()
		}
	}
	s.mu.Lock()
	current.status = status
	if closeErr == nil {
		lease.Release()
	}
	s.mu.Unlock()
}

func closeServer(server AppServer, stopProcess context.CancelFunc) error {
	closeCtx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
	err := server.Close(closeCtx)
	cancel()
	stopProcess()
	return err
}

// LoginStatus reports the status of the epoch's latest login.
func (s *Service) LoginStatus(sessionID, epochID, loginID string) (LoginStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	current, ok := s.logins[epochKey{sessionID, epochID}]
	if !ok || current.id == "" || current.id != loginID {
		return "", ErrLoginNotFound
	}
	return current.status, nil
}

// ReadAccount reads non-identifying account metadata through a fresh guest
// App Server. It is refused while a login is pending so the two processes
// never race on the guest's credential file.
func (s *Service) ReadAccount(ctx context.Context, sessionID, epochID string) (codexsession.AppServerAccount, error) {
	var account codexsession.AppServerAccount
	err := s.withGuest(ctx, sessionID, epochID, func(ctx context.Context, server AppServer) error {
		var err error
		if account, err = server.ReadAccount(ctx); err != nil {
			return fmt.Errorf("read guest account: %w", err)
		}
		return nil
	})
	return account, err
}

// DefaultModel reports the guest Codex's default model, used to choose the
// per-epoch thread model pin (decision D13).
func (s *Service) DefaultModel(ctx context.Context, sessionID, epochID string) (codexsession.AppServerModel, error) {
	var model codexsession.AppServerModel
	err := s.withGuest(ctx, sessionID, epochID, func(ctx context.Context, server AppServer) error {
		var err error
		if model, err = server.DefaultModel(ctx); err != nil {
			return fmt.Errorf("read guest default model: %w", err)
		}
		return nil
	})
	return model, err
}

// withGuest runs one read against a fresh guest App Server.
func (s *Service) withGuest(ctx context.Context, sessionID, epochID string, read func(context.Context, AppServer) error) error {
	lease, err := s.admission.TryAcquire(sessionID, epochID)
	if err != nil {
		if errors.Is(err, sessionadmission.ErrBusy) {
			return errors.Join(ErrLoginInProgress, err)
		}
		return err
	}
	releaseSlot := true
	defer func() {
		if releaseSlot {
			lease.Release()
		}
	}()
	if err := s.bindings.GuardSessionAccountAccess(ctx, sessionID, epochID); err != nil {
		return err
	}
	s.mu.Lock()
	current, ok := s.logins[epochKey{sessionID, epochID}]
	pending := ok && (current.id == "" || current.status == LoginPending)
	s.mu.Unlock()
	if pending {
		return ErrLoginInProgress
	}
	ctx, cancel := context.WithTimeout(ctx, cleanupTimeout)
	defer cancel()
	config, err := s.resolve(ctx, sessionID, epochID)
	if err != nil {
		return err
	}
	server, err := s.open(ctx, config)
	if err != nil {
		return fmt.Errorf("open guest App Server: %w", err)
	}
	readErr := read(ctx, server)
	closeCtx, closeCancel := context.WithTimeout(context.Background(), cleanupTimeout)
	closeErr := server.Close(closeCtx)
	if closeErr != nil {
		releaseSlot = false
	}
	closeCancel()
	return errors.Join(readErr, closeErr)
}
