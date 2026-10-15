package responsesbridge

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// P18 cell (a) provider 5xx and 403: every upstream status the matrix names
// maps to one stable failure class, is surfaced once, and is never retried by
// the bridge (the Controller, not the bridge, decides about a new attempt).
func TestP18UpstreamServerErrorsAndForbiddenAreClassifiedWithoutRetry(t *testing.T) {
	for _, want := range []struct {
		status int
		class  string
	}{
		{http.StatusForbidden, "authentication"},
		{http.StatusInternalServerError, "provider_failure"},
		{http.StatusBadGateway, "provider_failure"},
		{http.StatusGatewayTimeout, "provider_failure"},
	} {
		var calls atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(want.status)
		}))
		_, err := (HTTPUpstream{AllowLoopbackHTTP: true, URL: server.URL}).Do(context.Background(), ChatRequest{Model: DefaultModel})
		server.Close()
		failure, ok := err.(*UpstreamError)
		if !ok || failure.Status != want.status || failure.Class != want.class {
			t.Fatalf("status %d error = %#v, want class %q", want.status, err, want.class)
		}
		if calls.Load() != 1 {
			t.Fatalf("status %d reached the provider %d times, want exactly 1", want.status, calls.Load())
		}
	}
}

// P18 cell (a) provider timeout: an upstream that never answers is cut off by
// the configured timeout, classified as a timeout (504), and not retried.
func TestP18SlowUpstreamTimesOutAsGatewayTimeoutWithoutRetry(t *testing.T) {
	var calls atomic.Int32
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer server.Close()
	defer close(release)
	started := time.Now()
	_, err := (HTTPUpstream{AllowLoopbackHTTP: true, URL: server.URL, Timeout: 100 * time.Millisecond}).Do(context.Background(), ChatRequest{Model: DefaultModel})
	failure, ok := err.(*UpstreamError)
	if !ok || failure.Status != http.StatusGatewayTimeout || failure.Class != "timeout" {
		t.Fatalf("timeout error = %#v, want 504 timeout", err)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("timeout took %s, want it bounded by the configured 100ms", elapsed)
	}
	if calls.Load() != 1 {
		t.Fatalf("provider calls = %d, want 1 (no retry)", calls.Load())
	}
}

// P18 cell (a) provider outage through the bridge: an unreachable upstream is
// a network failure (502) and the bridge never emits a completed response.
func TestP18UnreachableUpstreamIsBadGatewayAndNeverCompletes(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := server.URL
	server.Close()
	bridge := newTestBridge(t, BridgeConfig{UpstreamURL: url, Model: DefaultModel})
	res := httptest.NewRecorder()
	bridge.ServeHTTP(res, authorizedRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"glm-5.3-flash","stream":true,"input":"hello"}`)))
	if res.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, body = %s; want 502", res.Code, res.Body.String())
	}
	if strings.Contains(res.Body.String(), "response.completed") {
		t.Fatalf("outage emitted response.completed: %s", res.Body.String())
	}
}
