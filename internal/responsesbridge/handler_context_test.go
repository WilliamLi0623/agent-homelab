package responsesbridge

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

const contextProbeBody = `{"input":"use the configured account","stream":false}`

func newContextProbeBridge(calls *atomic.Int32) *Bridge {
	return newContextProbeBridgeListening(calls, "")
}

func newContextProbeBridgeListening(calls *atomic.Int32, listenAddress string) *Bridge {
	client := &http.Client{Transport: redirectRoundTripper(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"choices":[{"message":{"content":"ok"}}]}`)), Request: r}, nil
	})}
	return NewBridge(BridgeConfig{UpstreamURL: "https://upstream.example.invalid", APIKey: "synthetic", Client: client, ListenAddress: listenAddress})
}

func TestBridgeRejectsForeignRequestContextsBeforeUpstream(t *testing.T) {
	for _, tc := range []struct {
		name        string
		host        string
		origin      string
		contentType string
		status      int
	}{
		{"foreign host", "attacker.example.invalid:17842", "", "application/json", http.StatusForbidden},
		{"foreign host and origin", "attacker.example.invalid:17842", "http://attacker.example.invalid:17842", "text/plain", http.StatusForbidden},
		{"foreign origin", "127.0.0.1:17842", "https://attacker.example.invalid", "application/json", http.StatusForbidden},
		{"null origin", "127.0.0.1:17842", "null", "application/json", http.StatusForbidden},
		{"loopback lookalike host", "127.0.0.1.attacker.example.invalid:17842", "", "application/json", http.StatusForbidden},
		{"text/plain", "127.0.0.1:17842", "", "text/plain", http.StatusUnsupportedMediaType},
		{"form encoded", "127.0.0.1:17842", "", "application/x-www-form-urlencoded", http.StatusUnsupportedMediaType},
		{"missing content type", "127.0.0.1:17842", "", "", http.StatusUnsupportedMediaType},
		{"malformed content type", "127.0.0.1:17842", "", "application/json;;;=", http.StatusUnsupportedMediaType},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(contextProbeBody))
			req.Host = tc.host
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			if tc.contentType != "" {
				req.Header.Set("Content-Type", tc.contentType)
			}
			rec := httptest.NewRecorder()
			newContextProbeBridge(&calls).ServeHTTP(rec, req)
			if rec.Code != tc.status || calls.Load() != 0 {
				t.Fatalf("status=%d upstream_calls=%d, want status %d and no upstream call", rec.Code, calls.Load(), tc.status)
			}
		})
	}
}

func TestBridgeAcceptsLoopbackCLIRequests(t *testing.T) {
	for _, tc := range []struct {
		host        string
		origin      string
		contentType string
	}{
		{"127.0.0.1:17842", "", "application/json"},
		{"localhost:17842", "", "application/json; charset=utf-8"},
		{"[::1]:17842", "", "Application/JSON"},
		{"127.0.0.1", "", "application/json"},
		{"127.0.0.1:17842", "http://127.0.0.1:17842", "application/json"},
	} {
		t.Run(tc.host+" "+tc.contentType, func(t *testing.T) {
			var calls atomic.Int32
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(contextProbeBody))
			req.Host = tc.host
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			req.Header.Set("Content-Type", tc.contentType)
			rec := httptest.NewRecorder()
			newContextProbeBridge(&calls).ServeHTTP(rec, req)
			if rec.Code != http.StatusOK || calls.Load() != 1 {
				t.Fatalf("status=%d upstream_calls=%d body=%s", rec.Code, calls.Load(), rec.Body.String())
			}
		})
	}
}

// newResponsesRequest builds a request the way the local Codex CLI sends it:
// a loopback Host and a JSON content type.
func newResponsesRequest(body io.Reader) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", body)
	req.Host = "127.0.0.1:17842"
	req.Header.Set("Content-Type", "application/json")
	return req
}
