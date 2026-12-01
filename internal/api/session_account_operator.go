package api

import (
	"context"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/codexsession"
	"github.com/WilliamLi0623/agent-homelab/internal/sessionaccount"
	"github.com/WilliamLi0623/agent-homelab/internal/sessionadmission"
	"github.com/WilliamLi0623/agent-homelab/internal/sessionruntime"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// sessionAccountTimeout bounds opening a guest App Server for one operator
// account request. A started login then runs detached from the request.
const sessionAccountTimeout = time.Minute

// SessionAccountService drives the guest Codex login of a Session runtime.
type SessionAccountService interface {
	StartLogin(ctx context.Context, sessionID, epochID string) (sessionaccount.Challenge, error)
	LoginStatus(sessionID, epochID, loginID string) (sessionaccount.LoginStatus, error)
	ReadAccount(ctx context.Context, sessionID, epochID string) (codexsession.AppServerAccount, error)
	DefaultModel(ctx context.Context, sessionID, epochID string) (codexsession.AppServerModel, error)
}

type sessionLoginView struct {
	LoginID         string    `json:"login_id"`
	VerificationURL string    `json:"verification_url"`
	UserCode        string    `json:"user_code"`
	ExpiresAt       time.Time `json:"expires_at"`
}

type sessionLoginStatusView struct {
	LoginID string `json:"login_id"`
	Status  string `json:"status"`
}

type sessionAccountView struct {
	LoggedIn           bool   `json:"logged_in"`
	Type               string `json:"type,omitempty"`
	PlanType           string `json:"plan_type,omitempty"`
	RequiresOpenAIAuth bool   `json:"requires_openai_auth"`
}

// EnableSessionAccountOperator registers the operator-only guest login and
// account routes. It requires the Session runtime operator routes, whose
// bearer token it shares.
func (s *Server) EnableSessionAccountOperator(service SessionAccountService) error {
	if service == nil {
		return errors.New("Session account service is not configured")
	}
	if s.sessionOperatorToken == "" {
		return errors.New("Session runtime operator routes are not enabled")
	}
	if s.sessionAccount != nil {
		return errors.New("Session account operator routes are already enabled")
	}
	s.sessionAccount = service
	s.route("POST /internal/v1/session-runtimes/{session}/{epoch}/account/login", authSessionOperator, "", s.operatorOnly(s.startSessionLogin))
	s.route("GET /internal/v1/session-runtimes/{session}/{epoch}/account/login/{login}", authSessionOperator, "", s.operatorOnly(s.readSessionLogin))
	s.route("GET /internal/v1/session-runtimes/{session}/{epoch}/account", authSessionOperator, "", s.operatorOnly(s.readSessionAccount))
	s.route("GET /internal/v1/session-runtimes/{session}/{epoch}/account/default-model", authSessionOperator, "", s.operatorOnly(s.readSessionDefaultModel))
	return nil
}

// startSessionLogin returns the one-time user code to the operator only. The
// code is never logged and the response is not cacheable.
func (s *Server) startSessionLogin(writer http.ResponseWriter, request *http.Request) {
	sessionID, epochID, ok := operatorPath(writer, request)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(request.Context()), sessionAccountTimeout)
	defer cancel()
	challenge, err := s.sessionAccount.StartLogin(ctx, sessionID, epochID)
	if err != nil {
		writeSessionAccountError(writer, "start guest login", err)
		return
	}
	writer.Header().Set("Cache-Control", "no-store")
	writeJSON(writer, http.StatusCreated, sessionLoginView{LoginID: challenge.LoginID, VerificationURL: challenge.VerificationURL, UserCode: challenge.UserCode, ExpiresAt: challenge.ExpiresAt.UTC()})
}

func (s *Server) readSessionLogin(writer http.ResponseWriter, request *http.Request) {
	sessionID, epochID, ok := operatorPath(writer, request)
	if !ok {
		return
	}
	loginID := request.PathValue("login")
	if !validOperatorIdentifier(loginID) {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	status, err := s.sessionAccount.LoginStatus(sessionID, epochID, loginID)
	if err != nil {
		writeSessionAccountError(writer, "read guest login", err)
		return
	}
	writeJSON(writer, http.StatusOK, sessionLoginStatusView{LoginID: loginID, Status: string(status)})
}

func (s *Server) readSessionAccount(writer http.ResponseWriter, request *http.Request) {
	sessionID, epochID, ok := operatorPath(writer, request)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(request.Context(), sessionAccountTimeout)
	defer cancel()
	account, err := s.sessionAccount.ReadAccount(ctx, sessionID, epochID)
	if errors.Is(err, codexsession.ErrAccountNotLoggedIn) {
		writeJSON(writer, http.StatusOK, sessionAccountView{LoggedIn: false, RequiresOpenAIAuth: true})
		return
	}
	if err != nil {
		writeSessionAccountError(writer, "read guest account", err)
		return
	}
	writeJSON(writer, http.StatusOK, sessionAccountView{LoggedIn: true, Type: account.Type, PlanType: account.PlanType, RequiresOpenAIAuth: account.RequiresOpenAIAuth})
}

type sessionDefaultModelView struct {
	Model                     string   `json:"model"`
	DefaultReasoningEffort    string   `json:"default_reasoning_effort,omitempty"`
	SupportedReasoningEfforts []string `json:"supported_reasoning_efforts"`
}

func (s *Server) readSessionDefaultModel(writer http.ResponseWriter, request *http.Request) {
	sessionID, epochID, ok := operatorPath(writer, request)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(request.Context(), sessionAccountTimeout)
	defer cancel()
	model, err := s.sessionAccount.DefaultModel(ctx, sessionID, epochID)
	if err != nil {
		writeSessionAccountError(writer, "read guest default model", err)
		return
	}
	efforts := model.SupportedReasoningEfforts
	if efforts == nil {
		efforts = []string{}
	}
	writeJSON(writer, http.StatusOK, sessionDefaultModelView{Model: model.Model, DefaultReasoningEffort: model.DefaultReasoningEffort, SupportedReasoningEfforts: efforts})
}

// writeSessionAccountError never returns the raw error; App Server errors may
// carry guest details and are logged server-side only.
func writeSessionAccountError(writer http.ResponseWriter, operation string, err error) {
	status, code := http.StatusBadGateway, "guest_unavailable"
	switch {
	case errors.Is(err, store.ErrSessionLoginIdentityPinned):
		status, code = http.StatusConflict, "login_identity_pinned"
	case errors.Is(err, store.ErrSessionLoginFenced):
		status, code = http.StatusConflict, "login_cleanup_unresolved"
	case errors.Is(err, sessionadmission.ErrBusy):
		status, code = http.StatusConflict, "operation_in_progress"
	case errors.Is(err, store.ErrLifecycleConflict):
		status, code = http.StatusConflict, "epoch_state_conflict"
	case errors.Is(err, sessionaccount.ErrLoginInProgress):
		status, code = http.StatusConflict, "login_in_progress"
	case errors.Is(err, sessionaccount.ErrLoginNotFound), errors.Is(err, store.ErrSessionRuntimeBindingNotFound):
		status, code = http.StatusNotFound, "not_found"
	case errors.Is(err, sessionaccount.ErrRuntimeNotReady), errors.Is(err, sessionruntime.ErrRuntimeNotReady):
		status, code = http.StatusConflict, "runtime_not_ready"
	default:
		log.Printf("Session account operator %s failed: %v", operation, err)
	}
	writeJSON(writer, status, map[string]string{"error": code})
}
