package responsesbridge

import (
	"bytes"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func TestBridgeStreamLogsDoNotContainUpstreamFields(t *testing.T) {
	const marker = "SYNTHETIC_SENSITIVE_MARKER"
	for name, body := range map[string]string{
		"unsupported tool type": `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"type":"` + marker + `"}]}}]}` + "\n\n",
		"duplicate tool id":     `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"` + marker + `","function":{"name":"x","arguments":"{}"}},{"index":1,"id":"` + marker + `","function":{"name":"y","arguments":"{}"}}]}}]}` + "\n\n",
		"malformed json chunk":  `data: {"choices":` + marker + `}` + "\n\n",
		"mistyped field":        `data: {"choices":[{"delta":{"content":{"` + marker + `":1}}}]}` + "\n\n",
		"conflicting ids":       `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"` + marker + `a"},{"index":0,"id":"` + marker + `b"}]}}]}` + "\n\n",
	} {
		t.Run(name, func(t *testing.T) {
			var logs bytes.Buffer
			old := log.Writer()
			log.SetOutput(&logs)
			t.Cleanup(func() { log.SetOutput(old) })
			client := &http.Client{Transport: redirectRoundTripper(func(r *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
			})}
			bridge := NewBridge(BridgeConfig{UpstreamURL: "https://upstream.example.invalid", Client: client})
			rec := httptest.NewRecorder()
			bridge.ServeHTTP(rec, newResponsesRequest(strings.NewReader(`{"input":"hello","stream":true}`)))
			if strings.Contains(logs.String(), marker) {
				t.Fatalf("raw upstream field persisted in log: %s", logs.String())
			}
			match := regexp.MustCompile(`error_detail="([^"]*)"`).FindStringSubmatch(logs.String())
			if match == nil {
				t.Fatalf("no error_detail logged: %s", logs.String())
			}
			if !regexp.MustCompile(`^[a-z_ ]+$`).MatchString(match[1]) || strings.Contains(match[1], "invalid character") {
				t.Fatalf("error_detail is not a fixed classification: %q", match[1])
			}
		})
	}
}

func TestBridgeNonStreamErrorsDoNotEchoUpstreamCallID(t *testing.T) {
	const marker = "SYNTHETIC_SENSITIVE_MARKER"
	body := `{"choices":[{"message":{"tool_calls":[{"id":"` + marker + `","type":"function","function":{"name":"x","arguments":"{}"}},{"id":"` + marker + `","type":"function","function":{"name":"y","arguments":"{}"}}]}}]}`
	client := &http.Client{Transport: redirectRoundTripper(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})}
	rec := httptest.NewRecorder()
	NewBridge(BridgeConfig{UpstreamURL: "https://upstream.example.invalid", Client: client}).ServeHTTP(rec, newResponsesRequest(strings.NewReader(`{"input":"hello","tools":[{"type":"function","name":"x","parameters":{"type":"object"}},{"type":"function","name":"y","parameters":{"type":"object"}}]}`)))
	if rec.Code != http.StatusBadGateway || strings.Contains(rec.Body.String(), marker) {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}
