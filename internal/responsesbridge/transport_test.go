package responsesbridge

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestHTTPUpstreamBoundaryRefusesEveryRedirect(t *testing.T) {
	for _, status := range []int{301, 302, 303, 307, 308} {
		for _, location := range []string{"/redirected", "https://other.example.invalid/redirected", "http://example.invalid/redirected"} {
			t.Run(fmt.Sprintf("%d/%s", status, location), func(t *testing.T) {
				calls, callbacks := 0, 0
				client := &http.Client{Timeout: time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { callbacks++; return nil }}
				client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
					calls++
					if calls > 1 {
						t.Errorf("redirect target received a request (credential=%t body=%t)", r.Header.Get("Authorization") != "", r.Body != nil)
						return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
					}
					if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer synthetic-provider-secret" {
						t.Error("initial provider request missing method or synthetic authorization")
					}
					return &http.Response{StatusCode: status, Header: http.Header{"Location": []string{location}}, Body: io.NopCloser(strings.NewReader("synthetic-provider-detail"))}, nil
				})
				_, err := (HTTPUpstream{URL: "https://example.invalid/v1", APIKey: "synthetic-provider-secret", Client: client}).Do(context.Background(), ChatRequest{Model: DefaultModel})
				failure, ok := err.(*UpstreamError)
				if !ok || failure.Status != 502 || failure.Class != "redirect_refused" || calls != 1 || callbacks != 0 {
					t.Errorf("redirect result classified=%t calls=%d callbacks=%d", ok, calls, callbacks)
				}
				// The injected client's policy must remain intact.
				if err := client.CheckRedirect(nil, nil); err != nil || callbacks != 1 || client.Timeout != time.Second {
					t.Error("supplied client was mutated")
				}
			})
		}
	}
}

func TestHTTPUpstreamBoundaryRejectsUnsafeURLsBeforeTransport(t *testing.T) {
	for _, rawURL := range []string{"http://example.invalid/v1", "http://192.0.2.1/v1", "http://127.0.0.1:8080/v1", "https://user:synthetic-private-detail@example.invalid/v1", "https://example.invalid/v1?secret=synthetic-private-detail", "https://example.invalid/v1#fragment", "file:///synthetic-private-detail", "://synthetic-private-detail"} {
		t.Run(rawURL, func(t *testing.T) {
			calls := 0
			client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				calls++
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
			})}
			_, err := (HTTPUpstream{URL: rawURL, Client: client}).Do(context.Background(), ChatRequest{Model: DefaultModel})
			if err == nil || calls != 0 || strings.Contains(err.Error(), "synthetic-private-detail") || len(err.Error()) > 256 {
				t.Fatalf("unsafe URL: rejected=%t calls=%d", err != nil, calls)
			}
		})
	}
}

func TestHTTPUpstreamBoundaryExplicitLoopbackHTTP(t *testing.T) {
	for _, tc := range []struct {
		url   string
		valid bool
	}{
		{"http://127.0.0.1:8080/v1", true},
		{"http://[::1]:8080/v1", true},
		{"http://localhost:8080/v1", false},
		{"http://example.invalid/v1", false},
		{"http://192.0.2.1/v1", false},
		{"http://127.0.0.1.example.invalid/v1", false},
		{"http://127.0.0.1:0/v1", false},
		{"http://127.0.0.1:65536/v1", false},
		{"http://127.0.0.1:/v1", false},
	} {
		t.Run(tc.url, func(t *testing.T) {
			calls := 0
			client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.URL.Path != "/v1/chat/completions" || r.GetBody != nil {
					t.Error("wrong endpoint or replayable POST body")
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("ok")), Header: make(http.Header)}, nil
			})}
			resp, err := (HTTPUpstream{URL: tc.url, AllowLoopbackHTTP: true, Client: client}).Do(context.Background(), ChatRequest{Model: DefaultModel})
			if resp != nil {
				resp.Body.Close()
			}
			if (err == nil) != tc.valid || (calls == 1) != tc.valid {
				t.Fatalf("accepted=%t calls=%d want_valid=%t", err == nil, calls, tc.valid)
			}
		})
	}
}

func TestHTTPUpstreamBoundaryCancellationAndFailureDoNotRetry(t *testing.T) {
	for _, tc := range []struct {
		name    string
		failure error
		class   string
		status  int
	}{
		{"cancelled", context.Canceled, "client_cancelled", 499},
		{"timeout", context.DeadlineExceeded, "timeout", 504},
		{"network", errors.New("synthetic-private-network-detail"), "network", 502},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				calls++
				return nil, tc.failure
			})}
			_, err := (HTTPUpstream{URL: "https://example.invalid/v1", Timeout: time.Second, Client: client}).Do(context.Background(), ChatRequest{Model: DefaultModel})
			failure, ok := err.(*UpstreamError)
			if !ok || failure.Status != tc.status || failure.Class != tc.class || calls != 1 {
				t.Fatalf("error=%v calls=%d", err, calls)
			}
			if strings.Contains(err.Error(), "synthetic-private") || len(err.Error()) > 256 {
				t.Fatal("transport leaked private failure details")
			}
		})
	}
}

func TestHTTPUpstreamBoundaryContextSurvivesUntilBodyClose(t *testing.T) {
	var requestCtx context.Context
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		requestCtx = r.Context()
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("data: [DONE]\n\n")), Header: make(http.Header)}, nil
	})}
	resp, err := (HTTPUpstream{URL: "https://example.invalid/v1", Timeout: time.Second, Client: client}).Do(context.Background(), ChatRequest{Model: DefaultModel, Stream: true})
	if err != nil {
		t.Fatal(err)
	}
	if requestCtx.Err() != nil {
		t.Fatal("stream context cancelled before body consumption")
	}
	if _, err := io.ReadAll(resp.Body); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if requestCtx.Err() != context.Canceled {
		t.Fatal("closing body did not release request context")
	}
}

func TestHTTPUpstreamMapsProviderFailuresWithoutRetry(t *testing.T) {
	for _, want := range []struct {
		status int
		class  string
	}{
		{http.StatusBadRequest, "invalid_request"},
		{http.StatusUnauthorized, "authentication"},
		{http.StatusTooManyRequests, "rate_limit"},
		{http.StatusServiceUnavailable, "provider_failure"},
	} {
		calls := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			w.WriteHeader(want.status)
		}))
		_, err := (HTTPUpstream{AllowLoopbackHTTP: true, URL: server.URL}).Do(context.Background(), ChatRequest{Model: DefaultModel})
		server.Close()
		failure, ok := err.(*UpstreamError)
		if !ok || failure.Status != want.status || failure.Class != want.class {
			t.Fatalf("status %d error = %#v", want.status, err)
		}
		if calls != 1 {
			t.Fatalf("status %d was retried %d times", want.status, calls-1)
		}
	}
}

func TestHTTPUpstreamKeepsRequestContextUntilStreamingBodyIsClosed(t *testing.T) {
	headersSent := make(chan struct{})
	releaseBody := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		close(headersSent)
		<-releaseBody
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer server.Close()

	resp, err := (HTTPUpstream{AllowLoopbackHTTP: true, URL: server.URL, Timeout: time.Second}).Do(context.Background(), ChatRequest{Model: DefaultModel, Stream: true})
	if err != nil {
		t.Fatalf("Do() error = %v", err)
	}
	<-headersSent
	close(releaseBody)
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("read stream body after Do() returned: %v", err)
	}
	if string(body) != "data: [DONE]\n\n" {
		t.Fatalf("stream body = %q", body)
	}
}

func TestLocalErrorsRemainDistinct(t *testing.T) {
	for _, status := range []int{400, 401, 403, 429, 500, 502, 503, 504} {
		if got := localStatus(&UpstreamError{Status: status, Class: "test"}); got != status {
			t.Errorf("localStatus(%d) = %d", status, got)
		}
	}
	if got := localStatus(context.DeadlineExceeded); got != 504 {
		t.Errorf("timeout status = %d", got)
	}
	if got := localStatus(errors.New("connection reset")); got != 502 {
		t.Errorf("network status = %d", got)
	}
}

func TestHTTPUpstreamDoesNotLeakProviderErrorBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"message":"super-secret-provider-detail"}`))
	}))
	defer server.Close()
	_, err := (HTTPUpstream{AllowLoopbackHTTP: true, URL: server.URL}).Do(context.Background(), ChatRequest{Model: DefaultModel})
	if err == nil || strings.Contains(err.Error(), "super-secret-provider-detail") {
		t.Fatalf("provider body leaked: %v", err)
	}
}

func TestHTTPUpstreamClassifiesClientCancellationSeparatelyFromNetworkFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := (HTTPUpstream{AllowLoopbackHTTP: true, URL: server.URL}).Do(ctx, ChatRequest{Model: DefaultModel})
	failure, ok := err.(*UpstreamError)
	if !ok || failure.Status != 499 || failure.Class != "client_cancelled" {
		t.Fatalf("cancellation error = %#v", err)
	}
	if got := errorClass(err); got != "upstream_client_cancelled" {
		t.Fatalf("error class = %q", got)
	}
}

func TestHTTPUpstreamSendsConfiguredCodingAgentUserAgent(t *testing.T) {
	const want = "codex_cli_rs/0.156.1 (Ubuntu 24.04; x86_64) bash/5.2"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.UserAgent(); got != want {
			t.Errorf("User-Agent = %q, want %q", got, want)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer server.Close()
	if _, err := (HTTPUpstream{AllowLoopbackHTTP: true, URL: server.URL, UserAgent: want}).Do(context.Background(), ChatRequest{Model: DefaultModel}); err != nil {
		t.Fatal(err)
	}
}
