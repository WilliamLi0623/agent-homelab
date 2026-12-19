package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func TestSubmitTaskRejectsOptionInjectionBaseRef(t *testing.T) {
	t.Parallel()
	server := newTestServer(t)
	raw, err := json.Marshal(map[string]string{
		"repository":      "WilliamLi0623/agent-homelab",
		"base_ref":        "--output=/tmp/pwn",
		"objective":       "test",
		"idempotency_key": "mcp-base-ref-inj-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := server.CallTool(context.Background(), "submit_task", raw); !errors.Is(err, ErrInvalidArguments) {
		t.Fatalf("CallTool(submit_task) err = %v, want ErrInvalidArguments", err)
	}
}
