package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/jsonstrict"
	"github.com/WilliamLi0623/agent-homelab/internal/safehttp"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

const remoteReplyLimit = 1 << 20

var remoteBearerPattern = regexp.MustCompile(`^[A-Za-z0-9._~+/-]+=*$`)
var remoteEventPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,256}$`)

// RemoteController is the production gateway's only task backend. It has no
// SQLite handle, local continuation ledger or scheduler and never retries a POST.
type RemoteController struct {
	baseURL string
	token   string
	client  *http.Client
}

func NewRemoteController(rawURL, token string) (*RemoteController, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, errors.New("invalid Controller endpoint")
	}
	if u.Scheme == "http" {
		ip := net.ParseIP(u.Hostname())
		if u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return nil, errors.New("Controller endpoint requires HTTPS outside loopback")
		}
	}
	if len(token) < 32 || !remoteBearerPattern.MatchString(token) {
		return nil, errors.New("a valid Controller service token is required")
	}
	return &RemoteController{baseURL: strings.TrimRight(u.String(), "/"), token: token, client: &http.Client{Timeout: 110 * time.Second}}, nil
}

func NewRemoteServer(remote *RemoteController) (*Server, error) {
	if remote == nil {
		return nil, errors.New("Controller API backend is required")
	}
	return &Server{remote: remote}, nil
}

func remoteID(value string) bool {
	if value == "" || len(value) > 128 || value == "." || value == ".." {
		return false
	}
	for _, c := range value {
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

func remoteTask(task Task, expected string) bool {
	return remoteID(task.ID) && (expected == "" || task.ID == expected) && !empty(task.Repository, task.BaseRef, task.Objective, task.State, task.ExecutionClass)
}

func remoteCancellationState(state string, pending bool) bool {
	if !pending {
		return state == string(domain.TaskCancelled)
	}
	switch domain.TaskState(state) {
	case domain.TaskReceived, domain.TaskPlanned, domain.TaskWaitingForCapacity,
		domain.TaskQueued, domain.TaskDispatched, domain.TaskRunning,
		domain.TaskValidating, domain.TaskPublishing:
		return true
	default:
		return false
	}
}

func remoteArgs(raw json.RawMessage, dst any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(raw) > remoteReplyLimit || len(trimmed) == 0 || trimmed[0] != '{' || jsonstrict.Check(raw) != nil {
		return ErrInvalidArguments
	}
	return decodeArguments(raw, dst)
}

func invalidRemoteReply() error { return errors.New("Controller response does not match the request") }

func (c *RemoteController) CallTool(ctx context.Context, name string, args json.RawMessage) (any, error) {
	switch name {
	case "submit_task":
		var in submitTaskArguments
		if remoteArgs(args, &in) != nil || empty(in.Repository, in.BaseRef, in.Objective, in.IdempotencyKey) {
			return nil, ErrInvalidArguments
		}
		var out SubmitTaskResult
		status, err := c.exchange(ctx, http.MethodPost, "/v1/tasks", in, &out)
		if err != nil {
			return nil, err
		}
		if (status != http.StatusOK && status != http.StatusCreated) || !remoteTask(out.Task, "") || out.Task.Repository != in.Repository || out.Task.BaseRef != in.BaseRef || out.Task.Objective != in.Objective || out.IdempotencyKey != in.IdempotencyKey {
			return nil, invalidRemoteReply()
		}
		out.Created = status == http.StatusCreated
		return out, nil
	case "list_tasks":
		if remoteArgs(args, &struct{}{}) != nil {
			return nil, ErrInvalidArguments
		}
		var out ListTasksResult
		status, err := c.exchange(ctx, http.MethodGet, "/v1/tasks", nil, &out)
		if err != nil {
			return nil, err
		}
		if status != http.StatusOK || out.Tasks == nil {
			return nil, invalidRemoteReply()
		}
		seen := map[string]bool{}
		for _, task := range out.Tasks {
			if !remoteTask(task, "") || seen[task.ID] {
				return nil, invalidRemoteReply()
			}
			seen[task.ID] = true
		}
		return out, nil
	case "get_task_by_idempotency_key":
		var in idempotencyKeyArguments
		if remoteArgs(args, &in) != nil || strings.TrimSpace(in.IdempotencyKey) == "" {
			return nil, ErrInvalidArguments
		}
		var out SubmitTaskResult
		status, err := c.exchange(ctx, http.MethodGet, "/v1/tasks/by-idempotency-key?idempotency_key="+url.QueryEscape(in.IdempotencyKey), nil, &out)
		if err != nil {
			return nil, err
		}
		if status != http.StatusOK || !remoteTask(out.Task, "") || out.IdempotencyKey != in.IdempotencyKey {
			return nil, invalidRemoteReply()
		}
		out.Created = false
		return out, nil
	case "get_task", "get_task_events", "list_task_attempts", "retry_task":
		var in taskArguments
		if remoteArgs(args, &in) != nil || !remoteID(in.TaskID) {
			return nil, ErrInvalidArguments
		}
		path := "/v1/tasks/" + url.PathEscape(in.TaskID)
		switch name {
		case "get_task":
			var out GetTaskResult
			status, err := c.exchange(ctx, http.MethodGet, path, nil, &out)
			if err != nil {
				return nil, err
			}
			if status != http.StatusOK || !remoteTask(out.Task, in.TaskID) {
				return nil, invalidRemoteReply()
			}
			return out, nil
		case "list_task_attempts":
			var out ListAttemptsResult
			status, err := c.exchange(ctx, http.MethodGet, path+"/attempts", nil, &out)
			if err != nil {
				return nil, err
			}
			if status != http.StatusOK || out.Attempts == nil {
				return nil, invalidRemoteReply()
			}
			for _, attempt := range out.Attempts {
				if !remoteID(attempt.ID) || attempt.Number < 1 || empty(attempt.State, attempt.ModelProfile) {
					return nil, invalidRemoteReply()
				}
			}
			return out, nil
		case "get_task_events":
			var out GetTaskEventsResult
			status, err := c.exchange(ctx, http.MethodGet, path+"/events", nil, &out)
			if err != nil {
				return nil, err
			}
			if status != http.StatusOK || out.Events == nil {
				return nil, invalidRemoteReply()
			}
			for i := range out.Events {
				event := &out.Events[i]
				if !remoteEventPattern.MatchString(event.ID) || empty(event.Type, event.CreatedAt) || (event.TaskID != "" && event.TaskID != in.TaskID) {
					return nil, invalidRemoteReply()
				}
				event.TaskID = in.TaskID
			}
			return out, nil
		default:
			return c.attempt(ctx, path+"/retry", in.TaskID, struct{}{})
		}
	case "cancel_task":
		var in cancelTaskArguments
		if remoteArgs(args, &in) != nil || !remoteID(in.TaskID) || (in.ExpectedAttemptID != "" && !remoteID(in.ExpectedAttemptID)) || (in.IdempotencyKey != "" && !remoteID(in.IdempotencyKey)) {
			return nil, ErrInvalidArguments
		}
		var out CancelTaskResult
		status, err := c.exchange(ctx, http.MethodPost, "/v1/tasks/"+url.PathEscape(in.TaskID)+"/cancellations", store.CancellationRequest{ExpectedAttemptID: in.ExpectedAttemptID, IdempotencyKey: in.IdempotencyKey}, &out)
		if err != nil {
			return nil, err
		}
		if (status != http.StatusOK && status != http.StatusAccepted) || !remoteTask(out.Task, in.TaskID) || !remoteCancellationState(out.Task.State, status == http.StatusAccepted) || !validCancellationReply(out.Cancellation, in, status) {
			return nil, invalidRemoteReply()
		}
		out.Pending = status == http.StatusAccepted
		return out, nil
	case "start_attempt":
		var in startAttemptArguments
		if remoteArgs(args, &in) != nil || !remoteID(in.TaskID) {
			return nil, ErrInvalidArguments
		}
		return c.attempt(ctx, "/v1/tasks/"+url.PathEscape(in.TaskID)+"/attempts", in.TaskID, map[string]string{"profile": in.Profile})
	case "send_message":
		var in sendMessageArguments
		if remoteArgs(args, &in) != nil || !remoteID(in.TaskID) || empty(in.Body) {
			return nil, ErrInvalidArguments
		}
		var message Message
		status, err := c.exchange(ctx, http.MethodPost, "/v1/tasks/"+url.PathEscape(in.TaskID)+"/messages", map[string]string{"body": in.Body}, &message)
		if err != nil {
			return nil, err
		}
		// The receipt must itself name this task: ownership is never filled
		// in from the caller's input.
		if status != http.StatusCreated || !remoteID(message.ID) || message.Role != "user" || message.TaskID != in.TaskID || empty(message.CreatedAt) {
			return nil, invalidRemoteReply()
		}
		return SendMessageResult{Message: message}, nil
	case "continue_task":
		var in continueTaskArguments
		if remoteArgs(args, &in) != nil || !remoteID(in.TaskID) || !remoteID(in.AttemptID) || empty(in.Body, in.IdempotencyKey) || in.IdempotencyKey != strings.TrimSpace(in.IdempotencyKey) {
			return nil, ErrInvalidArguments
		}
		var out ContinueTaskResult
		status, err := c.exchange(ctx, http.MethodPost, "/v1/tasks/"+url.PathEscape(in.TaskID)+"/turns", map[string]string{"attempt_id": in.AttemptID, "body": in.Body, "idempotency_key": in.IdempotencyKey}, &out, http.StatusConflict)
		if err != nil {
			return nil, err
		}
		if (status != http.StatusOK && status != http.StatusCreated && status != http.StatusAccepted && status != http.StatusConflict) || !remoteID(out.ID) || out.TaskID != in.TaskID || out.AttemptID != in.AttemptID || out.IdempotencyKey != in.IdempotencyKey || (status == http.StatusConflict && out.State != string(store.ContinuationRejected)) {
			return nil, invalidRemoteReply()
		}
		switch out.State {
		case string(store.ContinuationPending):
			if status != http.StatusAccepted {
				return nil, invalidRemoteReply()
			}
			out.ErrorSummary = "continuation delivery is pending"
		case string(store.ContinuationDelivered):
			out.ErrorSummary = ""
		case string(store.ContinuationRejected):
			out.ErrorSummary = "continuation was refused"
		case string(store.ContinuationUnknown):
			out.ErrorSummary = "continuation outcome is unknown"
		default:
			return nil, invalidRemoteReply()
		}
		return out, nil
	case "dispatch_task":
		var in dispatchTaskArguments
		if remoteArgs(args, &in) != nil || !remoteID(in.TaskID) || !remoteID(in.AttemptID) || empty(in.Prompt) || (len(in.ValidationCommand) > 0 && empty(in.ValidationCommand[0])) {
			return nil, ErrInvalidArguments
		}
		payload := map[string]any{"attempt_id": in.AttemptID, "prompt": in.Prompt}
		if len(in.ValidationCommand) > 0 {
			payload["validation_command"] = in.ValidationCommand
		}
		var out DispatchTaskResult
		status, err := c.exchange(ctx, http.MethodPost, "/v1/tasks/"+url.PathEscape(in.TaskID)+"/dispatch", payload, &out)
		if err != nil {
			return nil, err
		}
		if (status != http.StatusOK && status != http.StatusAccepted) || out.TaskID != in.TaskID || out.AttemptID != in.AttemptID || !remoteID(out.ClaimID) || !remoteID(out.JobID) || out.VMID < 3000 || out.VMID > 3899 || out.State == "" {
			return nil, invalidRemoteReply()
		}
		return out, nil
	default:
		return nil, ErrUnknownTool
	}
}

func (c *RemoteController) attempt(ctx context.Context, path, taskID string, input any) (RetryTaskResult, error) {
	var out RetryTaskResult
	status, err := c.exchange(ctx, http.MethodPost, path, input, &out)
	if err != nil {
		return out, err
	}
	if (status != http.StatusOK && status != http.StatusCreated) || !remoteTask(out.Task, taskID) || !remoteID(out.Attempt.ID) || out.Attempt.Number < 1 || empty(out.Attempt.State, out.Attempt.ModelProfile) {
		return RetryTaskResult{}, invalidRemoteReply()
	}
	return out, nil
}

func (c *RemoteController) exchange(ctx context.Context, method, path string, input, output any, acceptedErrors ...int) (int, error) {
	var body io.Reader
	if input != nil {
		encoded, err := json.Marshal(input)
		if err != nil || len(encoded) > remoteReplyLimit {
			return 0, ErrInvalidArguments
		}
		body = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return 0, errors.New("cannot create Controller request")
	}
	token := c.token
	if p := principalFromContext(ctx); p != nil && p.ControllerToken() != "" {
		token = p.ControllerToken()
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := safehttp.NoRedirect(c.client).Do(req)
	if err != nil {
		return 0, controllerRequestError{cause: err}
	}
	defer resp.Body.Close()
	accepted := resp.StatusCode >= 200 && resp.StatusCode < 300
	for _, status := range acceptedErrors {
		accepted = accepted || resp.StatusCode == status
	}
	if !accepted {
		if controllerIntakePaused(resp) {
			return resp.StatusCode, ErrIntakePaused
		}
		return resp.StatusCode, fmt.Errorf("Controller returned HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, remoteReplyLimit+1))
	trimmed := bytes.TrimSpace(data)
	if err != nil || len(data) > remoteReplyLimit || len(trimmed) == 0 || trimmed[0] != '{' || jsonstrict.Check(data) != nil || json.Unmarshal(data, output) != nil {
		return resp.StatusCode, errors.New("invalid or oversized Controller response")
	}
	return resp.StatusCode, nil
}

func validCancellationReply(c *CancellationIdentity, in cancelTaskArguments, status int) bool {
	if c == nil || !remoteID(c.ID) || c.TaskID != in.TaskID || c.Outcome != "CANCELLED" || (c.AttemptID != "" && !remoteID(c.AttemptID)) || (in.ExpectedAttemptID != "" && c.AttemptID != in.ExpectedAttemptID) {
		return false
	}
	// A keyed request is answered only by the receipt recorded under that key.
	// A keyless request (compatibility) accepts the key the Controller assigned.
	if (c.IdempotencyKey != "" && !remoteID(c.IdempotencyKey)) || (in.IdempotencyKey != "" && c.IdempotencyKey != in.IdempotencyKey) {
		return false
	}
	if c.CleanupState != "PENDING" && c.CleanupState != "UNKNOWN" && c.CleanupState != "DONE" {
		return false
	}
	switch c.State {
	case "REQUESTED", "SUBMITTING", "UNKNOWN", "QUIESCENT":
		return status == http.StatusAccepted
	case "SETTLED":
		return status == http.StatusOK
	}
	return false
}

// controllerIntakePaused recognises only the Controller's exact typed
// refusal: HTTP 503 whose body is the single object {"error":"intake_paused"}.
// Any other 503 remains an ordinary Controller failure.
func controllerIntakePaused(resp *http.Response) bool {
	if resp.StatusCode != http.StatusServiceUnavailable {
		return false
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 256))
	if err != nil || jsonstrict.Check(data) != nil {
		return false
	}
	var body map[string]string
	if json.Unmarshal(data, &body) != nil || len(body) != 1 {
		return false
	}
	return body["error"] == "intake_paused"
}
