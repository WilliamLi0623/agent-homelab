package responsesbridge

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// bridgeReply runs one request through the bridge against a fixed upstream body
// and returns the response together with the bridge's own log lines.
func bridgeReply(t *testing.T, stream bool, upstreamBody string) (*httptest.ResponseRecorder, string) {
	t.Helper()
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(previous)
	bridge := boundaryBridge(t, &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(upstreamBody)), Header: make(http.Header)}, nil
	})})
	request := `{"input":"hello","max_output_tokens":8,"tools":[{"type":"function","name":"x","parameters":{"type":"object"}}]}`
	if stream {
		request = strings.Replace(request, "{", `{"stream":true,`, 1)
	}
	w := httptest.NewRecorder()
	bridge.ServeHTTP(w, authorizedRequest(http.MethodPost, "/v1/responses", strings.NewReader(request)))
	return w, logs.String()
}

func sseBody(frames ...string) string {
	return "data: " + strings.Join(append(frames, "[DONE]"), "\n\ndata: ") + "\n\n"
}

const partialFrame = `{"choices":[{"delta":{"content":"par"}}]}`

func assertIncomplete(t *testing.T, response map[string]any, reason string) {
	t.Helper()
	details, _ := response["incomplete_details"].(map[string]any)
	if response["status"] != "incomplete" || len(details) != 1 || details["reason"] != reason {
		t.Fatalf("response = %#v, want incomplete with reason %q", response, reason)
	}
	output, _ := response["output"].([]any)
	if len(output) != 1 {
		t.Fatalf("output = %#v, want the partial message", output)
	}
	message, _ := output[0].(map[string]any)
	content, _ := message["content"].([]any)
	if message["status"] != "incomplete" || len(content) != 1 || content[0].(map[string]any)["text"] != "par" {
		t.Fatalf("message = %#v, want incomplete partial text", message)
	}
}

func TestBridgeStreamErrorFrameIsNotCompleted(t *testing.T) {
	body, logs := bridgeReply(t, true, sseBody(partialFrame, `{"error":{"message":"synthetic-private-detail","code":500}}`))
	events := parseBridgeEvents(t, body.Body.String())
	last := events[len(events)-1]
	failure, _ := last["error"].(map[string]any)
	if last["type"] != "error" || failure["type"] != "upstream_failure" {
		t.Fatalf("last event = %#v, want an upstream_failure error", last)
	}
	if strings.Contains(body.Body.String(), "response.completed") {
		t.Fatal("reply with an upstream error frame was reported as completed")
	}
	if strings.Contains(body.Body.String()+logs, "synthetic-private-detail") {
		t.Fatal("upstream error detail reached the response or the log")
	}
	if !strings.Contains(logs, "stream_completed=false") || !strings.Contains(logs, "error_class=upstream_failure") {
		t.Fatalf("log = %q", logs)
	}
}

func TestBridgeStreamIgnoresNullErrorField(t *testing.T) {
	body, _ := bridgeReply(t, true, sseBody(`{"error":null,"choices":[{"delta":{"content":"ok"},"finish_reason":null}]}`, `{"error":null,"choices":[{"delta":{},"finish_reason":"stop"}]}`))
	events := parseBridgeEvents(t, body.Body.String())
	if last := events[len(events)-1]; last["type"] != "response.completed" {
		t.Fatalf("last event = %#v, want response.completed", last)
	}
}

func TestBridgeReportsCutOffTextAsIncomplete(t *testing.T) {
	for finishReason, reason := range map[string]string{"length": "max_output_tokens", "content_filter": "content_filter"} {
		t.Run("stream "+finishReason, func(t *testing.T) {
			// A later "stop" must not hide that the reply was cut off.
			body, logs := bridgeReply(t, true, sseBody(partialFrame,
				`{"choices":[{"delta":{},"finish_reason":"`+finishReason+`"}]}`,
				`{"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":8,"total_tokens":11}}`))
			events := parseBridgeEvents(t, body.Body.String())
			last := events[len(events)-1]
			if last["type"] != "response.incomplete" || strings.Contains(body.Body.String(), `"completed"`) {
				t.Fatalf("body = %s, want response.incomplete and nothing completed", body.Body.String())
			}
			response := last["response"].(map[string]any)
			assertIncomplete(t, response, reason)
			if usage, _ := response["usage"].(map[string]any); usage["output_tokens"] != float64(8) {
				t.Fatalf("usage = %#v", response["usage"])
			}
			if !strings.Contains(logs, "stream_completed=false") || !strings.Contains(logs, "error_class=incomplete_"+reason) {
				t.Fatalf("log = %q", logs)
			}
		})
		t.Run("non-stream "+finishReason, func(t *testing.T) {
			body, _ := bridgeReply(t, false, `{"choices":[{"finish_reason":"`+finishReason+`","message":{"content":"par"}}]}`)
			var response map[string]any
			if err := json.Unmarshal(body.Body.Bytes(), &response); err != nil || body.Code != http.StatusOK {
				t.Fatalf("status = %d, err = %v", body.Code, err)
			}
			assertIncomplete(t, response, reason)
		})
	}
}

// A client runs a function call as soon as it receives one, so a call from a
// reply that was cut off is refused even when its arguments parse.
func TestBridgeRefusesToolCallsOfCutOffReply(t *testing.T) {
	const call = `"tool_calls":[{"index":0,"id":"c","type":"function","function":{"name":"x","arguments":"{}"}}]`
	stream, _ := bridgeReply(t, true, sseBody(`{"choices":[{"delta":{`+call+`},"finish_reason":"length"}]}`))
	if body := stream.Body.String(); !strings.Contains(body, `"type":"invalid_tool_call"`) || strings.Contains(body, "function_call") {
		t.Fatalf("stream body = %s", body)
	}
	plain, _ := bridgeReply(t, false, `{"choices":[{"finish_reason":"length","message":{`+call+`}}]}`)
	if body := plain.Body.String(); plain.Code != http.StatusBadGateway || !strings.Contains(body, "malformed_upstream") {
		t.Fatalf("status = %d, body = %s", plain.Code, body)
	}
}

func TestBridgeRefusesUnknownFinishReason(t *testing.T) {
	stream, _ := bridgeReply(t, true, sseBody(partialFrame, `{"choices":[{"delta":{},"finish_reason":"network_error"}]}`))
	if body := stream.Body.String(); !strings.Contains(body, `"type":"malformed_upstream"`) || strings.Contains(body, "response.completed") {
		t.Fatalf("stream body = %s", body)
	}
	plain, _ := bridgeReply(t, false, `{"choices":[{"finish_reason":"network_error","message":{"content":"par"}}]}`)
	if body := plain.Body.String(); plain.Code != http.StatusBadGateway || !strings.Contains(body, "malformed_upstream") {
		t.Fatalf("status = %d, body = %s", plain.Code, body)
	}
}

func TestBridgeCompletesNormalFinishReasons(t *testing.T) {
	for _, finishReason := range []string{"stop", "tool_calls"} {
		const call = `"content":"ok","tool_calls":[{"index":0,"id":"c","type":"function","function":{"name":"x","arguments":"{}"}}]`
		stream, _ := bridgeReply(t, true, sseBody(`{"choices":[{"delta":{`+call+`},"finish_reason":"`+finishReason+`"}]}`))
		if !strings.Contains(stream.Body.String(), "event: response.completed") {
			t.Fatalf("%s stream body = %s", finishReason, stream.Body.String())
		}
		plain, _ := bridgeReply(t, false, `{"choices":[{"finish_reason":"`+finishReason+`","message":{`+call+`}}]}`)
		if plain.Code != http.StatusOK || !strings.Contains(plain.Body.String(), `"status":"completed"`) {
			t.Fatalf("%s status = %d, body = %s", finishReason, plain.Code, plain.Body.String())
		}
	}
}
