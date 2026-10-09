package mcp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/WilliamLi0623/codex-homelab/internal/store"
)

// receiptClient returns a ControllerClient whose Controller answers every
// request with the given status and body, and records the idempotency keys it
// was sent.
func receiptClient(t *testing.T, status int, body string, keys *[]string) *ControllerClient {
	t.Helper()
	database, err := store.Open(t.TempDir() + "/controller.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	client, err := NewControllerClient("http://controller.example.invalid", "", database)
	if err != nil {
		t.Fatal(err)
	}
	client.httpClient = &http.Client{Transport: controllerRoundTripper(func(r *http.Request) (*http.Response, error) {
		var sent struct {
			IdempotencyKey string `json:"idempotency_key"`
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &sent)
		*keys = append(*keys, sent.IdempotencyKey)
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})}
	return client
}

func receiptBody(id, task, attempt, key, state string) string {
	fields := []string{}
	add := func(name, value string) {
		if value != "" {
			fields = append(fields, `"`+name+`":"`+value+`"`)
		}
	}
	add("id", id)
	add("task_id", task)
	add("attempt_id", attempt)
	add("idempotency_key", key)
	add("state", state)
	return "{" + strings.Join(fields, ",") + "}"
}

func TestForwardContinuationValidatesControllerReceipt(t *testing.T) {
	const task, attempt, key = "task-1", "attempt-1", "stable-key"
	for _, tc := range []struct {
		name   string
		status int
		body   string
		accept bool // the receipt is passed through as the Controller's answer
	}{
		{"202 delivered", 202, receiptBody("c1", task, attempt, key, "DELIVERED"), true},
		{"202 unknown from controller", 202, receiptBody("c1", task, attempt, key, "UNKNOWN"), true},
		{"202 pending (earlier crash)", 202, receiptBody("c1", task, attempt, key, "PENDING"), true},
		{"202 stored rejection on retry", 202, receiptBody("c1", task, attempt, key, "REJECTED"), true},
		{"409 rejected", 409, receiptBody("c1", task, attempt, key, "REJECTED"), true},

		{"202 missing state", 202, receiptBody("c1", task, attempt, key, ""), false},
		{"202 unknown state", 202, receiptBody("c1", task, attempt, key, "BOGUS"), false},
		{"202 lower-case state", 202, receiptBody("c1", task, attempt, key, "delivered"), false},
		{"409 delivered is contradictory", 409, receiptBody("c1", task, attempt, key, "DELIVERED"), false},
		{"409 unknown is contradictory", 409, receiptBody("c1", task, attempt, key, "UNKNOWN"), false},
		{"409 pending is contradictory", 409, receiptBody("c1", task, attempt, key, "PENDING"), false},
		{"409 missing state with id", 409, receiptBody("c1", task, attempt, key, ""), false},
		{"202 missing id", 202, receiptBody("", task, attempt, key, "DELIVERED"), false},
		{"202 missing task id", 202, receiptBody("c1", "", attempt, key, "DELIVERED"), false},
		{"202 missing attempt id", 202, receiptBody("c1", task, "", key, "DELIVERED"), false},
		{"202 missing key", 202, receiptBody("c1", task, attempt, "", "DELIVERED"), false},
		{"202 other task", 202, receiptBody("c1", "task-2", attempt, key, "DELIVERED"), false},
		{"202 other attempt", 202, receiptBody("c1", task, "attempt-2", key, "DELIVERED"), false},
		{"202 other key", 202, receiptBody("c1", task, attempt, "fresh-key", "DELIVERED"), false},
		{"202 empty object", 202, `{}`, false},
		{"202 not json", 202, `<html>`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var keys []string
			client := receiptClient(t, tc.status, tc.body, &keys)
			result, err := client.ForwardContinuation(context.Background(), task, attempt, key, "body")
			if err != nil {
				t.Fatalf("error = %v, want a result", err)
			}
			if result.IdempotencyKey != key || result.TaskID != task || result.AttemptID != attempt {
				t.Fatalf("result identity = %+v, want the original task, attempt and key", result)
			}
			if tc.accept {
				var want ContinueTaskResult
				_ = json.Unmarshal([]byte(tc.body), &want)
				if result.ID != "c1" || result.State != want.State {
					t.Fatalf("result = %+v, want the Controller's receipt %+v", result, want)
				}
				return
			}
			if result.State != store.ContinuationUnknown || result.ID != "" || result.ErrorSummary == "" {
				t.Fatalf("result = %+v, want UNKNOWN without an ID", result)
			}
			// A retry reconciles with the same key, never a new one.
			if _, err := client.ForwardContinuation(context.Background(), task, attempt, key, "body"); err != nil {
				t.Fatal(err)
			}
			if len(keys) != 2 || keys[0] != key || keys[1] != key {
				t.Fatalf("keys sent = %v, want the original key both times", keys)
			}
		})
	}
}
