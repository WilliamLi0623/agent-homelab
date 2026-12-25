package api

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/controllerauth"
	"github.com/WilliamLi0623/agent-homelab/internal/controllercustody"
	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/modelrouter"
	"github.com/WilliamLi0623/agent-homelab/internal/orchestrator"
	"github.com/WilliamLi0623/agent-homelab/internal/sessionruntime"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
	"github.com/WilliamLi0623/agent-homelab/internal/workflowcontract"
)

const workerCommitBoundary = "\n\nExecution contract: use the terminal tool to perform and verify the requested changes. Do not run git commit or git push; the worker wrapper validates the workspace and creates the local commit."

type Dispatcher interface {
	Dispatch(context.Context, orchestrator.Request) (orchestrator.Dispatch, error)
}

type Completer interface {
	Complete(context.Context, orchestrator.CompletionInput) (store.CompletionRecord, error)
}

type ReleaseReconciler interface {
	ReconcileRelease(context.Context, orchestrator.Claim, store.ReleaseObservation) error
}

type AttemptMessageSender interface {
	SendMessageForAttempt(context.Context, string, string) error
}

type dispatchRequest struct {
	AttemptID         string   `json:"attempt_id"`
	Prompt            string   `json:"prompt"`
	ValidationCommand []string `json:"validation_command,omitempty"`
}

type completeRequest struct {
	Branch            string   `json:"branch"`
	ValidationCommand []string `json:"validation_command"`
}

type dispatchResponse struct {
	TaskID    string `json:"task_id"`
	AttemptID string `json:"attempt_id"`
	ClaimID   string `json:"claim_id"`
	VMID      int    `json:"vmid"`
	JobID     string `json:"job_id"`
	State     string `json:"state"`
}
type Server struct {
	store             *store.Store
	dispatcher        Dispatcher
	completer         Completer
	releaser          ReleaseReconciler
	messageSender     AttemptMessageSender
	canceller         TaskCancellationService
	routingStateToken string
	// sessionOperatorToken gates the operator-only Session runtime routes.
	sessionOperatorToken string
	// taskOperatorToken gates the task/attempt/release recovery routes. It is
	// a dedicated break-glass scope: the Session operator and routing-state
	// tokens never authorize recovery, and recovery never authorizes them.
	taskOperatorToken string
	// sessionOperatorTimeout bounds one operator lifecycle operation.
	sessionOperatorTimeout time.Duration
	routeConfig            modelrouter.RouteConfig
	requireRoute           bool
	sessionRuntime         *sessionruntime.Manager
	sessionAccount         SessionAccountService
	sessionThread          SessionThreadService
	mux                    *routeMux
	requestAuth            *controllerauth.Authenticator
	authAudit              *requestAuthAudit
	rateLimiter            *principalRateLimiter
	custody                *controllercustody.Store
	toolchains             []string
	workflowEnabled        bool
	workflowAllowlist      *workflowcontract.Allowlist
	workflowReader         func(context.Context, string, string) ([]byte, bool, error)
	sseHeartbeat           time.Duration
	// intakePaused refuses every work-creating route (see intakeRoute). It
	// is set from deployment configuration before serving and never cleared.
	intakePaused atomic.Bool
	intakeRoutes []string
}

type createTaskRequest struct {
	Repository     string `json:"repository"`
	BaseRef        string `json:"base_ref"`
	Objective      string `json:"objective"`
	Profile        string `json:"profile"`
	ModelProfile   string `json:"model_profile"`
	IdempotencyKey string `json:"idempotency_key"`
}

type taskResponse struct {
	ID             string `json:"id"`
	Repository     string `json:"repository"`
	BaseRef        string `json:"base_ref"`
	Objective      string `json:"objective"`
	ExecutionClass string `json:"execution_class"`
	State          string `json:"state"`
	CreatedAt      string `json:"created_at,omitempty"`
	IdempotencyKey string `json:"idempotency_key,omitempty"`
}

type createTaskResponse struct {
	Task           taskResponse `json:"task"`
	IdempotencyKey string       `json:"idempotency_key,omitempty"`
}

type listTasksResponse struct {
	Tasks []taskResponse `json:"tasks"`
}

type statusResponse struct {
	Controller   string   `json:"controller"`
	Tasks        int      `json:"tasks"`
	IntakePaused bool     `json:"intake_paused"`
	Toolchains   []string `json:"toolchains,omitempty"`
}

type messageRequest struct {
	Body string `json:"body"`
}

type continuationRequest struct {
	AttemptID      string `json:"attempt_id"`
	Body           string `json:"body"`
	IdempotencyKey string `json:"idempotency_key"`
}

type continuationResponse struct {
	ID             string `json:"id"`
	TaskID         string `json:"task_id"`
	AttemptID      string `json:"attempt_id"`
	IdempotencyKey string `json:"idempotency_key"`
	State          string `json:"state"`
	ErrorSummary   string `json:"error_summary,omitempty"`
}

type eventResponse struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	CreatedAt string `json:"created_at"`
}

type listEventsResponse struct {
	Events []eventResponse `json:"events"`
}

type messageResponse struct {
	ID        string `json:"id"`
	Role      string `json:"role"`
	Body      string `json:"body"`
	CreatedAt string `json:"created_at"`
}

type listMessagesResponse struct {
	Messages []messageResponse `json:"messages"`
}

type attemptRouteResponse struct {
	Mode            string `json:"mode"`
	Generation      int64  `json:"generation"`
	Provider        string `json:"provider"`
	Model           string `json:"model"`
	ReasoningEffort string `json:"reasoning_effort"`
}

type attemptResponse struct {
	ID           string `json:"id"`
	Number       int    `json:"number"`
	ModelProfile string `json:"model_profile"`
	State        string `json:"state"`
	// Read-only, enumerated worker failure tokens from the attempt's failed
	// turn receipt (for example setup_failed and source.budget/tool_unsupported:git).
	FailureCode   string                `json:"failure_code,omitempty"`
	FailureDetail string                `json:"failure_detail,omitempty"`
	Route         *attemptRouteResponse `json:"route,omitempty"`
}

type retryTaskResponse struct {
	Task    taskResponse    `json:"task"`
	Attempt attemptResponse `json:"attempt"`
}

type listAttemptsResponse struct {
	Attempts []attemptResponse `json:"attempts"`
}

type reconcileAttemptRequest struct {
	Outcome         string `json:"outcome"`
	Confirmation    string `json:"confirmation"`
	EvidenceRef     string `json:"evidence_ref"`
	ExpectedTaskID  string `json:"expected_task_id"`
	ExpectedAttempt string `json:"expected_attempt_id"`
	ExpectedOutcome string `json:"expected_outcome"`
}

type reconcileReleaseRequest struct {
	VMID         int    `json:"vmid"`
	Generation   string `json:"generation"`
	KubeNode     string `json:"kube_node"`
	Proof        string `json:"proof"`
	ExpectedStep string `json:"expected_step"`
	Resolution   string `json:"resolution"`
	Nonce        string `json:"nonce"`
	// ExpectedUpdatedAt echoes the progress row's updated_at from the
	// operator's observation read, binding the confirmation to that exact
	// UNKNOWN occurrence.
	ExpectedUpdatedAt string `json:"expected_updated_at"`
	Confirmation      string `json:"confirmation"`
	EvidenceRef       string `json:"evidence_ref"`
}

type startAttemptRequest struct {
	Profile      string `json:"profile"`
	ModelProfile string `json:"model_profile"`
}

type routingStateRequest struct {
	Mode       string `json:"mode"`
	ObservedAt string `json:"observed_at"`
	Generation int64  `json:"generation"`
}

func NewServer(database *store.Store) *Server {
	return NewServerWithDispatcher(database, nil)
}

func NewServerWithDispatcher(database *store.Store, dispatcher Dispatcher) *Server {
	return NewServerWithDispatcherAndCompletion(database, dispatcher, nil)
}

func NewServerWithDispatcherAndCompletion(database *store.Store, dispatcher Dispatcher, completer Completer) *Server {
	return NewServerWithDispatcherCompletionAndRelease(database, dispatcher, completer, nil)
}

func NewServerWithDispatcherCompletionAndRelease(database *store.Store, dispatcher Dispatcher, completer Completer, releaser ReleaseReconciler) *Server {
	return NewServerWithDispatcherCompletionReleaseAndMessageSender(database, dispatcher, completer, releaser, nil)
}

func NewServerWithDispatcherCompletionReleaseAndMessageSender(database *store.Store, dispatcher Dispatcher, completer Completer, releaser ReleaseReconciler, messageSender AttemptMessageSender) *Server {
	return NewServerWithRoutingStateToken(database, dispatcher, completer, releaser, messageSender, "")
}

// NewServerWithRoutingStateToken enables the private quota-state endpoint only
// when a dedicated bearer token is configured.
func NewServerWithRoutingStateToken(database *store.Store, dispatcher Dispatcher, completer Completer, releaser ReleaseReconciler, messageSender AttemptMessageSender, routingStateToken string) *Server {
	return NewServerWithRoutingStateAndRoutes(database, dispatcher, completer, releaser, messageSender, routingStateToken, modelrouter.RouteConfig{}, false)
}

// NewServerWithRoutingStateAndRoutes enables authoritative mode publication
// and requires every new/retried attempt to receive a validated route snapshot.
func NewServerWithRoutingStateAndRoutes(database *store.Store, dispatcher Dispatcher, completer Completer, releaser ReleaseReconciler, messageSender AttemptMessageSender, routingStateToken string, routeConfig modelrouter.RouteConfig, requireRoute bool) *Server {
	return NewServerWithRoutingStateAndRoutesAndSessionRuntime(database, dispatcher, completer, releaser, messageSender, routingStateToken, routeConfig, requireRoute, nil)
}

// NewServerWithRoutingStateAndRoutesAndSessionRuntime binds the Controller-owned
// persistent Session runtime manager without changing task routes or enabling
// Session API endpoints before their authorization layer is implemented.
func NewServerWithRoutingStateAndRoutesAndSessionRuntime(database *store.Store, dispatcher Dispatcher, completer Completer, releaser ReleaseReconciler, messageSender AttemptMessageSender, routingStateToken string, routeConfig modelrouter.RouteConfig, requireRoute bool, sessionManager *sessionruntime.Manager) *Server {
	server := &Server{store: database, dispatcher: dispatcher, completer: completer, releaser: releaser, messageSender: messageSender, routingStateToken: routingStateToken, routeConfig: routeConfig, requireRoute: requireRoute, sessionRuntime: sessionManager, mux: newRouteMux()}
	server.route("GET /v1/health", authPublic, "", server.health)
	server.route("GET /v1/ready", authPublic, "", server.ready)
	server.route("GET /v1/status", authPrincipal, "read", server.status)
	server.intakeRoute("POST /v1/tasks", authPrincipal, "task-write", server.createTask)
	server.route("GET /v1/tasks", authPrincipal, "read", server.listTasks)
	server.route("GET /v1/tasks/by-idempotency-key", authPrincipal, "read", server.getTaskByIdempotencyKey)
	server.route("GET /v1/tasks/{id}", authPrincipal, "read", server.getTask)
	server.route("GET /v1/tasks/{id}/attempts", authPrincipal, "read", server.listAttempts)
	server.route("GET /v1/tasks/{id}/attempts/{attemptID}/diff", authPrincipal, "read", server.getAttemptDiff)
	server.intakeRoute("POST /v1/tasks/{id}/messages", authPrincipal, "task-write", server.appendMessage)
	server.intakeRoute("POST /v1/tasks/{id}/turns", authPrincipal, "turn", server.continueTask)
	server.route("GET /v1/tasks/{id}/messages", authPrincipal, "read", server.listMessages)
	server.route("GET /v1/tasks/{id}/events", authPrincipal, "read", server.listEvents)
	server.route("GET /v1/tasks/{id}/events/stream", authPrincipal, "read", server.streamEvents)
	server.route("POST /v1/tasks/{id}/cancel", authPrincipal, "task-cancel", server.cancelTask)
	server.route("POST /v1/tasks/{id}/cancellations", authPrincipal, "task-cancel", server.createCancellation)
	server.intakeRoute("POST /v1/tasks/{id}/attempts", authPrincipal, "attempt-write", server.startAttempt)
	server.intakeRoute("POST /v1/tasks/{id}/dispatch", authPrincipal, "dispatch", server.dispatchTask)
	server.route("POST /v1/tasks/{id}/attempts/{attemptID}/complete", authPrincipal, "complete", server.completeAttempt)
	server.intakeRoute("POST /v1/tasks/{id}/retry", authPrincipal, "attempt-write", server.retryTask)
	server.route("POST /v1/tasks/{id}/attempts/{attemptID}/reconcile", authTaskRecovery, "", server.taskRecoveryOnly(server.reconcileAttempt))
	server.route("POST /v1/tasks/{id}/attempts/{attemptID}/release/reconcile", authTaskRecovery, "", server.taskRecoveryOnly(server.reconcileRelease))
	server.route("GET /v1/tasks/{id}/attempts/{attemptID}/recovery", authTaskRecovery, "", server.taskRecoveryOnly(server.observeRecovery))
	server.route("GET /v1/recovery/legacy-unknown", authTaskRecovery, "", server.taskRecoveryOnly(server.listLegacyUnknown))
	server.route("POST /v1/recovery/legacy-unknown/settlements", authTaskRecovery, "", server.taskRecoveryOnly(server.settleLegacyUnknown))
	server.route("GET /v1/recovery/legacy-unknown/settlements/{nonce}", authTaskRecovery, "", server.taskRecoveryOnly(server.readLegacySettlement))
	server.route("GET /v1/recovery/legacy-unknown/tasks", authTaskRecovery, "", server.taskRecoveryOnly(server.listLegacyTasks))
	server.route("POST /v1/recovery/legacy-unknown/closures", authTaskRecovery, "", server.taskRecoveryOnly(server.closeLegacyTask))
	if routingStateToken != "" {
		server.route("POST /internal/v1/routing-state", authRoutingState, "", server.setRoutingState)
	}
	return server
}

// EnableTaskRecoveryOperator gates the task/attempt/release recovery routes
// behind a dedicated break-glass bearer token. The token must differ from
// the routing-state and Session operator tokens: recovery scope is never
// shared with normal service identities. Unconfigured recovery stays
// fail-closed at request time.
func (s *Server) EnableTaskRecoveryOperator(token string) error {
	if s.taskOperatorToken != "" {
		return errors.New("task recovery operator routes are already enabled")
	}
	if len(token) < minimumOperatorTokenLength || strings.TrimSpace(token) != token {
		return fmt.Errorf("task recovery operator token must be at least %d characters", minimumOperatorTokenLength)
	}
	if s.routingStateToken != "" && token == s.routingStateToken {
		return errors.New("task recovery operator token must differ from the routing-state token")
	}
	if s.sessionOperatorToken != "" && token == s.sessionOperatorToken {
		return errors.New("task recovery operator token must differ from the Session operator token")
	}
	if s.requestAuth.UsesToken(token) {
		return errors.New("task recovery operator token must differ from Controller principal tokens")
	}
	s.taskOperatorToken = token
	return nil
}

func (s *Server) taskRecoveryOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		if s.taskOperatorToken == "" {
			writeJSON(writer, http.StatusServiceUnavailable, map[string]string{"error": "task recovery operator is not configured"})
			return
		}
		if !authorizedRoutingStateRequest(request, s.taskOperatorToken) {
			writeJSON(writer, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		next(writer, request)
	}
}

func (s *Server) completeAttempt(writer http.ResponseWriter, request *http.Request) {
	if s.completer == nil {
		writeJSON(writer, http.StatusServiceUnavailable, map[string]string{"error": "completion consumer is not configured"})
		return
	}
	var input completeRequest
	if err := decodeRequestBody(writer, request, 1<<20, &input, bodyRules{}); err != nil {
		writeBodyError(writer, err, "validation_command is required")
		return
	}
	if len(input.ValidationCommand) == 0 {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "validation_command is required"})
		return
	}
	taskID := request.PathValue("id")
	attemptID := request.PathValue("attemptID")
	if _, err := s.requireVisibleTask(writer, request, taskID, false); err != nil {
		return
	}
	deterministicBranch := deterministicAttemptBranch(taskID, attemptID)
	if supplied := strings.TrimSpace(input.Branch); supplied != "" && supplied != deterministicBranch {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "branch must match the deterministic attempt branch"})
		return
	}
	record, err := s.completer.Complete(request.Context(), orchestrator.CompletionInput{TaskID: taskID, AttemptID: attemptID, Branch: deterministicBranch, ValidationCommand: input.ValidationCommand})
	if errors.Is(err, orchestrator.ErrCompletionReleasePending) {
		writeJSON(writer, http.StatusAccepted, map[string]any{"completion": record, "release_pending": true})
		return
	}
	if err != nil {
		writeJSON(writer, http.StatusConflict, map[string]string{"error": "attempt completion failed"})
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"completion": record})
}

func (s *Server) setRoutingState(writer http.ResponseWriter, request *http.Request) {
	if !authorizedRoutingStateRequest(request, s.routingStateToken) {
		writeJSON(writer, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}

	var input routingStateRequest
	if err := decodeRequestBody(writer, request, 4<<10, &input, bodyRules{}); err != nil {
		writeBodyError(writer, err, "invalid routing state request")
		return
	}
	observedAt, err := time.Parse(time.RFC3339Nano, input.ObservedAt)
	if err != nil || input.Generation < 1 || (input.Mode != "normal" && input.Mode != "quota_fallback") {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "invalid routing state request"})
		return
	}
	if skew := time.Since(observedAt); skew > 5*time.Minute || skew < -5*time.Minute {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "invalid routing state request"})
		return
	}
	if err := s.store.SetRoutingState(request.Context(), store.RoutingState{Mode: input.Mode, ObservedAt: observedAt.UTC(), Generation: input.Generation}); err != nil {
		if errors.Is(err, store.ErrStaleRoutingState) {
			writeJSON(writer, http.StatusConflict, map[string]string{"error": "stale routing state"})
			return
		}
		if errors.Is(err, store.ErrInvalidRoutingState) {
			writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "invalid routing state request"})
			return
		}
		log.Printf("routing state update failed generation=%d mode=%s: %v", input.Generation, input.Mode, err)
		writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": "routing state update failed"})
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"mode": input.Mode, "generation": input.Generation})
}

func authorizedRoutingStateRequest(request *http.Request, configuredToken string) bool {
	if configuredToken == "" {
		return false
	}
	parts := strings.Fields(request.Header.Get("Authorization"))
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(parts[1]), []byte(configuredToken)) == 1
}

func (s *Server) dispatchTask(writer http.ResponseWriter, request *http.Request) {
	if s.dispatcher == nil {
		writeJSON(writer, http.StatusServiceUnavailable, map[string]string{"error": "dispatcher is not configured"})
		return
	}
	var input dispatchRequest
	if err := decodeRequestBody(writer, request, 1<<20, &input, bodyRules{}); err != nil {
		writeBodyError(writer, err, "attempt_id, prompt, and validation_command are required")
		return
	}
	if strings.TrimSpace(input.AttemptID) == "" || strings.TrimSpace(input.Prompt) == "" || (!s.workflowEnabled && len(input.ValidationCommand) == 0) {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "attempt_id, prompt, and validation_command are required"})
		return
	}
	task, err := s.requireVisibleTask(writer, request, request.PathValue("id"), false)
	if err != nil {
		return
	}
	attempt, err := s.store.GetAttempt(request.Context(), task.ID, input.AttemptID)
	if errors.Is(err, store.ErrAttemptNotFound) {
		writeJSON(writer, http.StatusNotFound, map[string]string{"error": "attempt not found for task"})
		return
	} else if err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": "load attempt failed"})
		return
	}
	validationCommand := input.ValidationCommand
	if s.workflowEnabled {
		var contractPtr *workflowcontract.Contract
		if s.workflowReader != nil {
			raw, found, readErr := s.workflowReader(request.Context(), task.Repository, task.BaseRef)
			if readErr != nil {
				writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "read WORKFLOW.md failed"})
				return
			}
			if found {
				parsed, parseErr := workflowcontract.Parse(raw)
				if parseErr != nil {
					writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "invalid WORKFLOW.md contract"})
					return
				}
				contractPtr = &parsed
			}
		}
		resolvedContract, contractErr := workflowcontract.Resolve(task.Repository, input.ValidationCommand, attempt.ModelProfile, contractPtr, s.workflowAllowlist, s.toolchains)
		if contractErr != nil {
			status := http.StatusBadRequest
			if errors.Is(contractErr, workflowcontract.ErrDisallowedContract) {
				status = http.StatusForbidden
			}
			writeJSON(writer, status, map[string]string{"error": contractErr.Error()})
			return
		}
		validationCommand = resolvedContract.ValidationCommand
	}
	// This preflight rejects stale or cancelled HTTP dispatches before work.
	// The capacity/CREATE/turn transactions still own the final atomic fence.
	if err := s.store.CheckExecutionAdmission(request.Context(), task.ID, attempt.ID); err != nil {
		writeJSON(writer, http.StatusConflict, map[string]string{"error": "attempt cannot be dispatched"})
		return
	}
	var route *modelrouter.ResolvedRoute
	snapshot, routeErr := s.store.GetAttemptRoute(request.Context(), task.ID, attempt.ID)
	if routeErr == nil {
		resolved := resolvedRoute(snapshot)
		if resolved.Role != modelrouter.RoleWorker || modelrouter.ValidateResolvedRoute(resolved) != nil {
			writeJSON(writer, http.StatusConflict, map[string]string{"error": "attempt route snapshot is invalid"})
			return
		}
		route = &resolved
	} else if errors.Is(routeErr, store.ErrAttemptRouteNotFound) {
		if s.requireRoute {
			writeJSON(writer, http.StatusConflict, map[string]string{"error": "attempt has no frozen route snapshot"})
			return
		}
	} else {
		writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": "load attempt route failed"})
		return
	}
	if _, _, err := s.store.EnsureAttemptExecutionSpec(request.Context(), store.AttemptExecutionSpec{
		TaskID: task.ID, AttemptID: input.AttemptID,
		Branch:            deterministicAttemptBranch(task.ID, input.AttemptID),
		ValidationCommand: validationCommand,
	}); err != nil {
		if errors.Is(err, store.ErrExecutionSpecConflict) {
			writeJSON(writer, http.StatusConflict, map[string]string{"error": "attempt execution spec conflicts with prior dispatch"})
			return
		}
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "invalid execution spec"})
		return
	}
	dispatch, err := s.dispatcher.Dispatch(request.Context(), orchestrator.Request{TaskID: task.ID, AttemptID: input.AttemptID, ModelProfile: attempt.ModelProfile, Route: route, Prompt: strings.TrimSpace(input.Prompt) + workerCommitBoundary, Repository: task.Repository, BaseRef: task.BaseRef, WorkspacePath: "/workspace/" + input.AttemptID, ValidationCommand: validationCommand})
	if err != nil {
		log.Printf("task dispatch failed task=%s attempt=%s: %v", task.ID, input.AttemptID, err)
		writeJSON(writer, http.StatusConflict, map[string]string{"error": "task dispatch failed"})
		return
	}
	writeJSON(writer, http.StatusAccepted, dispatchResponse{TaskID: task.ID, AttemptID: input.AttemptID, ClaimID: dispatch.Claim.ID, VMID: dispatch.Claim.VMID, JobID: dispatch.Job.ID, State: string(dispatch.Job.State)})
}

func deterministicAttemptBranch(taskID, attemptID string) string {
	return "refs/heads/codex/" + taskID + "/" + attemptID
}

type recoveryClaimView struct {
	ID         string `json:"id"`
	VMID       int    `json:"vmid"`
	Generation string `json:"generation"`
}

type recoveryProgressView struct {
	Step       string            `json:"step"`
	State      string            `json:"state"`
	Summary    string            `json:"summary"`
	UpdatedAt  string            `json:"updated_at"`
	VMID       int               `json:"vmid"`
	Generation string            `json:"generation"`
	KubeNode   string            `json:"kube_node"`
	Receipt    map[string]string `json:"receipt,omitempty"`
}

type recoveryObservationResponse struct {
	TaskID       string                `json:"task_id"`
	AttemptID    string                `json:"attempt_id"`
	AttemptState string                `json:"attempt_state"`
	AttemptAudit map[string]string     `json:"attempt_audit,omitempty"`
	Claim        *recoveryClaimView    `json:"claim,omitempty"`
	Release      *recoveryProgressView `json:"release,omitempty"`
}

// observeRecovery serves the operator's read-only recovery observation: the
// current attempt state with its settlement audit (if any) and the durable
// capacity claim and release progress (if any). Normal clients never see
// this route; it shares the task-recovery operator gate.
func (s *Server) observeRecovery(writer http.ResponseWriter, request *http.Request) {
	taskID := request.PathValue("id")
	attemptID := request.PathValue("attemptID")
	attempt, err := s.store.GetAttempt(request.Context(), taskID, attemptID)
	if errors.Is(err, store.ErrAttemptNotFound) {
		writeJSON(writer, http.StatusNotFound, map[string]string{"error": "attempt not found"})
		return
	}
	if err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": "load attempt failed"})
		return
	}
	response := recoveryObservationResponse{TaskID: taskID, AttemptID: attemptID, AttemptState: string(attempt.State)}
	if audit, found, err := s.store.GetAttemptReconcileAudit(request.Context(), taskID, attemptID); err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": "load attempt audit failed"})
		return
	} else if found {
		response.AttemptAudit = audit
	}
	if claim, err := s.store.GetCapacityClaim(request.Context(), taskID, attemptID); errors.Is(err, store.ErrCapacityClaimNotFound) {
		// Absent claim: omitted, not an error.
	} else if err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": "load capacity claim failed"})
		return
	} else {
		response.Claim = &recoveryClaimView{ID: claim.ID, VMID: claim.VMID, Generation: claim.Generation}
	}
	progress, err := s.store.GetReleaseProgress(request.Context(), taskID, attemptID)
	if errors.Is(err, store.ErrReleaseProgressNotFound) {
		// Absent progress: omitted, not an error.
	} else if err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": "load release progress failed"})
		return
	} else {
		response.Release = &recoveryProgressView{Step: progress.Step, State: progress.State, Summary: progress.ErrorSummary, UpdatedAt: progress.UpdatedAt, VMID: progress.VMID, Generation: progress.Generation, KubeNode: progress.KubeNode}
	}
	if receipt, found, err := s.store.GetReleaseReconcileAudit(request.Context(), taskID, attemptID); err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": "load release audit failed"})
		return
	} else if found {
		if response.Release == nil {
			response.Release = &recoveryProgressView{}
		}
		response.Release.Receipt = receipt
	}
	writeJSON(writer, http.StatusOK, response)
}

func (s *Server) reconcileAttempt(writer http.ResponseWriter, request *http.Request) {
	var input reconcileAttemptRequest
	if err := decodeRequestBody(writer, request, 1<<20, &input, bodyRules{}); err != nil {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "invalid reconciliation request"})
		return
	}
	outcome := domain.AttemptState(input.Outcome)
	if !isTerminalReconciliationOutcome(outcome) {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "outcome must be a known terminal attempt state"})
		return
	}
	if strings.TrimSpace(input.Confirmation) == "" || strings.TrimSpace(input.EvidenceRef) == "" {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "confirmation and evidence_ref are required"})
		return
	}
	if strings.TrimSpace(input.ExpectedTaskID) != request.PathValue("id") || strings.TrimSpace(input.ExpectedAttempt) != request.PathValue("attemptID") || domain.AttemptState(input.ExpectedOutcome) != outcome {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "expected task, attempt, and outcome must match the requested reconciliation"})
		return
	}
	attempt, err := s.store.ReconcileUnknownAttempt(request.Context(), request.PathValue("id"), request.PathValue("attemptID"), outcome, store.ReconcileAudit{Operator: "task-recovery-operator", Confirmation: strings.TrimSpace(input.Confirmation), EvidenceRef: strings.TrimSpace(input.EvidenceRef)})
	if errors.Is(err, store.ErrAttemptNotFound) {
		writeJSON(writer, http.StatusNotFound, map[string]string{"error": "attempt not found"})
		return
	}
	if err != nil {
		writeJSON(writer, http.StatusConflict, map[string]string{"error": "attempt cannot be reconciled"})
		return
	}
	writeJSON(writer, http.StatusOK, attemptResponse{ID: attempt.ID, Number: attempt.Number, ModelProfile: attempt.ModelProfile, State: string(attempt.State)})
}

func (s *Server) reconcileRelease(writer http.ResponseWriter, request *http.Request) {
	if s.releaser == nil {
		writeJSON(writer, http.StatusServiceUnavailable, map[string]string{"error": "release reconciler is not configured"})
		return
	}
	var input reconcileReleaseRequest
	if err := decodeRequestBody(writer, request, 1<<20, &input, bodyRules{}); err != nil || input.VMID < 3000 || input.VMID > 3899 || strings.TrimSpace(input.Generation) == "" || strings.TrimSpace(input.KubeNode) == "" || strings.TrimSpace(input.Proof) == "" || len(input.Proof) > 2048 {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "vmid, generation, kube_node, and proof are required and valid"})
		return
	}
	if strings.TrimSpace(input.Confirmation) == "" || strings.TrimSpace(input.EvidenceRef) == "" {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "confirmation and evidence_ref are required"})
		return
	}
	if len(input.Confirmation) > 1024 || len(input.EvidenceRef) > 1024 || strings.TrimSpace(input.ExpectedStep) == "" {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "confirmation and evidence_ref must fit the audit record and expected_step must name the observed release step"})
		return
	}
	if !store.ValidReleaseStep(strings.TrimSpace(input.ExpectedStep)) {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "expected_step must name a known release step"})
		return
	}
	if input.Resolution != store.ReleaseResolutionObserved && input.Resolution != store.ReleaseResolutionAbsent {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "resolution must state the observed effect"})
		return
	}
	if strings.TrimSpace(input.Nonce) == "" || len(input.Nonce) > 128 {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "nonce must uniquely identify this observation"})
		return
	}
	if strings.TrimSpace(input.ExpectedUpdatedAt) == "" {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "expected_updated_at must echo the observed progress marker"})
		return
	}
	taskID := request.PathValue("id")
	attemptID := request.PathValue("attemptID")
	stored, err := s.store.GetCapacityClaim(request.Context(), taskID, attemptID)
	if errors.Is(err, store.ErrCapacityClaimNotFound) {
		writeJSON(writer, http.StatusNotFound, map[string]string{"error": "capacity claim not found"})
		return
	}
	if err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": "load capacity claim failed"})
		return
	}
	if stored.VMID != input.VMID || stored.Generation != input.Generation {
		writeJSON(writer, http.StatusConflict, map[string]string{"error": "release identity does not match durable capacity claim"})
		return
	}
	progress, err := s.store.GetReleaseProgress(request.Context(), taskID, attemptID)
	if errors.Is(err, store.ErrReleaseProgressNotFound) {
		writeJSON(writer, http.StatusConflict, map[string]string{"error": "release progress is not ready for reconciliation"})
		return
	}
	if err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": "load release progress failed"})
		return
	}
	if progress.State != store.ReleaseStateUnknown || progress.VMID != input.VMID || progress.Generation != input.Generation || progress.KubeNode != input.KubeNode {
		writeJSON(writer, http.StatusConflict, map[string]string{"error": "release identity or state does not match durable release progress"})
		return
	}
	if progress.Step != strings.TrimSpace(input.ExpectedStep) {
		writeJSON(writer, http.StatusConflict, map[string]string{"error": "release confirmation is stale for the current release step"})
		return
	}
	claim := orchestrator.Claim{ID: stored.ID, VMID: stored.VMID, TaskID: stored.TaskID, AttemptID: stored.AttemptID, Generation: stored.Generation, KubeNode: progress.KubeNode}
	observation := store.ReleaseObservation{
		Proof:             strings.TrimSpace(input.Proof),
		ExpectedStep:      strings.TrimSpace(input.ExpectedStep),
		Resolution:        input.Resolution,
		Nonce:             strings.TrimSpace(input.Nonce),
		ExpectedUpdatedAt: strings.TrimSpace(input.ExpectedUpdatedAt),
		Audit:             store.ReconcileAudit{Operator: "task-recovery-operator", Confirmation: strings.TrimSpace(input.Confirmation), EvidenceRef: strings.TrimSpace(input.EvidenceRef)},
	}
	if err := s.releaser.ReconcileRelease(request.Context(), claim, observation); err != nil {
		if errors.Is(err, store.ErrReleaseProgressInvalid) {
			writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "invalid release observation"})
			return
		}
		writeJSON(writer, http.StatusConflict, map[string]string{"error": "release cannot be reconciled"})
		return
	}
	writeJSON(writer, http.StatusOK, map[string]string{"status": "reconciled"})
}

func (s *Server) startAttempt(writer http.ResponseWriter, request *http.Request) {
	var input startAttemptRequest
	if err := decodeRequestBody(writer, request, 1<<20, &input, bodyRules{allowEmpty: true}); err != nil {
		writeBodyError(writer, err, "invalid attempt request")
		return
	}
	profile, err := workerRoleMarker(input.Profile, input.ModelProfile)
	if err != nil {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "unsupported worker role"})
		return
	}
	if _, err := s.requireVisibleTask(writer, request, request.PathValue("id"), false); err != nil {
		return
	}
	var task domain.Task
	var attempt domain.Attempt
	if s.requireRoute {
		route, routeErr := s.resolveWorkerRoute(request.Context(), profile)
		if routeErr != nil {
			writeJSON(writer, http.StatusServiceUnavailable, map[string]string{"error": "worker route is not available"})
			return
		}
		task, attempt, err = s.store.StartAttemptWithRoute(request.Context(), request.PathValue("id"), profile, routeSnapshot(route))
	} else {
		task, attempt, err = s.store.StartAttempt(request.Context(), request.PathValue("id"), profile)
	}
	if errors.Is(err, store.ErrTaskNotFound) {
		writeJSON(writer, http.StatusNotFound, map[string]string{"error": "task not found"})
		return
	}
	if err != nil {
		writeJSON(writer, http.StatusConflict, map[string]string{"error": "attempt cannot be started"})
		return
	}
	writeJSON(writer, http.StatusCreated, retryTaskResponse{Task: s.toTaskResponseForTask(request.Context(), task), Attempt: s.toAttemptResponse(request.Context(), task.ID, attempt, store.AttemptTurnFailure{})})
}
func (s *Server) retryTask(writer http.ResponseWriter, request *http.Request) {
	var input startAttemptRequest
	if err := decodeRequestBody(writer, request, 1<<20, &input, bodyRules{allowEmpty: true}); err != nil {
		writeBodyError(writer, err, "invalid retry request")
		return
	}
	profile, err := workerRoleMarker(input.Profile, input.ModelProfile)
	if err != nil {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "unsupported worker role"})
		return
	}
	if _, err := s.requireVisibleTask(writer, request, request.PathValue("id"), false); err != nil {
		return
	}
	var task domain.Task
	var attempt domain.Attempt
	if s.requireRoute {
		route, routeErr := s.resolveWorkerRoute(request.Context(), profile)
		if routeErr != nil {
			writeJSON(writer, http.StatusServiceUnavailable, map[string]string{"error": "worker route is not available"})
			return
		}
		task, attempt, err = s.store.RetryTaskWithRoute(request.Context(), request.PathValue("id"), profile, routeSnapshot(route))
	} else {
		task, attempt, err = s.store.RetryTask(request.Context(), request.PathValue("id"))
	}
	if errors.Is(err, store.ErrTaskNotFound) {
		writeJSON(writer, http.StatusNotFound, map[string]string{"error": "task not found"})
		return
	}
	if err != nil {
		writeJSON(writer, http.StatusConflict, map[string]string{"error": "task cannot be retried"})
		return
	}
	writeJSON(writer, http.StatusCreated, retryTaskResponse{
		Task:    s.toTaskResponseForTask(request.Context(), task),
		Attempt: s.toAttemptResponse(request.Context(), task.ID, attempt, store.AttemptTurnFailure{}),
	})
}

func (s *Server) cancelLegacyTask(writer http.ResponseWriter, request *http.Request) {
	task, err := s.store.CancelTask(request.Context(), request.PathValue("id"))
	if errors.Is(err, store.ErrTaskNotFound) {
		writeJSON(writer, http.StatusNotFound, map[string]string{"error": "task not found"})
		return
	}
	if err != nil {
		writeJSON(writer, http.StatusConflict, map[string]string{"error": "task cannot be cancelled"})
		return
	}
	writeJSON(writer, http.StatusOK, createTaskResponse{Task: s.toTaskResponseForTask(request.Context(), task)})
}

func (s *Server) continueTask(writer http.ResponseWriter, request *http.Request) {
	if s.messageSender == nil {
		writeJSON(writer, http.StatusServiceUnavailable, map[string]string{"error": "attempt message sender is not configured"})
		return
	}
	var input continuationRequest
	if err := decodeRequestBody(writer, request, 1<<20, &input, bodyRules{}); err != nil {
		writeBodyError(writer, err, "attempt_id, body, and idempotency_key are required")
		return
	}
	if strings.TrimSpace(input.AttemptID) == "" || strings.TrimSpace(input.Body) == "" || strings.TrimSpace(input.IdempotencyKey) == "" {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "attempt_id, body, and idempotency_key are required"})
		return
	}
	if _, err := s.requireVisibleTask(writer, request, request.PathValue("id"), false); err != nil {
		return
	}

	continuation, created, err := s.store.DeliverContinuation(request.Context(), request.PathValue("id"), strings.TrimSpace(input.AttemptID), strings.TrimSpace(input.IdempotencyKey), input.Body, s.messageSender.SendMessageForAttempt)
	if errors.Is(err, store.ErrTaskNotFound) {
		writeJSON(writer, http.StatusNotFound, map[string]string{"error": "task not found"})
		return
	}
	if errors.Is(err, store.ErrAttemptNotFound) {
		writeJSON(writer, http.StatusNotFound, map[string]string{"error": "attempt not found for task"})
		return
	}
	if errors.Is(err, store.ErrContinuationConflict) {
		writeJSON(writer, http.StatusConflict, map[string]string{"error": "idempotency key conflicts with prior continuation"})
		return
	}
	if !created && err == nil {
		writeJSON(writer, http.StatusAccepted, toContinuationResponse(continuation))
		return
	}
	if err != nil {
		if errors.Is(err, store.ErrExecutionHandleNotFound) {
			writeJSON(writer, http.StatusConflict, toContinuationResponse(continuation))
			return
		}
		if errors.Is(err, store.ErrContinuationDeliveryUnknown) {
			writeJSON(writer, http.StatusAccepted, toContinuationResponse(continuation))
			return
		}
		writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": "persist continuation delivery failed"})
		return
	}
	writeJSON(writer, http.StatusAccepted, toContinuationResponse(continuation))
}

func toContinuationResponse(continuation store.TaskContinuation) continuationResponse {
	return continuationResponse{
		ID:             continuation.ID,
		TaskID:         continuation.TaskID,
		AttemptID:      continuation.AttemptID,
		IdempotencyKey: continuation.IdempotencyKey,
		State:          continuation.State,
		ErrorSummary:   continuation.ErrorSummary,
	}
}

func (s *Server) appendMessage(writer http.ResponseWriter, request *http.Request) {
	var input messageRequest
	if err := decodeRequestBody(writer, request, 1<<20, &input, bodyRules{}); err != nil {
		writeBodyError(writer, err, "message body is required")
		return
	}
	if strings.TrimSpace(input.Body) == "" {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "message body is required"})
		return
	}
	if _, err := s.requireVisibleTask(writer, request, request.PathValue("id"), false); err != nil {
		return
	}
	message, err := s.store.AppendUserMessage(request.Context(), request.PathValue("id"), input.Body)
	if errors.Is(err, store.ErrTaskNotFound) {
		writeJSON(writer, http.StatusNotFound, map[string]string{"error": "task not found"})
		return
	}
	if err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": "append task message failed"})
		return
	}
	writeJSON(writer, http.StatusCreated, map[string]string{"id": message.ID, "task_id": message.TaskID, "role": message.Role, "created_at": message.CreatedAt.Format(time.RFC3339Nano)})
}

func (s *Server) listMessages(writer http.ResponseWriter, request *http.Request) {
	if _, err := s.requireVisibleTask(writer, request, request.PathValue("id"), true); err != nil {
		return
	}
	messages, err := s.store.ListTaskMessages(request.Context(), request.PathValue("id"))
	if errors.Is(err, store.ErrTaskNotFound) {
		writeJSON(writer, http.StatusNotFound, map[string]string{"error": "task not found"})
		return
	}
	if err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": "list task messages failed"})
		return
	}
	response := listMessagesResponse{Messages: make([]messageResponse, 0, len(messages))}
	for _, message := range messages {
		response.Messages = append(response.Messages, messageResponse{ID: message.ID, Role: message.Role, Body: message.Body, CreatedAt: message.CreatedAt.Format(time.RFC3339Nano)})
	}
	writeJSON(writer, http.StatusOK, response)
}

// EnableCustodyStore attaches the verified local object custody store so
// read routes can serve bounded attempt diffs without touching workers.
func (s *Server) EnableCustodyStore(custody *controllercustody.Store) {
	s.custody = custody
}

// EnableToolchainSummary advertises only safe toolchain directory names (never
// host filesystem paths) on /v1/status.
func (s *Server) EnableToolchainSummary(names []string) {
	s.toolchains = slices.Clone(names)
}

// EnableWorkflowContracts enables WORKFLOW.md parsing, controller allowlist
// enforcement, and toolchain gating on task dispatch.
func (s *Server) EnableWorkflowContracts(reader func(context.Context, string, string) ([]byte, bool, error), allowlist *workflowcontract.Allowlist, toolchains []string) {
	s.workflowEnabled = true
	s.workflowReader = reader
	s.workflowAllowlist = allowlist
	if len(toolchains) > 0 {
		s.toolchains = slices.Clone(toolchains)
	}
}

type attemptDiffResponse struct {
	TaskID           string `json:"task_id"`
	AttemptID        string `json:"attempt_id"`
	CustodyReference string `json:"custody_reference"`
	Branch           string `json:"branch"`
	BaseCommit       string `json:"base_commit"`
	CommitSHA        string `json:"commit_sha"`
	Stat             string `json:"stat"`
	Diff             string `json:"diff"`
	Truncated        bool   `json:"truncated,omitempty"`
	RemoteState      string `json:"remote_state,omitempty"`
	PullRequestURL   string `json:"pull_request_url,omitempty"`
}

func (s *Server) getAttemptDiff(writer http.ResponseWriter, request *http.Request) {
	taskID := request.PathValue("id")
	attemptID := request.PathValue("attemptID")
	if _, err := s.requireVisibleTask(writer, request, taskID, true); err != nil {
		return
	}
	if s.custody == nil {
		writeJSON(writer, http.StatusNotFound, map[string]string{"error": "custody diff not found"})
		return
	}
	in, err := s.store.GetExecutionInput(request.Context(), taskID, attemptID)
	if errors.Is(err, store.ErrExecutionProtocolNotFound) || (err == nil && (in.Revision < 1 || in.CustodyReference == "")) {
		writeJSON(writer, http.StatusNotFound, map[string]string{"error": "custody diff not found"})
		return
	}
	if err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": "load custody metadata failed"})
		return
	}
	diff, err := s.custody.ReadDiff(request.Context(), in.Spec, in.Binding, in.Revision, 64<<10)
	if err != nil {
		writeJSON(writer, http.StatusNotFound, map[string]string{"error": "custody diff not found"})
		return
	}
	var remoteState, pullRequestURL string
	if ref, refErr := s.store.GetGitRef(request.Context(), taskID, attemptID); refErr == nil {
		remoteState = ref.RemoteState
		pullRequestURL = ref.PullRequestURL
	}
	writeJSON(writer, http.StatusOK, attemptDiffResponse{
		TaskID:           taskID,
		AttemptID:        attemptID,
		CustodyReference: in.CustodyReference,
		Branch:           diff.Branch,
		BaseCommit:       diff.BaseCommit,
		CommitSHA:        diff.CommitSHA,
		Stat:             diff.Stat,
		Diff:             diff.Diff,
		Truncated:        diff.Truncated,
		RemoteState:      remoteState,
		PullRequestURL:   pullRequestURL,
	})
}

func (s *Server) listAttempts(writer http.ResponseWriter, request *http.Request) {
	if _, err := s.requireVisibleTask(writer, request, request.PathValue("id"), true); err != nil {
		return
	}
	attempts, err := s.store.ListAttempts(request.Context(), request.PathValue("id"))
	if errors.Is(err, store.ErrTaskNotFound) {
		writeJSON(writer, http.StatusNotFound, map[string]string{"error": "task not found"})
		return
	}
	if err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": "list attempts failed"})
		return
	}
	failures, err := s.store.ListAttemptTurnFailures(request.Context(), request.PathValue("id"))
	if err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": "list attempts failed"})
		return
	}
	response := listAttemptsResponse{Attempts: make([]attemptResponse, 0, len(attempts))}
	for _, attempt := range attempts {
		response.Attempts = append(response.Attempts, s.toAttemptResponse(request.Context(), request.PathValue("id"), attempt, failures[attempt.ID]))
	}
	writeJSON(writer, http.StatusOK, response)
}

func (s *Server) toAttemptResponse(ctx context.Context, taskID string, attempt domain.Attempt, failure store.AttemptTurnFailure) attemptResponse {
	resp := attemptResponse{
		ID:            attempt.ID,
		Number:        attempt.Number,
		ModelProfile:  attempt.ModelProfile,
		State:         string(attempt.State),
		FailureCode:   failure.Code,
		FailureDetail: failure.Detail,
	}
	if snapshot, err := s.store.GetAttemptRoute(ctx, taskID, attempt.ID); err == nil {
		resp.Route = &attemptRouteResponse{
			Mode:            snapshot.Mode,
			Generation:      snapshot.Generation,
			Provider:        snapshot.Provider,
			Model:           snapshot.Model,
			ReasoningEffort: snapshot.ReasoningEffort,
		}
	}
	return resp
}

func (s *Server) listEvents(writer http.ResponseWriter, request *http.Request) {
	if _, err := s.requireVisibleTask(writer, request, request.PathValue("id"), true); err != nil {
		return
	}
	events, err := s.store.ListTaskEventsAfter(request.Context(), request.PathValue("id"), request.URL.Query().Get("after"))
	if errors.Is(err, store.ErrTaskNotFound) {
		writeJSON(writer, http.StatusNotFound, map[string]string{"error": "task not found"})
		return
	}
	if errors.Is(err, store.ErrTaskEventCursorNotFound) {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "event cursor not found"})
		return
	}
	if err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": "list task events failed"})
		return
	}
	response := listEventsResponse{Events: make([]eventResponse, 0, len(events))}
	for _, event := range events {
		response.Events = append(response.Events, eventResponse{ID: event.ID, Type: event.Type, CreatedAt: event.CreatedAt.Format(time.RFC3339Nano)})
	}
	writeJSON(writer, http.StatusOK, response)
}

// streamEvents replays the task's events after the client's cursor and then
// delivers new ones. The stream of a task that is terminal now ends once every
// event that exists is written, also when the cursor is already past the
// terminal event or there is nothing left to write. The stream of an active
// task stays open, whatever terminal events its earlier attempts left behind.
func (s *Server) streamEvents(writer http.ResponseWriter, request *http.Request) {
	task, err := s.requireVisibleTask(writer, request, request.PathValue("id"), true)
	if err != nil {
		return
	}
	writer.Header().Set("Content-Type", "text/event-stream")
	writer.Header().Set("Cache-Control", "no-cache")
	writer.Header().Set("Connection", "keep-alive")
	flusher, ok := writer.(http.Flusher)
	if !ok {
		writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": "event stream is not supported"})
		return
	}

	after := request.URL.Query().Get("after")
	if after == "" {
		after = request.Header.Get("Last-Event-ID")
	}
	heartbeat := s.sseHeartbeat
	if heartbeat <= 0 {
		heartbeat = 15 * time.Second
	}
	lastPing := time.Now()
	poll := 250 * time.Millisecond
	if heartbeat < poll {
		poll = heartbeat
	}
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	// Send the headers now: an idle stream writes nothing until the first
	// heartbeat, and the client counts as connected only once it sees them.
	flusher.Flush()
	// ended is the task state read before the next listing. Both a retry and
	// the end of a task commit an event with the new state, so an empty listing
	// after a terminal state proves that nothing was missed and nothing resumed.
	ended := isTerminalTaskState(task.State)
	for {
		events, err := s.store.ListTaskEventsAfter(request.Context(), request.PathValue("id"), after)
		if errors.Is(err, store.ErrTaskEventCursorNotFound) {
			writeSSEError(writer, "event cursor not found")
			return
		}
		if err != nil {
			writeSSEError(writer, "list task events failed")
			return
		}
		if ended && len(events) == 0 {
			return
		}
		sawTerminal := false
		for _, event := range events {
			if err := writeSSEEvent(writer, eventResponse{ID: event.ID, Type: event.Type, CreatedAt: event.CreatedAt.Format(time.RFC3339Nano)}); err != nil {
				return
			}
			lastPing = time.Now()
			after = event.ID
			sawTerminal = sawTerminal || isTerminalEvent(event.Type)
		}
		// Read the state again only for a batch that may have changed it: an
		// active task costs one read per batch that holds a terminal event.
		if ended || sawTerminal {
			task, err := s.store.GetTask(request.Context(), request.PathValue("id"))
			if err != nil {
				writeSSEError(writer, "load task state failed")
				return
			}
			ended = isTerminalTaskState(task.State)
			continue
		}
		if time.Since(lastPing) >= heartbeat {
			if _, err := fmt.Fprint(writer, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
			lastPing = time.Now()
		}
		select {
		case <-request.Context().Done():
			return
		case <-ticker.C:
		}
	}
}

func writeSSEEvent(writer http.ResponseWriter, event eventResponse) error {
	encoded, err := json.Marshal(event)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(writer, "id: %s\nevent: %s\ndata: %s\n\n", event.ID, event.Type, encoded); err != nil {
		return err
	}
	if flusher, ok := writer.(http.Flusher); ok {
		flusher.Flush()
	}
	return nil
}

func writeSSEError(writer http.ResponseWriter, message string) {
	_ = writeSSEEvent(writer, eventResponse{Type: "controller.error", CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)})
	log.Printf("event stream error: %s", message)
}

// isTerminalEvent reports whether the event can be the one that ended its task.
func isTerminalEvent(eventType string) bool {
	switch eventType {
	case "task.succeeded", "task.failed", "task.blocked", "task.cancelled", "task.legacy_closed",
		"task.SUCCEEDED", "task.FAILED", "task.BLOCKED", "task.CANCELLED",
		"attempt.COMPLETED", "attempt.PROVIDER_FAILED", "attempt.EXECUTION_FAILED", "attempt.VALIDATION_FAILED", "attempt.CANCELLED":
		return true
	default:
		return false
	}
}

func isTerminalTaskState(state domain.TaskState) bool {
	switch state {
	case domain.TaskSucceeded, domain.TaskFailed, domain.TaskBlocked, domain.TaskCancelled:
		return true
	default:
		return false
	}
}

func (s *Server) listTasks(writer http.ResponseWriter, request *http.Request) {
	tasks, err := s.store.ListTasks(request.Context())
	if err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": "list tasks failed"})
		return
	}
	metaByID, _ := s.store.ListTaskMetadata(request.Context())
	response := listTasksResponse{Tasks: make([]taskResponse, 0, len(tasks))}
	for _, task := range tasks {
		if !s.taskVisibleTo(request, task, true) {
			continue
		}
		response.Tasks = append(response.Tasks, toTaskResponseWithMeta(task, metaByID[task.ID]))
	}
	writeJSON(writer, http.StatusOK, response)
}

func (s *Server) getTaskByIdempotencyKey(writer http.ResponseWriter, request *http.Request) {
	key := request.URL.Query().Get("idempotency_key")
	if strings.TrimSpace(key) == "" {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "idempotency_key is required"})
		return
	}
	task, err := s.store.GetTaskByIdempotencyKey(request.Context(), key)
	if errors.Is(err, store.ErrTaskNotFound) || (err == nil && !s.taskVisibleTo(request, task, true)) {
		writeJSON(writer, http.StatusNotFound, map[string]string{"error": "task not found"})
		return
	}
	if err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": "get task failed"})
		return
	}
	writeJSON(writer, http.StatusOK, createTaskResponse{Task: s.toTaskResponseForTask(request.Context(), task), IdempotencyKey: key})
}

func (s *Server) getTask(writer http.ResponseWriter, request *http.Request) {
	task, err := s.requireVisibleTask(writer, request, request.PathValue("id"), true)
	if err != nil {
		return
	}
	writeJSON(writer, http.StatusOK, createTaskResponse{Task: s.toTaskResponseForTask(request.Context(), task)})
}

func (s *Server) taskVisibleTo(request *http.Request, task domain.Task, allowReadAll bool) bool {
	if s.requestAuth == nil {
		return true
	}
	p := principalFromContext(request.Context())
	if p == nil {
		return false
	}
	if task.OwnerPrincipal == "" || task.OwnerPrincipal == p.Name() {
		return true
	}
	return allowReadAll && p.Allows("read-all")
}

func (s *Server) requireVisibleTask(writer http.ResponseWriter, request *http.Request, taskID string, allowReadAll bool) (domain.Task, error) {
	task, err := s.store.GetTask(request.Context(), taskID)
	if errors.Is(err, store.ErrTaskNotFound) || (err == nil && !s.taskVisibleTo(request, task, allowReadAll)) {
		writeJSON(writer, http.StatusNotFound, map[string]string{"error": "task not found"})
		return domain.Task{}, store.ErrTaskNotFound
	}
	if err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": "load task failed"})
		return domain.Task{}, err
	}
	return task, nil
}

func (s *Server) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	s.mux.ServeHTTP(writer, request)
}

func (s *Server) health(writer http.ResponseWriter, _ *http.Request) {
	writeJSON(writer, http.StatusOK, map[string]string{"status": "ok", "intake": s.intakeState()})
}

func (s *Server) ready(writer http.ResponseWriter, _ *http.Request) {
	if s.dispatcher == nil {
		writeJSON(writer, http.StatusServiceUnavailable, map[string]string{"error": "dispatcher is not configured"})
		return
	}
	writeJSON(writer, http.StatusOK, map[string]string{"status": "ready"})
}

func (s *Server) status(writer http.ResponseWriter, request *http.Request) {
	tasks, err := s.store.ListTasks(request.Context())
	if err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": "read controller status failed"})
		return
	}
	visibleCount := 0
	for _, task := range tasks {
		if s.taskVisibleTo(request, task, true) {
			visibleCount++
		}
	}
	writeJSON(writer, http.StatusOK, statusResponse{Controller: "ok", Tasks: visibleCount, IntakePaused: s.IntakePaused(), Toolchains: slices.Clone(s.toolchains)})
}

func (s *Server) createTask(writer http.ResponseWriter, request *http.Request) {
	var input createTaskRequest
	if err := decodeRequestBody(writer, request, 1<<20, &input, bodyRules{}); err != nil {
		writeBodyError(writer, err, "invalid task request")
		return
	}
	if _, err := workerRoleMarker(input.Profile, input.ModelProfile); err != nil {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "unsupported worker role"})
		return
	}
	if strings.TrimSpace(input.Repository) == "" || strings.TrimSpace(input.BaseRef) == "" || strings.TrimSpace(input.Objective) == "" || strings.TrimSpace(input.IdempotencyKey) == "" {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "repository, base_ref, objective, and idempotency_key are required"})
		return
	}
	if err := workflowcontract.ValidateBaseRef(input.BaseRef); err != nil {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "invalid base_ref"})
		return
	}

	task := domain.NewTask(newTaskID(), input.Repository, input.BaseRef, input.Objective, input.IdempotencyKey)
	if s.requestAuth != nil {
		if p := principalFromContext(request.Context()); p != nil {
			task.OwnerPrincipal = p.Name()
		}
	}
	persisted, created, err := s.store.CreateTask(request.Context(), task)
	if errors.Is(err, store.ErrIdempotencyConflict) {
		writeJSON(writer, http.StatusConflict, map[string]string{"error": "idempotency key belongs to a different request"})
		return
	}
	if err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": "create task failed"})
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(writer, status, createTaskResponse{Task: s.toTaskResponseForTask(request.Context(), persisted), IdempotencyKey: persisted.IdempotencyKey})
}

// workerRoleMarker accepts the fixed worker role or strong dual-tier marker
// and maps known legacy profile values to the routine worker role.
func workerRoleMarker(profile, modelProfile string) (string, error) {
	profile = strings.TrimSpace(profile)
	modelProfile = strings.TrimSpace(modelProfile)
	if profile != "" && modelProfile != "" && profile != modelProfile {
		return "", fmt.Errorf("conflicting worker role markers")
	}
	marker := modelProfile
	if marker == "" {
		marker = profile
	}
	switch marker {
	case "", "worker", "openai-primary", "muse-spark-1.3-contributor", "glm-5.3-flash":
		return "worker", nil
	case "worker-strong", "strong":
		return "worker-strong", nil
	default:
		return "", fmt.Errorf("unsupported worker role marker")
	}
}

func (s *Server) resolveWorkerRoute(ctx context.Context, profile string) (modelrouter.ResolvedRoute, error) {
	if profile == "worker-strong" {
		if s.routeConfig.StrongWorkerMode != "" {
			route, err := modelrouter.Resolve(s.routeConfig.StrongWorkerMode, modelrouter.RoleWorker, s.routeConfig)
			if err != nil {
				return modelrouter.ResolvedRoute{}, err
			}
			route.Generation = 1
			return route, modelrouter.ValidateResolvedRoute(route)
		}
		if s.routeConfig.FixedWorkerMode == "" {
			route, err := modelrouter.Resolve(modelrouter.ModeNormal, modelrouter.RoleWorker, s.routeConfig)
			if err != nil {
				return modelrouter.ResolvedRoute{}, fmt.Errorf("strong worker route is not configured: %w", err)
			}
			route.Generation = 1
			if state, stateErr := s.store.GetRoutingState(ctx); stateErr == nil {
				route.Generation = state.Generation
			}
			return route, modelrouter.ValidateResolvedRoute(route)
		}
		return modelrouter.ResolvedRoute{}, errors.New("strong worker tier is not configured")
	}
	if s.routeConfig.FixedWorkerMode != "" {
		if s.routeConfig.FixedWorkerMode != modelrouter.ModeFixedGLM {
			return modelrouter.ResolvedRoute{}, errors.New("unsupported fixed worker routing mode")
		}
		route, err := modelrouter.Resolve(s.routeConfig.FixedWorkerMode, modelrouter.RoleWorker, s.routeConfig)
		if err != nil {
			return modelrouter.ResolvedRoute{}, err
		}
		route.Generation = 1
		return route, modelrouter.ValidateResolvedRoute(route)
	}
	state, err := s.store.GetRoutingState(ctx)
	if err != nil {
		if errors.Is(err, store.ErrRoutingStateNotFound) {
			route, resolveErr := modelrouter.Resolve(modelrouter.ModeNormal, modelrouter.RoleWorker, s.routeConfig)
			if resolveErr != nil {
				return modelrouter.ResolvedRoute{}, fmt.Errorf("normal worker route is not configured: %w", resolveErr)
			}
			route.Generation = 1
			if validateErr := modelrouter.ValidateResolvedRoute(route); validateErr != nil {
				return modelrouter.ResolvedRoute{}, validateErr
			}
			return route, nil
		}
		return modelrouter.ResolvedRoute{}, fmt.Errorf("read routing state: %w", err)
	}
	route, err := modelrouter.Resolve(modelrouter.Mode(state.Mode), modelrouter.RoleWorker, s.routeConfig)
	if err != nil {
		return modelrouter.ResolvedRoute{}, err
	}
	route.Generation = state.Generation
	if err := modelrouter.ValidateResolvedRoute(route); err != nil {
		return modelrouter.ResolvedRoute{}, err
	}
	return route, nil
}

func routeSnapshot(route modelrouter.ResolvedRoute) store.AttemptRouteSnapshot {
	return store.AttemptRouteSnapshot{
		Mode: string(route.Mode), Generation: route.Generation, Role: string(route.Role), Provider: route.Provider,
		Model: route.Model, WireAPI: string(route.WireAPI), ReasoningEffort: route.ReasoningEffort,
		BaseURL: route.BaseURL, SecretName: route.SecretName, SecretKey: route.SecretKey,
	}
}

func resolvedRoute(snapshot store.AttemptRouteSnapshot) modelrouter.ResolvedRoute {
	return modelrouter.ResolvedRoute{
		Mode: modelrouter.Mode(snapshot.Mode), Generation: snapshot.Generation, Role: modelrouter.Role(snapshot.Role),
		Provider: snapshot.Provider, Model: snapshot.Model, WireAPI: modelrouter.WireAPI(snapshot.WireAPI),
		ReasoningEffort: snapshot.ReasoningEffort, BaseURL: snapshot.BaseURL,
		SecretName: snapshot.SecretName, SecretKey: snapshot.SecretKey,
	}
}

func toTaskResponse(task domain.Task) taskResponse {
	return taskResponse{
		ID:             task.ID,
		Repository:     task.Repository,
		BaseRef:        task.BaseRef,
		Objective:      task.Objective,
		ExecutionClass: string(task.ExecutionClass),
		State:          string(task.State),
		IdempotencyKey: task.IdempotencyKey,
	}
}

func toTaskResponseWithMeta(task domain.Task, meta store.TaskMetadata) taskResponse {
	resp := toTaskResponse(task)
	resp.CreatedAt = meta.CreatedAt
	if resp.IdempotencyKey == "" {
		resp.IdempotencyKey = meta.IdempotencyKey
	}
	return resp
}

func (s *Server) toTaskResponseForTask(ctx context.Context, task domain.Task) taskResponse {
	meta, err := s.store.GetTaskMetadata(ctx, task.ID)
	if err != nil {
		return toTaskResponse(task)
	}
	return toTaskResponseWithMeta(task, meta)
}

func isTerminalReconciliationOutcome(state domain.AttemptState) bool {
	return state == domain.AttemptProviderFailed ||
		state == domain.AttemptExecutionFailed ||
		state == domain.AttemptValidationFailed ||
		state == domain.AttemptCompleted ||
		state == domain.AttemptCancelled
}

func newTaskID() string {
	bytes := make([]byte, 16)
	if _, err := rand.Read(bytes); err != nil {
		panic("crypto/rand unavailable: " + err.Error())
	}
	return "task-" + hex.EncodeToString(bytes)
}

func writeJSON(writer http.ResponseWriter, status int, value any) {
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(status)
	_ = json.NewEncoder(writer).Encode(value)
}
