package responsesbridge

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// TestBridgeBindsOriginToItsOwnAuthority proves a loopback Origin is not enough:
// it must be exactly the origin the request addresses (http plus the same Host),
// and the Host port must match the configured listen address.
func TestBridgeBindsOriginToItsOwnAuthority(t *testing.T) {
	for _, tc := range []struct {
		name   string
		host   string
		origin string
		status int
	}{
		{"other port", "127.0.0.1:17842", "http://127.0.0.1:9999", http.StatusForbidden},
		{"other loopback host name", "127.0.0.1:17842", "http://localhost:17842", http.StatusForbidden},
		{"other loopback address", "127.0.0.1:17842", "http://127.0.0.2:17842", http.StatusForbidden},
		{"ipv6 against ipv4", "127.0.0.1:17842", "http://[::1]:17842", http.StatusForbidden},
		{"https against http", "127.0.0.1:17842", "https://127.0.0.1:17842", http.StatusForbidden},
		{"null", "127.0.0.1:17842", "null", http.StatusForbidden},
		{"trailing path", "127.0.0.1:17842", "http://127.0.0.1:17842/", http.StatusForbidden},
		{"trailing path segment", "127.0.0.1:17842", "http://127.0.0.1:17842/x", http.StatusForbidden},
		{"userinfo", "127.0.0.1:17842", "http://attacker.example.invalid@127.0.0.1:17842", http.StatusForbidden},
		{"userinfo with loopback look-alike", "127.0.0.1:17842", "http://127.0.0.1:17842@attacker.example.invalid", http.StatusForbidden},
		{"query", "127.0.0.1:17842", "http://127.0.0.1:17842?x=1", http.StatusForbidden},
		{"port omitted", "127.0.0.1:17842", "http://127.0.0.1", http.StatusForbidden},
		{"host port differs from listen address", "127.0.0.1:9999", "", http.StatusForbidden},
		{"host without port against non-80 listen", "127.0.0.1", "", http.StatusForbidden},
		{"same origin", "127.0.0.1:17842", "http://127.0.0.1:17842", http.StatusOK},
		{"same origin mixed case", "localhost:17842", "http://LOCALHOST:17842", http.StatusOK},
		{"same origin ipv6", "[::1]:17842", "http://[::1]:17842", http.StatusOK},
		{"no origin (CLI)", "127.0.0.1:17842", "", http.StatusOK},
		{"no origin localhost", "localhost:17842", "", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			bridge := newContextProbeBridgeListening(&calls, "127.0.0.1:17842")
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(contextProbeBody))
			req.Host = tc.host
			req.Header.Set("Content-Type", "application/json")
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			rec := httptest.NewRecorder()
			bridge.ServeHTTP(rec, req)
			wantCalls := int32(0)
			if tc.status == http.StatusOK {
				wantCalls = 1
			}
			if rec.Code != tc.status || calls.Load() != wantCalls {
				t.Fatalf("status=%d upstream_calls=%d, want status %d and %d upstream call(s)", rec.Code, calls.Load(), tc.status, wantCalls)
			}
		})
	}
}

func TestBridgeOriginIsBoundToRequestHostWithoutListenAddress(t *testing.T) {
	var calls atomic.Int32
	bridge := newContextProbeBridge(&calls)
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(contextProbeBody))
	req.Host = "127.0.0.1:17842"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://127.0.0.1:9999")
	rec := httptest.NewRecorder()
	bridge.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || calls.Load() != 0 {
		t.Fatalf("status=%d upstream_calls=%d, want 403 and no upstream call", rec.Code, calls.Load())
	}
}
