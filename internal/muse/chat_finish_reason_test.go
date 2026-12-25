package muse

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func chatRunner(t *testing.T, workspace string, replies ...string) *Runner {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if len(replies) == 0 {
			t.Error("unexpected extra chat request")
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(replies[0]))
		replies = replies[1:]
	}))
	t.Cleanup(server.Close)
	runner := NewRunner(NewChatHTTPClient(server.URL, "test-key", server.Client()), NewTerminal(workspace), "glm-5.3-flash")
	runner.ManualContinuation = true
	return runner
}

func chatToolCallReply(finishReason, command string) string {
	return fmt.Sprintf(`{"id":"chat-1","choices":[{"finish_reason":%q,"message":{"tool_calls":[{"id":"call-1","type":"function","function":{"name":"terminal","arguments":%q}}]}}]}`, finishReason, fmt.Sprintf(`{"command":%q}`, command))
}

func TestRunnerFailsWhenChatReplyDidNotFinish(t *testing.T) {
	for name, field := range map[string]string{
		"length":                   `"finish_reason":"length",`,
		"content filter":           `"finish_reason":"content_filter",`,
		"unknown":                  `"finish_reason":"network_error",`,
		"null":                     `"finish_reason":null,`,
		"missing":                  ``,
		"tool calls without calls": `"finish_reason":"tool_calls",`,
	} {
		t.Run(name, func(t *testing.T) {
			runner := chatRunner(t, t.TempDir(),
				chatToolCallReply("tool_calls", "echo ok"),
				`{"id":"chat-2","choices":[{`+field+`"message":{"content":"partial"}}]}`)
			result, err := runner.Run(context.Background(), "do it")
			if err == nil || !strings.Contains(err.Error(), "finish_reason") {
				t.Fatalf("error = %v, result = %+v; want a finish_reason failure", err, result)
			}
		})
	}
}

func TestRunnerDoesNotRunToolCallsOfCutOffChatReply(t *testing.T) {
	workspace := t.TempDir()
	_, err := chatRunner(t, workspace, chatToolCallReply("length", markerCommand())).Run(context.Background(), "do it")
	if err == nil || !strings.Contains(err.Error(), "finish_reason") {
		t.Errorf("error = %v; want a finish_reason failure", err)
	}
	if _, err := os.Stat(filepath.Join(workspace, "marker.txt")); !os.IsNotExist(err) {
		t.Errorf("tool call of a cut-off reply was run: stat error = %v", err)
	}
}

// Providers may report "stop" for a reply that carries tool calls when the
// request required a tool.
func TestRunnerAcceptsToolCallsWithStopFinishReason(t *testing.T) {
	result, err := chatRunner(t, t.TempDir(),
		chatToolCallReply("stop", "echo ok"),
		`{"id":"chat-2","choices":[{"finish_reason":"stop","message":{"content":"done"}}]}`).Run(context.Background(), "do it")
	if err != nil || result.Text != "done" {
		t.Fatalf("result = %+v, error = %v", result, err)
	}
}
