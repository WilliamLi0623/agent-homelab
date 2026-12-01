package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/api"
	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

type receiptTransport func(*http.Request) (*http.Response, error)

func (f receiptTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func receiptClient(t *testing.T, handler http.Handler) *RemoteController {
	t.Helper()
	c, err := NewRemoteController("https://controller.example.invalid", strings.Repeat("synthetic-", 4))
	if err != nil {
		t.Fatal(err)
	}
	c.client.Transport = receiptTransport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w.Result(), nil
	})
	return c
}

func receiptToolCall(t *testing.T, c *RemoteController, tool string, args json.RawMessage) (json.RawMessage, bool) {
	t.Helper()
	s, err := NewRemoteServer(c)
	if err != nil {
		t.Fatal(err)
	}
	transport := NewTransport(s, nil)
	transport.Audit = nil
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": toolCallParams{Name: tool, Arguments: args}})
	w := httptest.NewRecorder()
	transport.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(body)))
	var response rpcResponse
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &response) != nil || response.Error != nil {
		t.Fatalf("MCP response: status=%d body=%s", w.Code, w.Body.String())
	}
	var result toolCallResult
	if json.Unmarshal(response.Result, &result) != nil || len(result.Content) != 1 {
		t.Fatalf("invalid MCP tool result: %s", response.Result)
	}
	return json.RawMessage(result.Content[0].Text), result.IsError
}

func TestSubmissionReceiptMustMatchIntakeKey(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "controller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	controller := api.NewServer(db)
	args := func(key string) json.RawMessage {
		data, _ := json.Marshal(submitTaskArguments{Repository: "owner/repo", BaseRef: "main", Objective: "same work", IdempotencyKey: key})
		return data
	}
	// Obtain genuine receipts from two authoritative intake rows, including replay.
	var receipts [][]byte
	var ids []string
	for i, key := range []string{"card-a", "card-b", "card-b"} {
		w := httptest.NewRecorder()
		controller.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/tasks", bytes.NewReader(args(key))))
		wantStatus := http.StatusCreated
		if i == 2 {
			wantStatus = http.StatusOK
		}
		var out struct {
			Task Task   `json:"task"`
			Key  string `json:"idempotency_key"`
		}
		if w.Code != wantStatus || json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatalf("intake status=%d body=%s", w.Code, w.Body.String())
		}
		if out.Key != key {
			t.Errorf("HTTP %d receipt lost authoritative intake key: got %q want %q", w.Code, out.Key, key)
		}
		receipts = append(receipts, bytes.Clone(w.Body.Bytes()))
		ids = append(ids, out.Task.ID)
	}
	if ids[0] == ids[1] || ids[1] != ids[2] {
		t.Fatal("distinct-key / same-key intake controls failed")
	}
	for _, status := range []int{http.StatusCreated, http.StatusOK} {
		for _, tc := range []struct {
			name  string
			reply []byte
			valid bool
		}{
			{"matching", receipts[1], true},
			{"replay", receipts[2], true},
			{"foreign-card", receipts[0], false},
			{"missing-key", []byte(`{"task":` + strings.Replace(remoteTaskFixture, "change", "same work", 1) + `}`), false},
		} {
			t.Run(fmt.Sprintf("%d/%s", status, tc.name), func(t *testing.T) {
				var calls []string
				c := receiptClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var in submitTaskArguments
					if json.NewDecoder(r.Body).Decode(&in) != nil {
						t.Error("invalid forwarded input")
					}
					calls = append(calls, r.Method+" "+r.URL.Path+" "+in.IdempotencyKey)
					w.WriteHeader(status)
					_, _ = w.Write(tc.reply)
				}))
				out, err := c.CallTool(context.Background(), "submit_task", args("card-b"))
				if (err == nil) != tc.valid {
					t.Errorf("receipt accepted=%v want %v", err == nil, tc.valid)
				}
				if tc.valid && err == nil && (out.(SubmitTaskResult).Task.ID != ids[1] || out.(SubmitTaskResult).Created != (status == http.StatusCreated)) {
					t.Error("wrong submission result")
				}
				_, isError := receiptToolCall(t, c, "submit_task", args("card-b"))
				if isError == tc.valid {
					t.Errorf("MCP isError=%v valid=%v", isError, tc.valid)
				}
				if !reflect.DeepEqual(calls, []string{"POST /v1/tasks card-b", "POST /v1/tasks card-b"}) {
					t.Fatalf("unexpected call sequence: %v", calls)
				}
			})
		}
	}
}

func TestCancellationReceiptRequiresMatchingPostcondition(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusAccepted} {
		for _, state := range []string{"CANCELLED", "RUNNING", "PLANNED", "SUCCEEDED", "FAILED", "BLOCKED", "UNKNOWN", ""} {
			t.Run(fmt.Sprintf("%d/%s", status, state), func(t *testing.T) {
				valid := status == http.StatusOK && state == "CANCELLED" || status == http.StatusAccepted && (state == "RUNNING" || state == "PLANNED")
				var calls []string
				c := receiptClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls = append(calls, r.Method+" "+r.URL.Path)
					// Restack adaptation (CTL-PR12): the tool now posts to the
					// cancellations route, whose reply also carries a
					// cancellation identity consistent with the status; the
					// task-state postcondition under test is unchanged.
					cancellation := `{"id":"cancel-a","task_id":"task-a","outcome":"CANCELLED","state":"REQUESTED","cleanup_state":"PENDING"}`
					if status == http.StatusOK {
						cancellation = `{"id":"cancel-a","task_id":"task-a","outcome":"CANCELLED","state":"SETTLED","cleanup_state":"DONE"}`
					}
					w.WriteHeader(status)
					_, _ = w.Write([]byte(`{"task":` + strings.Replace(remoteTaskFixture, "PLANNED", state, 1) + `,"cancellation":` + cancellation + `}`))
				}))
				args := json.RawMessage(`{"task_id":"task-a"}`)
				out, err := c.CallTool(context.Background(), "cancel_task", args)
				if (err == nil) != valid {
					t.Errorf("cancellation accepted=%v want %v", err == nil, valid)
				}
				if valid && err == nil && (out.(CancelTaskResult).Pending != (status == http.StatusAccepted) || out.(CancelTaskResult).Task.State != state) {
					t.Error("cancellation receipt lost state/pending")
				}
				data, isError := receiptToolCall(t, c, "cancel_task", args)
				if isError == valid {
					t.Errorf("MCP isError=%v valid=%v", isError, valid)
				}
				if valid && !isError {
					var result CancelTaskResult
					if json.Unmarshal(data, &result) != nil || result.Pending != (status == http.StatusAccepted) || result.Task.State != state {
						t.Error("MCP receipt lost state/pending")
					}
				}
				if !reflect.DeepEqual(calls, []string{"POST /v1/tasks/task-a/cancellations", "POST /v1/tasks/task-a/cancellations"}) {
					t.Fatalf("unexpected call sequence: %v", calls)
				}
			})
		}
	}
}

type pendingReceiptSender struct {
	started, release chan struct{}
	calls            atomic.Int32
}

func (s *pendingReceiptSender) SendMessageForAttempt(context.Context, string, string) error {
	if s.calls.Add(1) == 1 {
		close(s.started)
		<-s.release
	}
	return nil
}

func TestPendingContinuationReceiptSurvivesConcurrentReadback(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "controller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	task, _, err := db.CreateTask(ctx, domain.NewTask("task-a", "owner/repo", "main", "change", "intake-a"))
	if err != nil {
		t.Fatal(err)
	}
	_, attempt, err := db.StartAttempt(ctx, task.ID, "worker")
	if err != nil {
		t.Fatal(err)
	}
	sender := &pendingReceiptSender{started: make(chan struct{}), release: make(chan struct{})}
	controller := api.NewServerWithDispatcherCompletionReleaseAndMessageSender(db, nil, nil, nil, sender)
	var posts atomic.Int32
	c := receiptClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/tasks/task-a/turns" {
			t.Error("wrong continuation call")
		}
		posts.Add(1)
		controller.ServeHTTP(w, r)
	}))
	args, _ := json.Marshal(continueTaskArguments{TaskID: task.ID, AttemptID: attempt.ID, Body: "continue", IdempotencyKey: "turn-a"})
	type answer struct {
		out any
		err error
	}
	done := make(chan answer, 1)
	go func() { out, err := c.CallTool(ctx, "continue_task", args); done <- answer{out, err} }()
	released := false
	defer func() {
		if !released {
			close(sender.release)
			<-done
		}
	}()
	select {
	case <-sender.started:
	case <-time.After(10 * time.Second):
		t.Fatal("sender did not start")
	}
	data, isError := receiptToolCall(t, c, "continue_task", args)
	var pending ContinueTaskResult
	if isError || json.Unmarshal(data, &pending) != nil || pending.State != string(store.ContinuationPending) || pending.IdempotencyKey != "turn-a" {
		t.Errorf("pending receipt lost: isError=%v data=%s", isError, data)
	}
	if sender.calls.Load() != 1 || posts.Load() != 2 {
		t.Error("pending duplicate submitted a delivery")
	}
	close(sender.release)
	released = true
	first := <-done
	if first.err != nil {
		t.Fatal(first.err)
	}
	settled, err := c.CallTool(ctx, "continue_task", args)
	if err != nil {
		t.Fatal(err)
	}
	got := settled.(ContinueTaskResult)
	if got.State != string(store.ContinuationDelivered) || got.ID != first.out.(ContinueTaskResult).ID || (!isError && got.ID != pending.ID) || sender.calls.Load() != 1 || posts.Load() != 3 {
		t.Fatalf("settlement or single delivery lost: %+v", got)
	}
}

func TestPendingContinuationReceiptRequiresAcceptedStatusAndSanitizesDiagnostics(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusCreated, http.StatusAccepted, http.StatusConflict} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			calls := 0
			c := receiptClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.Method != http.MethodPost || r.URL.Path != "/v1/tasks/task-a/turns" {
					t.Error("wrong continuation call")
				}
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"id":"turn-a","task_id":"task-a","attempt_id":"attempt-a","idempotency_key":"key-a","state":"PENDING","error_summary":"synthetic-private-detail"}`))
			}))
			data, isError := receiptToolCall(t, c, "continue_task", json.RawMessage(`{"task_id":"task-a","attempt_id":"attempt-a","body":"continue","idempotency_key":"key-a"}`))
			if isError != (status != http.StatusAccepted) || calls != 1 || strings.Contains(string(data), "synthetic-private-detail") {
				t.Errorf("pending mapping: isError=%v calls=%d data=%s", isError, calls, data)
			}
			if !isError {
				var got ContinueTaskResult
				if json.Unmarshal(data, &got) != nil || got.State != store.ContinuationPending || got.ErrorSummary == "" {
					t.Errorf("missing pending receipt: %s", data)
				}
			}
		})
	}
}
