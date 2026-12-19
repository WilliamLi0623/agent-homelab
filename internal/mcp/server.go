// Package mcp exposes the Controller's task operations as transport-neutral
// MCP tools. Protocol transports can list these tools and pass decoded tool
// arguments to CallTool without coupling the Controller to a specific client.
package mcp

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/orchestrator"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
	"github.com/WilliamLi0623/agent-homelab/internal/workflowcontract"
)

var (
	ErrInvalidArguments        = errors.New("invalid tool arguments")
	ErrUnknownTool             = errors.New("unknown tool")
	ErrDispatcherUnavailable   = errors.New("dispatcher unavailable")
	ErrContinuationUnavailable = errors.New("continuation sender unavailable")
	// ErrIntakePaused is the Controller's typed refusal of a work-creating
	// request while its intake is paused (HTTP 503 {"error":"intake_paused"}).
	// The Controller wrote nothing, so the caller may resubmit the same
	// request once intake reopens.
	ErrIntakePaused = errors.New("intake_paused")
)

type Tool struct {
	Name        string           `json:"name"`
	Description string           `json:"description"`
	InputSchema map[string]any   `json:"inputSchema"`
	Annotations *ToolAnnotations `json:"annotations,omitempty"`
}

// ToolAnnotations is the MCP 2025-06-18 tool annotations object. Every hint is
// always serialized so clients never depend on the spec defaults, which are
// true for destructiveHint and openWorldHint.
type ToolAnnotations struct {
	ReadOnlyHint    bool `json:"readOnlyHint"`
	DestructiveHint bool `json:"destructiveHint"`
	IdempotentHint  bool `json:"idempotentHint"`
	OpenWorldHint   bool `json:"openWorldHint"`
}

// toolAnnotations describes production effects. Cancellation can stop external
// work and discard its unsealed workspace during cleanup; its durable request
// identity makes an exact replay idempotent.
var toolAnnotations = map[string]ToolAnnotations{
	"get_task":                    {ReadOnlyHint: true, IdempotentHint: true},
	"get_task_by_idempotency_key": {ReadOnlyHint: true, IdempotentHint: true},
	"list_tasks":                  {ReadOnlyHint: true, IdempotentHint: true},
	"list_task_attempts":          {ReadOnlyHint: true, IdempotentHint: true},
	"get_task_events":             {ReadOnlyHint: true, IdempotentHint: true},
	"submit_task":                 {IdempotentHint: true},
	"continue_task":               {IdempotentHint: true},
	"send_message":                {},
	"cancel_task":                 {DestructiveHint: true, IdempotentHint: true, OpenWorldHint: true},
	"retry_task":                  {},
	"start_attempt":               {},
	"dispatch_task":               {},
}

type Task struct {
	ID             string `json:"id"`
	Repository     string `json:"repository"`
	BaseRef        string `json:"base_ref"`
	Objective      string `json:"objective"`
	ExecutionClass string `json:"execution_class"`
	State          string `json:"state"`
	CreatedAt      string `json:"created_at,omitempty"`
	IdempotencyKey string `json:"idempotency_key,omitempty"`
}

type Attempt struct {
	ID            string `json:"id"`
	Number        int    `json:"number"`
	ModelProfile  string `json:"model_profile"`
	State         string `json:"state"`
	FailureCode   string `json:"failure_code,omitempty"`
	FailureDetail string `json:"failure_detail,omitempty"`
}

type ListAttemptsResult struct {
	Attempts []Attempt `json:"attempts"`
}

type Message struct {
	ID        string `json:"id"`
	TaskID    string `json:"task_id"`
	Role      string `json:"role"`
	CreatedAt string `json:"created_at"`
}

type Event struct {
	ID        string `json:"id"`
	TaskID    string `json:"task_id"`
	Type      string `json:"type"`
	CreatedAt string `json:"created_at"`
	Payload   string `json:"-"`
}

type SubmitTaskResult struct {
	Task           Task   `json:"task"`
	Created        bool   `json:"created"`
	IdempotencyKey string `json:"idempotency_key"`
}

type GetTaskResult struct {
	Task Task `json:"task"`
}

type ListTasksResult struct {
	Tasks []Task `json:"tasks"`
}

type SendMessageResult struct {
	Message Message `json:"message"`
}

type ContinueTaskResult struct {
	ID             string `json:"id"`
	TaskID         string `json:"task_id"`
	AttemptID      string `json:"attempt_id"`
	IdempotencyKey string `json:"idempotency_key"`
	State          string `json:"state"`
	ErrorSummary   string `json:"error_summary,omitempty"`
}

type CancellationIdentity struct {
	ID           string `json:"id"`
	TaskID       string `json:"task_id"`
	AttemptID    string `json:"attempt_id,omitempty"`
	Outcome      string `json:"outcome"`
	State        string `json:"state"`
	CleanupState string `json:"cleanup_state"`
	// IdempotencyKey is the request key the Controller recorded for this
	// cancellation; a keyed request accepts only a receipt that names it.
	IdempotencyKey string `json:"idempotency_key,omitempty"`
}

type CancelTaskResult struct {
	Cancellation *CancellationIdentity `json:"cancellation,omitempty"`
	Task         Task                  `json:"task"`
	Pending      bool                  `json:"pending,omitempty"`
}

type RetryTaskResult struct {
	Task    Task    `json:"task"`
	Attempt Attempt `json:"attempt"`
}

type GetTaskEventsResult struct {
	Events []Event `json:"events"`
}

type DispatchTaskResult struct {
	TaskID    string `json:"task_id"`
	AttemptID string `json:"attempt_id"`
	ClaimID   string `json:"claim_id"`
	VMID      int    `json:"vmid"`
	JobID     string `json:"job_id"`
	State     string `json:"state"`
}

type Dispatcher interface {
	Dispatch(context.Context, orchestrator.Request) (orchestrator.Dispatch, error)
}

type AttemptMessageSender interface {
	SendMessageForAttempt(context.Context, string, string) error
}

type AttemptCreator interface {
	StartAttempt(context.Context, string, string) (domain.Task, domain.Attempt, error)
	RetryTask(context.Context, string) (domain.Task, domain.Attempt, error)
}

type Server struct {
	remote         *RemoteController
	store          *store.Store
	dispatcher     Dispatcher
	messageSender  AttemptMessageSender
	attemptCreator AttemptCreator
}

func NewServer(database *store.Store) *Server { return NewServerWithDispatcher(database, nil) }

func NewServerWithDispatcher(database *store.Store, dispatcher Dispatcher) *Server {
	return newServer(database, dispatcher, nil)
}

func NewServerWithDispatcherAndMessageSender(database *store.Store, dispatcher Dispatcher, messageSender AttemptMessageSender) *Server {
	return newServer(database, dispatcher, messageSender)
}

func newServer(database *store.Store, dispatcher Dispatcher, messageSender AttemptMessageSender) *Server {
	server := &Server{store: database, dispatcher: dispatcher, messageSender: messageSender}
	if creator, ok := dispatcher.(AttemptCreator); ok {
		server.attemptCreator = creator
	}
	return server
}

func (s *Server) Tools() []Tool {
	return []Tool{
		tool("submit_task", "Submit an idempotent Controller task. Normal tasks default to dedicated-lxc.", objectSchema(
			[]string{"repository", "base_ref", "objective", "idempotency_key"},
			map[string]any{"repository": stringSchema(), "base_ref": stringSchema(), "objective": stringSchema(), "idempotency_key": stringSchema()},
		)),
		tool("start_attempt", "Create the initial append-only Attempt for a task.", objectSchema([]string{"task_id"}, map[string]any{"task_id": stringSchema(), "profile": stringSchema()})),
		tool("get_task", "Get the current observable state of one task.", taskIDSchema()),
		tool("get_task_by_idempotency_key", "Look up an existing Controller task by its original submission idempotency key without creating or modifying state.", objectSchema([]string{"idempotency_key"}, map[string]any{"idempotency_key": stringSchema()})),
		tool("list_tasks", "List Controller tasks in creation order.", objectSchema(nil, map[string]any{})),
		tool("list_task_attempts", "List attempts recorded under a task in attempt-number order.", taskIDSchema()),
		tool("send_message", "Append a user follow-up message to an existing task.", objectSchema(
			[]string{"task_id", "body"}, map[string]any{"task_id": stringSchema(), "body": stringSchema()},
		)),
		tool("continue_task", "Deliver an idempotent follow-up to the existing active worker.", objectSchema(
			[]string{"task_id", "attempt_id", "body", "idempotency_key"}, map[string]any{"task_id": stringSchema(), "attempt_id": stringSchema(), "body": stringSchema(), "idempotency_key": stringSchema()},
		)),
		tool("cancel_task", "Request cancellation of the specified attempt. Keep expected_attempt_id and idempotency_key stable when retrying; pending means stopping is not yet proven. Stopping can discard unsealed work during cleanup.", objectSchema([]string{"task_id"}, map[string]any{"task_id": stringSchema(), "expected_attempt_id": stringSchema(), "idempotency_key": stringSchema()})),
		tool("retry_task", "Create a new append-only attempt. The Controller rejects unresolved UNKNOWN outcomes.", taskIDSchema()),
		tool("get_task_events", "List observable task events without hidden chain-of-thought.", taskIDSchema()),
		tool("dispatch_task", "Dispatch a task attempt to the configured executor. Validation command may come from WORKFLOW.md or Controller allowlist when enabled.", objectSchema([]string{"task_id", "attempt_id", "prompt"}, map[string]any{"task_id": stringSchema(), "attempt_id": stringSchema(), "prompt": stringSchema(), "validation_command": stringArraySchema()})),
	}
}

// ToolNames lists the names in the tool table, in table order.
func (s *Server) ToolNames() []string {
	tools := s.Tools()
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	return names
}

func (s *Server) CallTool(ctx context.Context, name string, arguments json.RawMessage) (any, error) {
	if s.remote != nil {
		return s.remote.CallTool(ctx, name, arguments)
	}
	switch name {
	case "submit_task":
		var input submitTaskArguments
		if err := decodeArguments(arguments, &input); err != nil {
			return nil, err
		}
		if empty(input.Repository, input.BaseRef, input.Objective, input.IdempotencyKey) {
			return nil, fmt.Errorf("%w: repository, base_ref, objective, and idempotency_key are required", ErrInvalidArguments)
		}
		if err := workflowcontract.ValidateBaseRef(input.BaseRef); err != nil {
			return nil, fmt.Errorf("%w: invalid base_ref", ErrInvalidArguments)
		}
		task := domain.NewTask(newTaskID(), input.Repository, input.BaseRef, input.Objective, input.IdempotencyKey)
		persisted, created, err := s.store.CreateTask(ctx, task)
		if err != nil {
			return nil, err
		}
		view := taskView(persisted)
		if meta, err := s.store.GetTaskMetadata(ctx, persisted.ID); err == nil {
			view.CreatedAt = meta.CreatedAt
			if view.IdempotencyKey == "" {
				view.IdempotencyKey = meta.IdempotencyKey
			}
		}
		return SubmitTaskResult{Task: view, Created: created, IdempotencyKey: persisted.IdempotencyKey}, nil

	case "start_attempt":
		var input startAttemptArguments
		if err := decodeArguments(arguments, &input); err != nil {
			return nil, err
		}
		if empty(input.TaskID) {
			return nil, fmt.Errorf("%w: task_id is required", ErrInvalidArguments)
		}
		profile := input.Profile
		if profile == "" {
			profile = "openai-primary"
		}
		var task domain.Task
		var attempt domain.Attempt
		var err error
		if s.attemptCreator != nil {
			task, attempt, err = s.attemptCreator.StartAttempt(ctx, input.TaskID, profile)
		} else {
			task, attempt, err = s.store.StartAttempt(ctx, input.TaskID, profile)
		}
		if err != nil {
			return nil, err
		}
		return RetryTaskResult{Task: taskView(task), Attempt: attemptView(attempt)}, nil
	case "get_task":
		var input taskArguments
		if err := decodeArguments(arguments, &input); err != nil {
			return nil, err
		}
		if empty(input.TaskID) {
			return nil, fmt.Errorf("%w: task_id is required", ErrInvalidArguments)
		}
		task, err := s.store.GetTask(ctx, input.TaskID)
		if err != nil {
			return nil, err
		}
		view := taskView(task)
		if meta, err := s.store.GetTaskMetadata(ctx, task.ID); err == nil {
			view.CreatedAt = meta.CreatedAt
			view.IdempotencyKey = meta.IdempotencyKey
		}
		return GetTaskResult{Task: view}, nil

	case "get_task_by_idempotency_key":
		var input idempotencyKeyArguments
		if err := decodeArguments(arguments, &input); err != nil {
			return nil, err
		}
		if empty(input.IdempotencyKey) {
			return nil, fmt.Errorf("%w: idempotency_key is required", ErrInvalidArguments)
		}
		task, err := s.store.GetTaskByIdempotencyKey(ctx, input.IdempotencyKey)
		if err != nil {
			return nil, err
		}
		view := taskView(task)
		if meta, err := s.store.GetTaskMetadata(ctx, task.ID); err == nil {
			view.CreatedAt = meta.CreatedAt
			if view.IdempotencyKey == "" {
				view.IdempotencyKey = meta.IdempotencyKey
			}
		}
		return SubmitTaskResult{Task: view, Created: false, IdempotencyKey: input.IdempotencyKey}, nil

	case "list_task_attempts":
		var input taskArguments
		if err := decodeArguments(arguments, &input); err != nil {
			return nil, err
		}
		if empty(input.TaskID) {
			return nil, fmt.Errorf("%w: task_id is required", ErrInvalidArguments)
		}
		attempts, err := s.store.ListAttempts(ctx, input.TaskID)
		if err != nil {
			return nil, err
		}
		failures, err := s.store.ListAttemptTurnFailures(ctx, input.TaskID)
		if err != nil {
			return nil, err
		}
		out := ListAttemptsResult{Attempts: make([]Attempt, 0, len(attempts))}
		for _, a := range attempts {
			view := attemptView(a)
			if failure, ok := failures[a.ID]; ok {
				view.FailureCode = failure.Code
				view.FailureDetail = failure.Detail
			}
			out.Attempts = append(out.Attempts, view)
		}
		return out, nil

	case "list_tasks":
		var input struct{}
		if err := decodeArguments(arguments, &input); err != nil {
			return nil, err
		}
		tasks, err := s.store.ListTasks(ctx)
		if err != nil {
			return nil, err
		}
		metaByID, _ := s.store.ListTaskMetadata(ctx)
		result := ListTasksResult{Tasks: make([]Task, 0, len(tasks))}
		for _, task := range tasks {
			view := taskView(task)
			if meta, ok := metaByID[task.ID]; ok {
				view.CreatedAt = meta.CreatedAt
				if view.IdempotencyKey == "" {
					view.IdempotencyKey = meta.IdempotencyKey
				}
			}
			result.Tasks = append(result.Tasks, view)
		}
		return result, nil

	case "send_message":
		var input sendMessageArguments
		if err := decodeArguments(arguments, &input); err != nil {
			return nil, err
		}
		if empty(input.TaskID, input.Body) {
			return nil, fmt.Errorf("%w: task_id and body are required", ErrInvalidArguments)
		}
		message, err := s.store.AppendUserMessage(ctx, input.TaskID, input.Body)
		if err != nil {
			return nil, err
		}
		return SendMessageResult{Message: Message{ID: message.ID, TaskID: message.TaskID, Role: message.Role, CreatedAt: message.CreatedAt.Format(time.RFC3339Nano)}}, nil

	case "continue_task":
		var input continueTaskArguments
		if err := decodeArguments(arguments, &input); err != nil {
			return nil, err
		}
		if empty(input.TaskID, input.AttemptID, input.Body, input.IdempotencyKey) {
			return nil, fmt.Errorf("%w: task_id, attempt_id, body, and idempotency_key are required", ErrInvalidArguments)
		}
		if s.messageSender == nil {
			return nil, ErrContinuationUnavailable
		}
		continuation, _, err := s.store.DeliverContinuation(ctx, input.TaskID, input.AttemptID, input.IdempotencyKey, input.Body, s.messageSender.SendMessageForAttempt)
		if err != nil && !errors.Is(err, store.ErrExecutionHandleNotFound) && !errors.Is(err, store.ErrContinuationDeliveryUnknown) {
			return nil, err
		}
		return ContinueTaskResult{ID: continuation.ID, TaskID: continuation.TaskID, AttemptID: continuation.AttemptID, IdempotencyKey: continuation.IdempotencyKey, State: continuation.State, ErrorSummary: continuation.ErrorSummary}, nil

	case "cancel_task":
		var input taskArguments
		if err := decodeArguments(arguments, &input); err != nil {
			return nil, err
		}
		if empty(input.TaskID) {
			return nil, fmt.Errorf("%w: task_id is required", ErrInvalidArguments)
		}
		task, err := s.store.CancelTask(ctx, input.TaskID)
		if err != nil {
			return nil, err
		}
		return CancelTaskResult{Task: taskView(task)}, nil

	case "retry_task":
		var input taskArguments
		if err := decodeArguments(arguments, &input); err != nil {
			return nil, err
		}
		if empty(input.TaskID) {
			return nil, fmt.Errorf("%w: task_id is required", ErrInvalidArguments)
		}
		var task domain.Task
		var attempt domain.Attempt
		var err error
		if s.attemptCreator != nil {
			task, attempt, err = s.attemptCreator.RetryTask(ctx, input.TaskID)
		} else {
			task, attempt, err = s.store.RetryTask(ctx, input.TaskID)
		}
		if err != nil {
			return nil, err
		}
		return RetryTaskResult{Task: taskView(task), Attempt: attemptView(attempt)}, nil

	case "dispatch_task":
		var input dispatchTaskArguments
		if err := decodeArguments(arguments, &input); err != nil {
			return nil, err
		}
		if empty(input.TaskID, input.AttemptID, input.Prompt) || len(input.ValidationCommand) == 0 {
			return nil, fmt.Errorf("%w: task_id, attempt_id, prompt, and validation_command are required", ErrInvalidArguments)
		}
		if s.dispatcher == nil {
			return nil, ErrDispatcherUnavailable
		}
		task, err := s.store.GetTask(ctx, input.TaskID)
		if err != nil {
			return nil, err
		}
		attempt, err := s.store.GetAttempt(ctx, task.ID, input.AttemptID)
		if err != nil {
			return nil, err
		}
		dispatch, err := s.dispatcher.Dispatch(ctx, orchestrator.Request{TaskID: task.ID, AttemptID: input.AttemptID, ModelProfile: attempt.ModelProfile, Prompt: input.Prompt, ValidationCommand: input.ValidationCommand})
		if err != nil {
			return nil, err
		}
		return DispatchTaskResult{TaskID: task.ID, AttemptID: input.AttemptID, ClaimID: dispatch.Claim.ID, VMID: dispatch.Claim.VMID, JobID: dispatch.Job.ID, State: string(dispatch.Job.State)}, nil

	case "get_task_events":
		var input taskArguments
		if err := decodeArguments(arguments, &input); err != nil {
			return nil, err
		}
		if empty(input.TaskID) {
			return nil, fmt.Errorf("%w: task_id is required", ErrInvalidArguments)
		}
		if _, err := s.store.GetTask(ctx, input.TaskID); err != nil {
			return nil, err
		}
		events, err := s.store.ListTaskEvents(ctx, input.TaskID)
		if err != nil {
			return nil, err
		}
		result := GetTaskEventsResult{Events: make([]Event, 0, len(events))}
		for _, event := range events {
			result.Events = append(result.Events, Event{ID: event.ID, TaskID: event.TaskID, Type: event.Type, CreatedAt: event.CreatedAt.Format(time.RFC3339Nano)})
		}
		return result, nil

	default:
		return nil, fmt.Errorf("%w: %s", ErrUnknownTool, name)
	}
}

type submitTaskArguments struct {
	Repository     string `json:"repository"`
	BaseRef        string `json:"base_ref"`
	Objective      string `json:"objective"`
	IdempotencyKey string `json:"idempotency_key"`
}

type startAttemptArguments struct {
	TaskID  string `json:"task_id"`
	Profile string `json:"profile"`
}
type cancelTaskArguments struct {
	TaskID            string `json:"task_id"`
	ExpectedAttemptID string `json:"expected_attempt_id,omitempty"`
	IdempotencyKey    string `json:"idempotency_key,omitempty"`
}

type taskArguments struct {
	TaskID string `json:"task_id"`
}

type idempotencyKeyArguments struct {
	IdempotencyKey string `json:"idempotency_key"`
}

type dispatchTaskArguments struct {
	TaskID            string   `json:"task_id"`
	AttemptID         string   `json:"attempt_id"`
	Prompt            string   `json:"prompt"`
	ValidationCommand []string `json:"validation_command"`
}

type sendMessageArguments struct {
	TaskID string `json:"task_id"`
	Body   string `json:"body"`
}

type continueTaskArguments struct {
	TaskID         string `json:"task_id"`
	AttemptID      string `json:"attempt_id"`
	Body           string `json:"body"`
	IdempotencyKey string `json:"idempotency_key"`
}

func decodeArguments(arguments json.RawMessage, destination any) error {
	if len(bytes.TrimSpace(arguments)) == 0 {
		arguments = json.RawMessage(`{}`)
	}
	decoder := json.NewDecoder(bytes.NewReader(arguments))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidArguments, err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return fmt.Errorf("%w: exactly one JSON object is required", ErrInvalidArguments)
	}
	return nil
}

func empty(values ...string) bool {
	for _, value := range values {
		if strings.TrimSpace(value) == "" {
			return true
		}
	}
	return false
}

func taskView(task domain.Task) Task {
	return Task{
		ID:             task.ID,
		Repository:     task.Repository,
		BaseRef:        task.BaseRef,
		Objective:      task.Objective,
		ExecutionClass: string(task.ExecutionClass),
		State:          string(task.State),
		IdempotencyKey: task.IdempotencyKey,
	}
}

func attemptView(attempt domain.Attempt) Attempt {
	return Attempt{ID: attempt.ID, Number: attempt.Number, ModelProfile: attempt.ModelProfile, State: string(attempt.State)}
}

func newTaskID() string {
	value := make([]byte, 16)
	if _, err := rand.Read(value); err != nil {
		panic("crypto/rand unavailable: " + err.Error())
	}
	return "task-" + hex.EncodeToString(value)
}

func tool(name, description string, schema map[string]any) Tool {
	result := Tool{Name: name, Description: description, InputSchema: schema}
	if annotations, ok := toolAnnotations[name]; ok {
		result.Annotations = &annotations
	}
	return result
}

func taskIDSchema() map[string]any {
	return objectSchema([]string{"task_id"}, map[string]any{"task_id": stringSchema()})
}

func objectSchema(required []string, properties map[string]any) map[string]any {
	schema := map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func stringSchema() map[string]any {
	return map[string]any{"type": "string", "minLength": 1}
}

func stringArraySchema() map[string]any {
	return map[string]any{"type": "array", "minItems": 1, "items": stringSchema()}
}
