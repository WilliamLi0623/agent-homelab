package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/api"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

func cancellationReply(key string, status int) (string, int) {
	state, cleanup := "REQUESTED", "PENDING"
	taskState := "PLANNED"
	if status == http.StatusOK {
		state, cleanup, taskState = "SETTLED", "DONE", "CANCELLED"
	}
	keyField := ""
	if key != "" {
		keyField = fmt.Sprintf(`,"idempotency_key":%q`, key)
	}
	task := strings.Replace(remoteTaskFixture, `"state":"PLANNED"`, fmt.Sprintf(`"state":%q`, taskState), 1)
	return fmt.Sprintf(`{"task":%s,"cancellation":{"id":"cancel-a","task_id":"task-a","outcome":"CANCELLED","state":%q,"cleanup_state":%q%s}}`, task, state, cleanup, keyField), status
}

// A cancellation receipt is accepted for a keyed request only when it names
// the caller's key; a missing or foreign key cannot be attributed.
func TestCancellationReceiptBindsCallerKey(t *testing.T) {
	for _, status := range []int{http.StatusAccepted, http.StatusOK} {
		for _, tc := range []struct {
			replyKey string
			accept   bool
		}{{"", false}, {"other-key", false}, {"caller-key", true}} {
			t.Run(fmt.Sprintf("%d/%q", status, tc.replyKey), func(t *testing.T) {
				reply, code := cancellationReply(tc.replyKey, status)
				c := receiptClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(code)
					_, _ = w.Write([]byte(reply))
				}))
				result, err := c.CallTool(context.Background(), "cancel_task", json.RawMessage(`{"task_id":"task-a","idempotency_key":"caller-key"}`))
				if tc.accept != (err == nil) {
					t.Fatalf("receipt key %q: result=%+v err=%v accept=%v", tc.replyKey, result, err, tc.accept)
				}
				if tc.accept && result.(CancelTaskResult).Cancellation.IdempotencyKey != "caller-key" {
					t.Fatal("accepted receipt lost its key")
				}
			})
		}
	}
	// A keyless request is the documented compatibility case: the Controller
	// recorded its own key, which the receipt reports as is.
	reply, code := cancellationReply("compat-attempt-a", http.StatusAccepted)
	c := receiptClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(code)
		_, _ = w.Write([]byte(reply))
	}))
	if _, err := c.CallTool(context.Background(), "cancel_task", json.RawMessage(`{"task_id":"task-a"}`)); err != nil {
		t.Fatalf("keyless cancellation: %v", err)
	}
}

// End to end against the real Controller handler and store.
func TestCancellationReceiptKeyEndToEnd(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "controller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	controller := api.NewServer(db)
	if err := controller.EnableTaskCancellation(storeCanceller{db}); err != nil {
		t.Fatal(err)
	}
	c := receiptClient(t, controller)
	submitted, err := c.CallTool(context.Background(), "submit_task", json.RawMessage(`{"repository":"owner/repo","base_ref":"main","objective":"work","idempotency_key":"card-a"}`))
	if err != nil {
		t.Fatal(err)
	}
	taskID := submitted.(SubmitTaskResult).Task.ID
	for i := 0; i < 2; i++ {
		result, err := c.CallTool(context.Background(), "cancel_task", json.RawMessage(fmt.Sprintf(`{"task_id":%q,"idempotency_key":"cancel-key"}`, taskID)))
		if err != nil || result.(CancelTaskResult).Cancellation.IdempotencyKey != "cancel-key" {
			t.Fatalf("cancellation %d = %+v, %v", i, result, err)
		}
	}
}

type storeCanceller struct{ db *store.Store }

func (c storeCanceller) RequestCancellation(ctx context.Context, task string, in store.CancellationRequest) (store.ExecutionMaintenance, error) {
	return c.db.RequestTaskCancellation(ctx, task, in)
}

// A message receipt must name the requested task itself; the gateway never
// fills in missing ownership from the caller's input.
func TestMessageReceiptRequiresTaskIdentity(t *testing.T) {
	for _, tc := range []struct {
		reply  string
		accept bool
	}{
		{`{"id":"message-a","role":"user","created_at":"2026-11-10T00:00:00Z"}`, false},
		{`{"id":"message-a","task_id":null,"role":"user","created_at":"2026-11-10T00:00:00Z"}`, false},
		{`{"id":"message-a","task_id":"","role":"user","created_at":"2026-11-10T00:00:00Z"}`, false},
		{`{"id":"message-a","task_id":"task-other","role":"user","created_at":"2026-11-10T00:00:00Z"}`, false},
		{`{"id":"message-a","task_id":"task-a","role":"user"}`, false},
		{`{"id":"message-a","task_id":"task-a","role":"user","created_at":"2026-11-10T00:00:00Z"}`, true},
	} {
		t.Run(tc.reply, func(t *testing.T) {
			c := receiptClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(tc.reply))
			}))
			result, err := c.CallTool(context.Background(), "send_message", json.RawMessage(`{"task_id":"task-a","body":"hello"}`))
			if tc.accept != (err == nil) {
				t.Fatalf("result=%+v err=%v, accept=%v", result, err, tc.accept)
			}
		})
	}
}

func rawToolCall(t *testing.T, transport *Transport, id string, tool string, args json.RawMessage) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(id), "method": "tools/call", "params": toolCallParams{Name: tool, Arguments: args}})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	transport.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(body)))
	return w
}

// A submission whose receipt could not fit the MCP response envelope is
// refused before the Controller is contacted; one that fits returns a usable
// receipt, also on replay.
func TestSubmitReceiptFitsMCPEnvelope(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "controller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	calls := 0
	controller := api.NewServer(db)
	c := receiptClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		controller.ServeHTTP(w, r)
	}))
	s, err := NewRemoteServer(c)
	if err != nil {
		t.Fatal(err)
	}
	transport := NewTransport(s, nil)
	transport.Audit = nil
	args := func(objective, key string) json.RawMessage {
		data, _ := json.Marshal(submitTaskArguments{Repository: "owner/repo", BaseRef: "main", Objective: objective, IdempotencyKey: key})
		return data
	}
	for _, objective := range []string{strings.Repeat(`"`, 300000), strings.Repeat("<", 160000), strings.Repeat("\x01", 150000)} {
		for i := 0; i < 2; i++ {
			w := rawToolCall(t, transport, "1", "submit_task", args(objective, "card-big"))
			var response rpcResponse
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &response) != nil {
				t.Fatalf("oversized receipt: status=%d body=%.200s", w.Code, w.Body.String())
			}
			if response.Error == nil {
				var result toolCallResult
				if json.Unmarshal(response.Result, &result) != nil || !result.IsError {
					t.Fatalf("oversized receipt was not refused: %.200s", w.Body.String())
				}
			}
		}
	}
	tasks, err := db.ListTasks(context.Background())
	if err != nil || len(tasks) != 0 || calls != 0 {
		t.Fatalf("refused submissions reached the Controller: tasks=%d calls=%d err=%v", len(tasks), calls, err)
	}
	// Large ids are refused before any tool runs.
	if w := rawToolCall(t, transport, `"`+strings.Repeat("i", 4096)+`"`, "submit_task", args("small", "card-id")); calls != 0 || w.Code == http.StatusInternalServerError {
		t.Fatalf("oversized id: status=%d calls=%d", w.Code, calls)
	}
	// Controls: a large objective that fits, and its replay.
	objective := strings.Repeat("a", 200000)
	for i := 0; i < 2; i++ {
		w := rawToolCall(t, transport, "1", "submit_task", args(objective, "card-fits"))
		var response rpcResponse
		var result toolCallResult
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &response) != nil || response.Error != nil || json.Unmarshal(response.Result, &result) != nil || result.IsError {
			t.Fatalf("fitting receipt %d: status=%d body=%.200s", i, w.Code, w.Body.String())
		}
		var receipt SubmitTaskResult
		if json.Unmarshal([]byte(result.Content[0].Text), &receipt) != nil || receipt.Task.Objective != objective || receipt.IdempotencyKey != "card-fits" {
			t.Fatal("fitting receipt lost identity")
		}
	}
	if calls != 2 {
		t.Fatalf("controller calls = %d, want 2", calls)
	}
}
