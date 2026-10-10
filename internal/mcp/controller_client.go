package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/WilliamLi0623/codex-homelab/internal/domain"
	"github.com/WilliamLi0623/codex-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/codex-homelab/internal/orchestrator"
	"github.com/WilliamLi0623/codex-homelab/internal/store"
)

// ControllerClient adapts the existing Controller HTTP API to the MCP
// transport-neutral dispatcher/message-sender interfaces. It contains no task
// state of its own; the Controller remains the scheduler and source of truth.
type ControllerClient struct {
	baseURL    *url.URL
	token      string
	httpClient *http.Client
	store      *store.Store
}

func NewControllerClient(rawURL, token string, database *store.Store) (*ControllerClient, error) {
	parsed, err := url.Parse(strings.TrimRight(strings.TrimSpace(rawURL), "/"))
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, fmt.Errorf("controller URL must be an HTTP(S) URL")
	}
	if database == nil {
		return nil, fmt.Errorf("controller client requires the authoritative store")
	}
	return &ControllerClient{baseURL: parsed, token: strings.TrimSpace(token), httpClient: http.DefaultClient, store: database}, nil
}

func (c *ControllerClient) StartAttempt(ctx context.Context, taskID, profile string) (domain.Task, domain.Attempt, error) {
	var response controllerAttemptResponse
	if err := c.postJSON(ctx, "/v1/tasks/"+url.PathEscape(taskID)+"/attempts", map[string]string{"profile": profile}, &response); err != nil {
		return domain.Task{}, domain.Attempt{}, err
	}
	return response.domainValues(taskID)
}

func (c *ControllerClient) RetryTask(ctx context.Context, taskID string) (domain.Task, domain.Attempt, error) {
	var response controllerAttemptResponse
	if err := c.postJSON(ctx, "/v1/tasks/"+url.PathEscape(taskID)+"/retry", struct{}{}, &response); err != nil {
		return domain.Task{}, domain.Attempt{}, err
	}
	return response.domainValues(taskID)
}

func (c *ControllerClient) Dispatch(ctx context.Context, request orchestrator.Request) (orchestrator.Dispatch, error) {
	var response struct {
		TaskID    string `json:"task_id"`
		AttemptID string `json:"attempt_id"`
		ClaimID   string `json:"claim_id"`
		VMID      int    `json:"vmid"`
		JobID     string `json:"job_id"`
		State     string `json:"state"`
	}
	if err := c.postJSON(ctx, "/v1/tasks/"+url.PathEscape(request.TaskID)+"/dispatch", map[string]any{
		"attempt_id":         request.AttemptID,
		"prompt":             request.Prompt,
		"validation_command": request.ValidationCommand,
	}, &response); err != nil {
		return orchestrator.Dispatch{}, err
	}
	if response.JobID == "" || response.TaskID != request.TaskID || response.AttemptID != request.AttemptID {
		return orchestrator.Dispatch{}, fmt.Errorf("controller returned an invalid dispatch response")
	}
	return orchestrator.Dispatch{
		Claim: orchestrator.Claim{ID: response.ClaimID, VMID: response.VMID, TaskID: response.TaskID, AttemptID: response.AttemptID},
		Job:   k3s.Job{ID: response.JobID, TaskID: response.TaskID, AttemptID: response.AttemptID, State: k3s.JobState(response.State)},
	}, nil
}

func (c *ControllerClient) SendMessageForAttempt(ctx context.Context, attemptID, body string) error {
	taskID, err := c.findTaskForAttempt(ctx, attemptID)
	if err != nil {
		return err
	}
	var response struct {
		State        string `json:"state"`
		ErrorSummary string `json:"error_summary"`
	}
	if err := c.postJSON(ctx, "/v1/tasks/"+url.PathEscape(taskID)+"/turns", map[string]any{
		"attempt_id":      attemptID,
		"body":            body,
		"idempotency_key": newContinuationKey(attemptID),
	}, &response); err != nil {
		return err
	}
	switch response.State {
	case string(store.ContinuationDelivered):
		return nil
	case string(store.ContinuationRejected):
		return store.ErrExecutionHandleNotFound
	case string(store.ContinuationUnknown):
		return fmt.Errorf("%w: %s", store.ErrContinuationDeliveryUnknown, response.ErrorSummary)
	default:
		return fmt.Errorf("controller returned unknown continuation state %q", response.State)
	}
}

// ForwardContinuation sends a continuation to the Controller with the caller's
// original task, attempt and idempotency key, so the Controller records the one
// message, continuation and delivery. An identical retry returns the original
// record and is never re-sent to the worker. A transport failure or Controller
// 5xx leaves the outcome unknown: it is reported as UNKNOWN without an ID and
// is reconciled by retrying the same key, never by a new key.
func (c *ControllerClient) ForwardContinuation(ctx context.Context, taskID, attemptID, idempotencyKey, body string) (ContinueTaskResult, error) {
	attemptID = strings.TrimSpace(attemptID)
	idempotencyKey = strings.TrimSpace(idempotencyKey)
	unknown := ContinueTaskResult{TaskID: taskID, AttemptID: attemptID, IdempotencyKey: idempotencyKey, State: store.ContinuationUnknown, ErrorSummary: "delivery outcome unknown"}
	status, payload, err := c.postJSONStatus(ctx, "/v1/tasks/"+url.PathEscape(taskID)+"/turns", map[string]any{
		"attempt_id":      attemptID,
		"body":            body,
		"idempotency_key": idempotencyKey,
	})
	if err != nil {
		return unknown, nil
	}
	var response ContinueTaskResult
	decodeErr := json.Unmarshal(payload, &response)
	switch {
	case status == http.StatusAccepted:
		if decodeErr != nil || !validContinuationReceipt(status, response, taskID, attemptID, idempotencyKey) {
			return unknown, nil
		}
		return response, nil
	case status == http.StatusConflict:
		// Only the Controller's own conflict envelope is a conflict; anything
		// else must be a valid REJECTED receipt or the outcome is unknown.
		if genuineContinuationConflict(payload, taskID, attemptID, idempotencyKey) {
			return ContinueTaskResult{}, store.ErrContinuationConflict
		}
		if decodeErr != nil || !validContinuationReceipt(status, response, taskID, attemptID, idempotencyKey) {
			return unknown, nil
		}
		return response, nil
	case status == http.StatusNotFound:
		var failure struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(payload, &failure)
		if strings.HasPrefix(failure.Error, "attempt") {
			return ContinueTaskResult{}, store.ErrAttemptNotFound
		}
		return ContinueTaskResult{}, store.ErrTaskNotFound
	case status == http.StatusBadRequest:
		return ContinueTaskResult{}, fmt.Errorf("%w: Controller rejected the continuation", ErrInvalidArguments)
	case status == http.StatusServiceUnavailable:
		return ContinueTaskResult{}, ErrContinuationUnavailable
	case status >= http.StatusInternalServerError:
		return unknown, nil
	}
	return ContinueTaskResult{}, fmt.Errorf("Controller request returned HTTP %d", status)
}

// maxControllerResponseBytes bounds a Controller reply read by postJSONStatus.
const maxControllerResponseBytes = 1 << 20

// controllerConflictMessage is the error the Controller's turns endpoint
// returns when an idempotency key is reused with a different body.
const controllerConflictMessage = "idempotency key conflicts with prior continuation"

// genuineContinuationConflict reports whether payload is exactly the
// Controller's conflict envelope: one JSON object with the known error text and
// no unknown fields; any identity it names must be the request's.
func genuineContinuationConflict(payload []byte, taskID, attemptID, idempotencyKey string) bool {
	var envelope struct {
		Error          string `json:"error"`
		TaskID         string `json:"task_id"`
		AttemptID      string `json:"attempt_id"`
		IdempotencyKey string `json:"idempotency_key"`
	}
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&envelope); err != nil || decoder.Decode(&struct{}{}) != io.EOF {
		return false
	}
	return envelope.Error == controllerConflictMessage &&
		(envelope.TaskID == "" || envelope.TaskID == taskID) &&
		(envelope.AttemptID == "" || envelope.AttemptID == attemptID) &&
		(envelope.IdempotencyKey == "" || envelope.IdempotencyKey == idempotencyKey)
}

// validContinuationReceipt accepts only a receipt that names the request's
// task, attempt and idempotency key, carries a continuation ID and a known
// state, and whose state fits the HTTP status: 202 may report any recorded
// state, 409 only a REJECTED continuation.
func validContinuationReceipt(status int, receipt ContinueTaskResult, taskID, attemptID, idempotencyKey string) bool {
	if receipt.ID == "" || receipt.TaskID != taskID || receipt.AttemptID != attemptID || receipt.IdempotencyKey != idempotencyKey {
		return false
	}
	switch receipt.State {
	case store.ContinuationDelivered, store.ContinuationUnknown, store.ContinuationPending:
		return status == http.StatusAccepted
	case store.ContinuationRejected:
		return status == http.StatusAccepted || status == http.StatusConflict
	}
	return false
}

func (c *ControllerClient) findTaskForAttempt(ctx context.Context, attemptID string) (string, error) {
	tasks, err := c.store.ListTasks(ctx)
	if err != nil {
		return "", fmt.Errorf("list tasks for attempt: %w", err)
	}
	for _, task := range tasks {
		if _, err := c.store.GetAttempt(ctx, task.ID, attemptID); err == nil {
			return task.ID, nil
		} else if !errors.Is(err, store.ErrAttemptNotFound) {
			return "", fmt.Errorf("find attempt owner: %w", err)
		}
	}
	return "", store.ErrAttemptNotFound
}

func (c *ControllerClient) postJSON(ctx context.Context, path string, input, output any) error {
	body, err := json.Marshal(input)
	if err != nil {
		return fmt.Errorf("encode Controller request: %w", err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL.String()+path, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("create Controller request: %w", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	if c.token != "" {
		request.Header.Set("Authorization", "Bearer "+c.token)
	}
	response, err := c.httpClient.Do(request)
	if err != nil {
		return fmt.Errorf("Controller request failed: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("Controller request returned HTTP %d", response.StatusCode)
	}
	limited := io.LimitReader(response.Body, 1<<20)
	if err := json.NewDecoder(limited).Decode(output); err != nil {
		return fmt.Errorf("decode Controller response: %w", err)
	}
	return nil
}

// postJSONStatus is postJSON for callers that map the HTTP status themselves.
// A returned error means the request or its response was lost in transit or
// the response exceeded maxControllerResponseBytes.
func (c *ControllerClient) postJSONStatus(ctx context.Context, path string, input any) (int, []byte, error) {
	body, err := json.Marshal(input)
	if err != nil {
		return 0, nil, fmt.Errorf("encode Controller request: %w", err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL.String()+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, fmt.Errorf("create Controller request: %w", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	if c.token != "" {
		request.Header.Set("Authorization", "Bearer "+c.token)
	}
	response, err := c.httpClient.Do(request)
	if err != nil {
		return 0, nil, fmt.Errorf("Controller request failed: %w", err)
	}
	defer response.Body.Close()
	// Read one byte past the bound so an oversized reply is detected rather
	// than silently truncated into a complete-looking prefix.
	payload, err := io.ReadAll(io.LimitReader(response.Body, maxControllerResponseBytes+1))
	if err != nil {
		return 0, nil, fmt.Errorf("read Controller response: %w", err)
	}
	if len(payload) > maxControllerResponseBytes {
		return 0, nil, fmt.Errorf("Controller response exceeds %d bytes", maxControllerResponseBytes)
	}
	return response.StatusCode, payload, nil
}

func newContinuationKey(attemptID string) string {
	return fmt.Sprintf("mcp-continuation-%s-%d", attemptID, time.Now().UnixNano())
}

type controllerAttemptResponse struct {
	Task struct {
		ID             string `json:"id"`
		Repository     string `json:"repository"`
		BaseRef        string `json:"base_ref"`
		Objective      string `json:"objective"`
		ExecutionClass string `json:"execution_class"`
		State          string `json:"state"`
	} `json:"task"`
	Attempt struct {
		ID           string `json:"id"`
		Number       int    `json:"number"`
		ModelProfile string `json:"model_profile"`
		State        string `json:"state"`
	} `json:"attempt"`
}

func (r controllerAttemptResponse) domainValues(expectedTaskID string) (domain.Task, domain.Attempt, error) {
	if r.Task.ID != expectedTaskID || r.Attempt.ID == "" {
		return domain.Task{}, domain.Attempt{}, fmt.Errorf("controller returned an invalid attempt response")
	}
	return domain.Task{
			ID: r.Task.ID, Repository: r.Task.Repository, BaseRef: r.Task.BaseRef, Objective: r.Task.Objective,
			ExecutionClass: domain.ExecutionClass(r.Task.ExecutionClass), State: domain.TaskState(r.Task.State),
		}, domain.Attempt{
			ID: r.Attempt.ID, TaskID: r.Task.ID, Number: r.Attempt.Number, ModelProfile: r.Attempt.ModelProfile,
			State: domain.AttemptState(r.Attempt.State),
		}, nil
}
