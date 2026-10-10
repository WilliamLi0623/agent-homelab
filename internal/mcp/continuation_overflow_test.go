package mcp

import (
	"context"
	"strings"
	"testing"

	"github.com/WilliamLi0623/codex-homelab/internal/store"
)

// paddedReceipt returns a valid DELIVERED receipt followed by trailing, with
// whitespace inserted so the whole reply is exactly size bytes.
func paddedReceipt(size int, trailing string) string {
	valid := receiptBody("c1", "task-1", "attempt-1", "stable-key", "DELIVERED")
	return valid + strings.Repeat(" ", size-len(valid)-len(trailing)) + trailing
}

// rejectedReceipt is a valid REJECTED receipt padded to exactly size bytes.
func rejectedReceipt(size int) string {
	valid := receiptBody("c1", "task-1", "attempt-1", "stable-key", "REJECTED")
	return valid + strings.Repeat(" ", size-len(valid))
}

func TestForwardContinuationBoundsControllerReply(t *testing.T) {
	const task, attempt, key = "task-1", "attempt-1", "stable-key"
	limit := maxControllerResponseBytes
	for _, tc := range []struct {
		name   string
		status int
		body   string
		accept bool
	}{
		{"limit-1 valid", 202, paddedReceipt(limit-1, ""), true},
		{"limit valid", 202, paddedReceipt(limit, ""), true},
		{"limit+1 valid whitespace", 202, paddedReceipt(limit+1, ""), false},
		{"2x limit valid whitespace", 202, paddedReceipt(2*limit, ""), false},
		{"limit with trailing garbage inside", 202, paddedReceipt(limit, "x"), false},
		{"valid prefix fills limit then garbage", 202, paddedReceipt(limit, "") + "garbage", false},
		{"limit+1 garbage", 202, paddedReceipt(limit, "") + "x", false},
		{"limit 409 rejection", 409, rejectedReceipt(limit), true},
		{"oversized 409 rejection", 409, rejectedReceipt(limit + 1), false},
		{"oversized 409 conflict envelope", 409, `{"error":"` + controllerConflictMessage + `"}` + strings.Repeat(" ", limit), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var keys []string
			client := receiptClient(t, tc.status, tc.body, &keys)
			result, err := client.ForwardContinuation(context.Background(), task, attempt, key, "body")
			if err != nil {
				t.Fatalf("error = %v, want a result", err)
			}
			if tc.accept {
				if result.ID != "c1" || result.State == store.ContinuationUnknown {
					t.Fatalf("result = %+v, want the Controller's receipt", result)
				}
				return
			}
			if result.State != store.ContinuationUnknown || result.ID != "" || result.TaskID != task || result.AttemptID != attempt || result.IdempotencyKey != key {
				t.Fatalf("result = %+v, want UNKNOWN with the original identity", result)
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
