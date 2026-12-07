package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestUIBFFDoesNotFollowControllerRedirects(t *testing.T) {
	const secret = "synthetic-service-secret"
	for _, status := range []int{301, 302, 303, 307, 308} {
		for _, host := range []string{"same-host", "cross-host"} {
			for _, endpoint := range []struct{ method, path string }{
				{http.MethodGet, "/ui/api/tasks"},
				{http.MethodGet, "/ui/api/tasks/t/events/stream"},
				{http.MethodPost, "/ui/api/tasks/t/messages"},
			} {
				t.Run(fmt.Sprintf("%d/%s/%s%s", status, host, endpoint.method, endpoint.path), func(t *testing.T) {
					var originHits, targetHits, forwarded, repeatedPosts, hookCalls, badAuth atomic.Int32
					target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						targetHits.Add(1)
						if r.Header.Get("Authorization") != "" {
							forwarded.Add(1)
						}
						if r.Method == http.MethodPost {
							repeatedPosts.Add(1)
						}
						_, _ = w.Write([]byte(`{}`))
					}))
					defer target.Close()
					location := target.URL + "/follow?private=" + secret
					if host == "cross-host" {
						location = strings.Replace(location, "127.0.0.1", "localhost", 1)
					}
					origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						originHits.Add(1)
						if r.Method != endpoint.method || r.Header.Get("Authorization") != "Bearer "+secret {
							badAuth.Add(1)
						}
						w.Header().Set("Location", location)
						w.WriteHeader(status)
						_, _ = w.Write([]byte(secret))
					}))
					defer origin.Close()
					injected := origin.Client()
					injected.Timeout = 3 * time.Second
					injected.CheckRedirect = func(*http.Request, []*http.Request) error { hookCalls.Add(1); return nil }
					original := http.DefaultClient
					http.DefaultClient = injected
					t.Cleanup(func() { http.DefaultClient = original })
					controller, _ := url.Parse(origin.URL)
					// The BFF has its own Controller client; the test injects the
					// redirect-following TLS client there, and also keeps it as
					// http.DefaultClient to prove neither is modified.
					handler := newUIHandler(uiConfig{ControllerURL: controller, OperatorToken: "synthetic-operator", ControllerServiceToken: secret, upstreamClient: injected})
					request := httptest.NewRequest(endpoint.method, endpoint.path, strings.NewReader(`{}`))
					request.Header.Set("Authorization", "Bearer synthetic-operator")
					recorder := httptest.NewRecorder()
					handler.ServeHTTP(recorder, request)
					if recorder.Code != http.StatusBadGateway || strings.Contains(recorder.Body.String(), secret) || recorder.Header().Get("Location") != "" {
						t.Errorf("refused redirect must return redacted 502 without Location; status=%d", recorder.Code)
					}
					if originHits.Load() != 1 || badAuth.Load() != 0 || targetHits.Load() != 0 || forwarded.Load() != 0 || repeatedPosts.Load() != 0 || hookCalls.Load() != 0 {
						t.Errorf("origin=%d bad-auth=%d target=%d bearer=%d repeated-POST=%d injected-hook=%d", originHits.Load(), badAuth.Load(), targetHits.Load(), forwarded.Load(), repeatedPosts.Load(), hookCalls.Load())
					}
					if http.DefaultClient != injected || injected.Timeout != 3*time.Second || injected.CheckRedirect(&http.Request{}, nil) != nil {
						t.Fatal("http.DefaultClient was modified")
					}
				})
			}
		}
	}
}

func TestUIBFFRedactsMalformedRedirectLocation(t *testing.T) {
	const secret = "synthetic-private-location"
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "http://["+secret)
		w.WriteHeader(http.StatusFound)
	}))
	defer origin.Close()
	controller, _ := url.Parse(origin.URL)
	handler := newUIHandler(uiConfig{ControllerURL: controller, OperatorToken: "synthetic"})
	request := httptest.NewRequest(http.MethodGet, "/ui/api/tasks", nil)
	request.Header.Set("Authorization", "Bearer synthetic")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadGateway || strings.Contains(recorder.Body.String(), secret) {
		t.Error("malformed Location must produce a redacted 502")
	}
}
