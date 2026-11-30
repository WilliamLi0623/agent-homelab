package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/WilliamLi0623/agent-homelab/internal/sessionadmission"
	"github.com/WilliamLi0623/agent-homelab/internal/sessionruntime"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// sessionOperatorTimeout bounds one Controller-owned lifecycle operation,
// including ordered bootstrap. The operation is detached from the HTTP client:
// a dropped connection must not cancel an in-flight Proxmox side effect and
// manufacture an UNKNOWN outcome.
const sessionOperatorTimeout = 30 * time.Minute

const minimumOperatorTokenLength = 32

const operatorReadTimeout = 5 * time.Second

type sessionRuntimeCreateRequest struct {
	SessionID  string `json:"session_id"`
	EpochID    string `json:"epoch_id"`
	BindingID  string `json:"binding_id"`
	Generation string `json:"generation"`
	Title      string `json:"title"`
	Backend    string `json:"backend"`
	IdentityID string `json:"identity_id"`
}

// sessionRuntimeDeleteRequest must opt in: Proxmox destroys the runtime's
// workspace volume with it.
type sessionRuntimeDeleteRequest struct {
	DiscardWorkspace bool `json:"discard_workspace"`
}

type sessionRuntimeReplaceRequest struct {
	Generation string `json:"generation"`
}

type sessionRuntimeView struct {
	BindingID        string    `json:"binding_id"`
	SessionID        string    `json:"session_id"`
	EpochID          string    `json:"epoch_id"`
	VMID             int       `json:"vmid"`
	Generation       string    `json:"generation"`
	State            string    `json:"state"`
	PendingOperation string    `json:"pending_operation"`
	UpdatedAt        time.Time `json:"updated_at"`
}

type sessionRuntimeHistoryView struct {
	VMID       int       `json:"vmid"`
	Generation string    `json:"generation"`
	FinalState string    `json:"final_state"`
	DeletedAt  time.Time `json:"deleted_at"`
}

// EnableSessionRuntimeOperator registers the operator-only Session runtime
// lifecycle routes. They exist only when a Session runtime manager is
// configured and a dedicated bearer token distinct from the routing-state
// token is supplied. This is not the browser Session API.
func (s *Server) EnableSessionRuntimeOperator(token string) error {
	if s.sessionRuntime == nil {
		return errors.New("Session runtime manager is not configured")
	}
	if s.sessionOperatorToken != "" {
		return errors.New("Session runtime operator routes are already enabled")
	}
	if len(token) < minimumOperatorTokenLength || strings.TrimSpace(token) != token {
		return fmt.Errorf("Session operator token must be at least %d characters", minimumOperatorTokenLength)
	}
	if s.routingStateToken != "" && token == s.routingStateToken {
		return errors.New("Session operator token must differ from the routing-state token")
	}
	if s.taskOperatorToken != "" && token == s.taskOperatorToken {
		return errors.New("Session operator token must differ from the task recovery operator token")
	}
	if s.requestAuth.UsesToken(token) {
		return errors.New("Session operator token must differ from Controller principal tokens")
	}
	s.sessionOperatorToken = token
	s.route("POST /internal/v1/session-runtimes", authSessionOperator, "", s.operatorOnly(s.createSessionRuntime))
	s.route("GET /internal/v1/session-runtimes/{session}/{epoch}", authSessionOperator, "", s.operatorOnly(s.readSessionRuntime))
	s.route("POST /internal/v1/session-runtimes/{session}/{epoch}/stop", authSessionOperator, "", s.operatorOnly(s.sessionRuntimeAction(func(ctx context.Context, sessionID, epochID string) error {
		return s.sessionRuntime.Stop(ctx, sessionID, epochID)
	})))
	s.route("POST /internal/v1/session-runtimes/{session}/{epoch}/resume", authSessionOperator, "", s.operatorOnly(s.sessionRuntimeAction(func(ctx context.Context, sessionID, epochID string) error {
		return s.sessionRuntime.Resume(ctx, sessionID, epochID)
	})))
	s.route("POST /internal/v1/session-runtimes/{session}/{epoch}/delete", authSessionOperator, "", s.operatorOnly(s.deleteSessionRuntime))
	s.route("POST /internal/v1/session-runtimes/{session}/{epoch}/reconcile", authSessionOperator, "", s.operatorOnly(s.sessionRuntimeAction(func(ctx context.Context, sessionID, epochID string) error {
		_, err := s.sessionRuntime.Reconcile(ctx, sessionID, epochID)
		return err
	})))
	s.route("POST /internal/v1/session-runtimes/{session}/{epoch}/replace", authSessionOperator, "", s.operatorOnly(s.replaceSessionRuntime))
	return nil
}

func (s *Server) operatorOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		if !authorizedRoutingStateRequest(request, s.sessionOperatorToken) {
			writeJSON(writer, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		next(writer, request)
	}
}

func (s *Server) operatorContext(request *http.Request) (context.Context, context.CancelFunc) {
	timeout := s.sessionOperatorTimeout
	if timeout <= 0 {
		timeout = sessionOperatorTimeout
	}
	return context.WithTimeout(context.WithoutCancel(request.Context()), timeout)
}

func (s *Server) createSessionRuntime(writer http.ResponseWriter, request *http.Request) {
	var input sessionRuntimeCreateRequest
	if !decodeOperatorBody(writer, request, &input) {
		return
	}
	for _, value := range []string{input.SessionID, input.EpochID, input.BindingID, input.Generation, input.IdentityID} {
		if !validOperatorIdentifier(value) {
			writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
			return
		}
	}
	if strings.TrimSpace(input.Title) == "" || len(input.Title) > 200 || !printable(input.Title) || (input.Backend != "codex-a" && input.Backend != "codex-b" && input.Backend != "spark-glm") {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	ctx, cancel := s.operatorContext(request)
	defer cancel()
	if err := s.ensureOperatorSessionEpoch(ctx, input); err != nil {
		s.writeSessionRuntimeResult(ctx, writer, input.SessionID, input.EpochID, "create", err)
		return
	}
	_, err := s.sessionRuntime.Create(ctx, sessionruntime.CreateRequest{ID: input.BindingID, SessionID: input.SessionID, EpochID: input.EpochID, Generation: input.Generation})
	s.writeSessionRuntimeResult(ctx, writer, input.SessionID, input.EpochID, "create", err)
}

// ensureOperatorSessionEpoch idempotently creates the logical Session and its
// first epoch, or verifies an exact existing match. New epochs on an existing
// Session belong to the handoff state machine, not this operator route.
func (s *Server) ensureOperatorSessionEpoch(ctx context.Context, input sessionRuntimeCreateRequest) error {
	err := s.ensureOperatorSessionEpochOnce(ctx, input)
	var raced operatorCreateRace
	if errors.As(err, &raced) {
		// A concurrent create inserted the same row first; re-read and require
		// an exact match instead of surfacing a raw constraint error.
		err = s.ensureOperatorSessionEpochOnce(ctx, input)
		if errors.As(err, &raced) {
			return fmt.Errorf("concurrent Session creation did not converge: %w", store.ErrSessionRuntimeBindingConflict)
		}
	}
	return err
}

// operatorCreateRace marks an insert that lost to a concurrent request. It is
// never reported to the caller directly.
type operatorCreateRace struct{ err error }

func (r operatorCreateRace) Error() string { return r.err.Error() }
func (r operatorCreateRace) Unwrap() error { return r.err }

// isConstraintViolation recognises the SQLite primary-key/unique failure (TEXT
// primary keys report as UNIQUE) of an
// insert that lost to a concurrent identical request. Any other insert error
// (busy, I/O, deadline) is a genuine failure, not a race.
func isConstraintViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

func asCreateRace(err error) error {
	if isConstraintViolation(err) {
		return operatorCreateRace{err: err}
	}
	return err
}

func (s *Server) ensureOperatorSessionEpochOnce(ctx context.Context, input sessionRuntimeCreateRequest) error {
	now := time.Now().UTC()
	session, err := s.store.GetSession(ctx, input.SessionID)
	if errors.Is(err, store.ErrSessionNotFound) {
		if err := s.store.CreateSession(ctx, store.Session{ID: input.SessionID, Title: input.Title, State: "PROVISIONING", PreferredBackend: input.Backend, CreatedAt: now, UpdatedAt: now}); err != nil {
			return asCreateRace(err)
		}
	} else if err != nil {
		return err
	} else if session.Title != input.Title || session.PreferredBackend != input.Backend {
		return fmt.Errorf("Session exists with a different title or backend: %w", store.ErrSessionRuntimeBindingConflict)
	}
	epochs, err := s.store.ListSessionEpochs(ctx, input.SessionID)
	if err != nil {
		return err
	}
	for _, epoch := range epochs {
		if epoch.ID == input.EpochID {
			if epoch.Backend != input.Backend || epoch.IdentityID != input.IdentityID {
				return fmt.Errorf("Session epoch exists with a different backend or identity: %w", store.ErrSessionRuntimeBindingConflict)
			}
			return nil
		}
	}
	if len(epochs) != 0 {
		return fmt.Errorf("additional epochs require the handoff state machine: %w", store.ErrSessionRuntimeBindingConflict)
	}
	if err := s.store.CreateSessionEpoch(ctx, store.SessionEpoch{ID: input.EpochID, SessionID: input.SessionID, Sequence: 1, Backend: input.Backend, IdentityID: input.IdentityID, State: "STARTING", StartedAt: now}); err != nil {
		return asCreateRace(err)
	}
	return nil
}

func (s *Server) readSessionRuntime(writer http.ResponseWriter, request *http.Request) {
	sessionID, epochID, ok := operatorPath(writer, request)
	if !ok {
		return
	}
	ctx, cancel := s.operatorContext(request)
	defer cancel()
	s.writeSessionRuntimeResult(ctx, writer, sessionID, epochID, "read", nil)
}

func (s *Server) replaceSessionRuntime(writer http.ResponseWriter, request *http.Request) {
	sessionID, epochID, ok := operatorPath(writer, request)
	if !ok {
		return
	}
	var input sessionRuntimeReplaceRequest
	if !decodeOperatorBody(writer, request, &input) {
		return
	}
	if !validOperatorIdentifier(input.Generation) {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	ctx, cancel := s.operatorContext(request)
	defer cancel()
	_, err := s.sessionRuntime.Replace(ctx, sessionID, epochID, input.Generation)
	s.writeSessionRuntimeResult(ctx, writer, sessionID, epochID, "replace", err)
}

func (s *Server) deleteSessionRuntime(writer http.ResponseWriter, request *http.Request) {
	sessionID, epochID, ok := operatorPath(writer, request)
	if !ok {
		return
	}
	var input sessionRuntimeDeleteRequest
	if !decodeOperatorBody(writer, request, &input) {
		return
	}
	ctx, cancel := s.operatorContext(request)
	defer cancel()
	s.writeSessionRuntimeResult(ctx, writer, sessionID, epochID, "delete", s.sessionRuntime.Delete(ctx, sessionID, epochID, input.DiscardWorkspace))
}

func (s *Server) sessionRuntimeAction(action func(context.Context, string, string) error) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		sessionID, epochID, ok := operatorPath(writer, request)
		if !ok {
			return
		}
		ctx, cancel := s.operatorContext(request)
		defer cancel()
		s.writeSessionRuntimeResult(ctx, writer, sessionID, epochID, request.URL.Path[strings.LastIndex(request.URL.Path, "/")+1:], action(ctx, sessionID, epochID))
	}
}

// writeSessionRuntimeResult always reports the persisted binding, never the
// raw infrastructure error, which is logged server-side only.
func (s *Server) writeSessionRuntimeResult(ctx context.Context, writer http.ResponseWriter, sessionID, epochID, operation string, opErr error) {
	// Report persisted state even when the operation context has expired.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), operatorReadTimeout)
	defer cancel()
	status, code := http.StatusOK, ""
	if opErr != nil {
		status, code = classifySessionRuntimeError(opErr)
		if code == "outcome_unknown" && !errors.Is(opErr, sessionruntime.ErrOutcomeUnknown) && !s.sideEffectMayBePending(ctx, sessionID, epochID, operation) {
			// A timed-out read-only step (pre-reservation probe or reconcile
			// observation) changed nothing; it is safe to try again.
			status, code = http.StatusServiceUnavailable, "retryable"
		}
		log.Printf("Session runtime operator %s session=%q epoch=%q failed (%s): %v", operation, sessionID, epochID, code, opErr)
	}
	response := map[string]any{}
	if code != "" {
		response["error"] = code
	}
	binding, err := s.store.GetSessionRuntimeBinding(ctx, sessionID, epochID)
	if err == nil {
		response["runtime"] = sessionRuntimeView{BindingID: binding.ID, SessionID: binding.SessionID, EpochID: binding.EpochID, VMID: binding.VMID, Generation: binding.Generation, State: binding.State, PendingOperation: binding.PendingOperation, UpdatedAt: binding.UpdatedAt}
		history, historyErr := s.store.ListSessionRuntimeBindingHistory(ctx, sessionID, epochID)
		if historyErr != nil {
			log.Printf("Session runtime operator history session=%q epoch=%q: %v", sessionID, epochID, historyErr)
		}
		views := make([]sessionRuntimeHistoryView, 0, len(history))
		for _, entry := range history {
			views = append(views, sessionRuntimeHistoryView{VMID: entry.VMID, Generation: entry.Generation, FinalState: entry.FinalState, DeletedAt: entry.DeletedAt})
		}
		response["history"] = views
		if pending, pendingErr := s.store.GetPendingSessionRuntimeReplacement(ctx, binding.ID); pendingErr == nil {
			response["pending_replacement"] = map[string]any{
				"source_generation":          pending.SourceGeneration,
				"target_generation":          pending.TargetGeneration,
				"phase":                      pending.Phase,
				"source_vmid":                pending.VMID,
				"target_vmid":                pending.TargetVMID,
				"source_workspace_volume_id": pending.WorkspaceVolumeID,
				"target_workspace_volume_id": pending.TargetWorkspaceVolumeID,
			}
		}
	} else if opErr == nil {
		status, code = classifySessionRuntimeError(err)
		response["error"] = code
	}
	writeJSON(writer, status, response)
}

// sideEffectMayBePending reports whether a context error could have
// interrupted an infrastructure side effect: only a mutating operation whose
// binding exists and is UNKNOWN or still in a transient state qualifies.
func (s *Server) sideEffectMayBePending(ctx context.Context, sessionID, epochID, operation string) bool {
	if operation == "reconcile" || operation == "read" {
		return false
	}
	binding, err := s.store.GetSessionRuntimeBinding(ctx, sessionID, epochID)
	if err != nil {
		return !errors.Is(err, store.ErrSessionRuntimeBindingNotFound)
	}
	switch binding.State {
	case "READY", "STOPPED", "DELETED", "FAILED":
		return false
	default:
		return true
	}
}

func classifySessionRuntimeError(err error) (int, string) {
	switch {
	case errors.Is(err, sessionadmission.ErrBusy):
		return http.StatusConflict, "operation_in_progress"
	case errors.Is(err, store.ErrSessionLoginFenced):
		return http.StatusConflict, "login_cleanup_unresolved"
	case errors.Is(err, store.ErrIssuanceQuarantined):
		return http.StatusConflict, "issuance_quarantined"
	case errors.Is(err, store.ErrLifecycleConflict):
		return http.StatusConflict, "epoch_state_conflict"
	case errors.Is(err, store.ErrSessionBootstrapConflict):
		return http.StatusConflict, "bootstrap_unresolved"
	case errors.Is(err, sessionruntime.ErrOutcomeUnknown), errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		// A deadline may interrupt a request whose Proxmox task still runs.
		return http.StatusAccepted, "outcome_unknown"
	case errors.Is(err, sessionruntime.ErrReconciliationNeeded):
		return http.StatusConflict, "reconciliation_needed"
	case errors.Is(err, store.ErrSessionRuntimeBindingNotFound), errors.Is(err, store.ErrSessionNotFound):
		return http.StatusNotFound, "not_found"
	case errors.Is(err, sessionruntime.ErrInvalidConfig), errors.Is(err, store.ErrSessionRuntimeBindingInvalid), errors.Is(err, store.ErrSessionInvalid):
		return http.StatusBadRequest, "invalid_request"
	case errors.Is(err, sessionruntime.ErrWorkspaceRetained):
		return http.StatusConflict, "workspace_retained"
	case errors.Is(err, sessionruntime.ErrVMIDOccupied):
		return http.StatusConflict, "vmid_occupied"
	case errors.Is(err, sessionruntime.ErrRuntimeNotReady):
		return http.StatusConflict, "runtime_not_ready"
	case errors.Is(err, store.ErrSessionRuntimeBindingConflict):
		return http.StatusConflict, "conflict"
	default:
		return http.StatusInternalServerError, "internal_error"
	}
}

func decodeOperatorBody(writer http.ResponseWriter, request *http.Request, target any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(writer, request.Body, 4<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeJSON(writer, http.StatusRequestEntityTooLarge, map[string]string{"error": "request_too_large"})
			return false
		}
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return false
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return false
	}
	return true
}

func operatorPath(writer http.ResponseWriter, request *http.Request) (string, string, bool) {
	sessionID, epochID := request.PathValue("session"), request.PathValue("epoch")
	if !validOperatorIdentifier(sessionID) || !validOperatorIdentifier(epochID) {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return "", "", false
	}
	return sessionID, epochID, true
}

// validOperatorIdentifier accepts bounded opaque identifiers without spaces,
// path separators, or control characters.
func validOperatorIdentifier(value string) bool {
	if value == "" || len(value) > 128 {
		return false
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' || r == ':') {
			return false
		}
	}
	return true
}

func printable(value string) bool {
	for _, r := range value {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}
