package api

import (
	"context"
	"errors"
	"log"
	"net/http"

	"github.com/WilliamLi0623/agent-homelab/internal/sessionadmission"
	"github.com/WilliamLi0623/agent-homelab/internal/sessionruntime"
	"github.com/WilliamLi0623/agent-homelab/internal/sessionthread"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// SessionThreadService creates and verifies a Session epoch's guest thread.
type SessionThreadService interface {
	StartThread(ctx context.Context, sessionID, epochID string) (sessionthread.Thread, error)
	Reconcile(ctx context.Context, sessionID, epochID string) (sessionthread.Thread, error)
	VerifyThread(ctx context.Context, sessionID, epochID string) (sessionthread.Thread, error)
}

type sessionThreadView struct {
	ThreadID      string `json:"thread_id"`
	EpochState    string `json:"epoch_state"`
	ModelProvider string `json:"model_provider,omitempty"`
	Model         string `json:"model,omitempty"`
	Effort        string `json:"effort,omitempty"`
}

// EnableSessionThreadOperator registers the operator-only epoch thread
// routes. It requires the Session runtime operator routes.
func (s *Server) EnableSessionThreadOperator(service SessionThreadService) error {
	if service == nil {
		return errors.New("Session thread service is not configured")
	}
	if s.sessionOperatorToken == "" {
		return errors.New("Session runtime operator routes are not enabled")
	}
	if s.sessionThread != nil {
		return errors.New("Session thread operator routes are already enabled")
	}
	s.sessionThread = service
	s.route("POST /internal/v1/session-runtimes/{session}/{epoch}/thread", authSessionOperator, "", s.operatorOnly(sessionThreadAction("start thread", service.StartThread)))
	s.route("POST /internal/v1/session-runtimes/{session}/{epoch}/thread/reconcile", authSessionOperator, "", s.operatorOnly(sessionThreadAction("reconcile thread", service.Reconcile)))
	s.route("GET /internal/v1/session-runtimes/{session}/{epoch}/thread", authSessionOperator, "", s.operatorOnly(sessionThreadAction("verify thread", service.VerifyThread)))
	return nil
}

// sessionThreadAction runs detached from the HTTP client: a dropped
// connection must not cancel a thread/start and manufacture an UNKNOWN.
func sessionThreadAction(operation string, action func(context.Context, string, string) (sessionthread.Thread, error)) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		sessionID, epochID, ok := operatorPath(writer, request)
		if !ok {
			return
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(request.Context()), sessionAccountTimeout)
		defer cancel()
		thread, err := action(ctx, sessionID, epochID)
		if err != nil {
			writeSessionThreadError(writer, operation, err)
			return
		}
		writeJSON(writer, http.StatusOK, sessionThreadView{ThreadID: thread.ThreadID, EpochState: thread.State, ModelProvider: thread.Pin.ModelProvider, Model: thread.Pin.Model, Effort: thread.Pin.Effort})
	}
}

// writeSessionThreadError never returns the raw error; it is logged
// server-side only.
func writeSessionThreadError(writer http.ResponseWriter, operation string, err error) {
	status, code := http.StatusBadGateway, "guest_unavailable"
	switch {
	case errors.Is(err, store.ErrSessionThreadIdentityUnverified):
		status, code = http.StatusConflict, "account_identity_unverified"
	case errors.Is(err, sessionadmission.ErrBusy):
		status, code = http.StatusConflict, "operation_in_progress"
	case errors.Is(err, store.ErrSessionLoginFenced):
		status, code = http.StatusConflict, "login_cleanup_unresolved"
	case errors.Is(err, store.ErrLifecycleConflict):
		status, code = http.StatusConflict, "epoch_state_conflict"
	case errors.Is(err, sessionthread.ErrThreadUnknown):
		status, code = http.StatusAccepted, "outcome_unknown"
	case errors.Is(err, sessionthread.ErrNotLoggedIn):
		status, code = http.StatusConflict, "not_logged_in"
	case errors.Is(err, sessionthread.ErrEpochState), errors.Is(err, store.ErrSessionThreadState):
		status, code = http.StatusConflict, "epoch_state_conflict"
	case errors.Is(err, sessionthread.ErrRuntimeNotReady), errors.Is(err, sessionruntime.ErrRuntimeNotReady):
		status, code = http.StatusConflict, "runtime_not_ready"
	case errors.Is(err, store.ErrSessionNotFound), errors.Is(err, store.ErrSessionRuntimeBindingNotFound):
		status, code = http.StatusNotFound, "not_found"
	}
	if status != http.StatusNotFound {
		log.Printf("Session thread operator %s failed (%s): %v", operation, code, err)
	}
	writeJSON(writer, status, map[string]string{"error": code})
}
