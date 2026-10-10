package mcp

import (
	"context"
	"errors"
	"testing"

	"github.com/WilliamLi0623/codex-homelab/internal/store"
)

func TestForwardContinuationMalformed409IsUnknownWithOriginalIdentity(t *testing.T) {
	const task, attempt, key = "task-1", "attempt-1", "stable-key"
	for name, body := range map[string]string{
		"empty body":                    ``,
		"empty object":                  `{}`,
		"not json":                      `<html>conflict</html>`,
		"json array":                    `[]`,
		"unknown error text":            `{"error":"something else entirely"}`,
		"conflict text with extra data": `{"error":"` + controllerConflictMessage + `","extra":1}`,
		"conflict text wrong type":      `{"error":5}`,
		"conflict with other task":      `{"error":"` + controllerConflictMessage + `","task_id":"task-2"}`,
		"receipt missing id":            receiptBody("", task, attempt, key, "REJECTED"),
		"receipt wrong id type":         `{"id":5,"task_id":"task-1","attempt_id":"attempt-1","idempotency_key":"stable-key","state":"REJECTED"}`,
		"receipt other attempt":         receiptBody("c1", task, "attempt-2", key, "REJECTED"),
		"receipt other key":             receiptBody("c1", task, attempt, "fresh-key", "REJECTED"),
		"receipt missing state":         receiptBody("c1", task, attempt, key, ""),
		"receipt delivered":             receiptBody("c1", task, attempt, key, "DELIVERED"),
	} {
		t.Run(name, func(t *testing.T) {
			var keys []string
			client := receiptClient(t, 409, body, &keys)
			result, err := client.ForwardContinuation(context.Background(), task, attempt, key, "body")
			if err != nil {
				t.Fatalf("error = %v, want an UNKNOWN result", err)
			}
			if result.State != store.ContinuationUnknown || result.ID != "" || result.TaskID != task || result.AttemptID != attempt || result.IdempotencyKey != key {
				t.Fatalf("result = %+v, want UNKNOWN carrying the original task, attempt and key", result)
			}
			if _, err := client.ForwardContinuation(context.Background(), task, attempt, key, "body"); err != nil {
				t.Fatal(err)
			}
			if len(keys) != 2 || keys[0] != key || keys[1] != key {
				t.Fatalf("keys sent = %v, want the original key both times", keys)
			}
		})
	}
}

func TestForwardContinuationKeepsGenuine409Paths(t *testing.T) {
	const task, attempt, key = "task-1", "attempt-1", "stable-key"
	var keys []string
	conflict := receiptClient(t, 409, `{"error":"`+controllerConflictMessage+`"}`, &keys)
	if _, err := conflict.ForwardContinuation(context.Background(), task, attempt, key, "body"); !errors.Is(err, store.ErrContinuationConflict) {
		t.Fatalf("genuine conflict error = %v, want ErrContinuationConflict", err)
	}
	rejected := receiptClient(t, 409, receiptBody("c1", task, attempt, key, "REJECTED"), &keys)
	result, err := rejected.ForwardContinuation(context.Background(), task, attempt, key, "body")
	if err != nil || result.State != store.ContinuationRejected || result.ID != "c1" {
		t.Fatalf("valid rejection = %+v, %v", result, err)
	}
}
