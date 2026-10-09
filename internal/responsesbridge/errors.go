package responsesbridge

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

type UpstreamError struct {
	Status int
	Class  string
}

func (e *UpstreamError) Error() string {
	return fmt.Sprintf("CC Hub upstream %s (status %d)", e.Class, e.Status)
}

func localStatus(err error) int {
	if e, ok := err.(*UpstreamError); ok {
		return e.Status
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return 504
	}
	return 502
}

func streamErrorClass(err error) string {
	if errors.Is(err, context.Canceled) {
		return "client_cancelled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "upstream_timeout"
	}
	if strings.Contains(err.Error(), "decode upstream SSE") {
		return "malformed_sse"
	}
	if strings.Contains(err.Error(), "completed without output") {
		return "malformed_upstream"
	}
	if strings.Contains(err.Error(), "tool call") {
		return "invalid_tool_call"
	}
	if strings.Contains(err.Error(), "ended before [DONE]") || strings.Contains(err.Error(), "read upstream SSE") {
		return "stream_interrupted"
	}
	return "bridge_stream_error"
}

// streamErrorDiagnostic returns a fixed description of the error class and
// nothing from the error itself, so upstream payloads, prompts, tool call
// types or IDs, arguments, and response text can never reach the logs.
func streamErrorDiagnostic(err error) string {
	if err == nil {
		return "none"
	}
	switch streamErrorClass(err) {
	case "client_cancelled":
		return "client cancelled the request"
	case "upstream_timeout":
		return "upstream timed out"
	case "malformed_sse":
		return "upstream stream chunk could not be decoded"
	case "malformed_upstream":
		return "upstream stream completed without output"
	case "invalid_tool_call":
		return "upstream tool call is invalid"
	case "stream_interrupted":
		return "upstream stream was interrupted"
	}
	return "bridge stream error"
}
