package mcp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/orchestrator"
)

func TestControllerClientRefusesRedirectsOnEveryRequest(t *testing.T) {
	base := newTestServer(t)
	task := submitTestTask(t, base)
	started := call[RetryTaskResult](t, base, "start_attempt", raw(map[string]any{"task_id": task.Task.ID}))
	const secret = "synthetic-controller-secret"
	for _, status := range []int{301, 302, 303, 307, 308} {
		for _, host := range []string{"same-host", "cross-host"} {
			for _, operation := range []string{"start", "retry", "dispatch", "continue"} {
				t.Run(fmt.Sprintf("%d/%s/%s", status, host, operation), func(t *testing.T) {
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
						if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer "+secret {
							badAuth.Add(1)
						}
						w.Header().Set("Location", location)
						w.WriteHeader(status)
						_, _ = w.Write([]byte(secret))
					}))
					defer origin.Close()
					client, err := NewControllerClient(origin.URL, secret, base.store)
					if err != nil {
						t.Fatal(err)
					}
					injected := origin.Client()
					injected.Timeout = 3 * time.Second
					injected.CheckRedirect = func(*http.Request, []*http.Request) error { hookCalls.Add(1); return nil }
					client.httpClient = injected
					switch operation {
					case "start":
						_, _, err = client.StartAttempt(context.Background(), task.Task.ID, "worker")
					case "retry":
						_, _, err = client.RetryTask(context.Background(), task.Task.ID)
					case "dispatch":
						_, err = client.Dispatch(context.Background(), orchestrator.Request{TaskID: task.Task.ID, AttemptID: started.Attempt.ID, Prompt: "synthetic"})
					case "continue":
						err = client.SendMessageForAttempt(context.Background(), started.Attempt.ID, "synthetic")
					}
					if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("HTTP %d", status)) || strings.Contains(err.Error(), secret) {
						t.Errorf("redirect must return only a bounded status error without upstream secrets")
					}
					if originHits.Load() != 1 || badAuth.Load() != 0 || targetHits.Load() != 0 || forwarded.Load() != 0 || repeatedPosts.Load() != 0 || hookCalls.Load() != 0 {
						t.Errorf("origin=%d bad-auth=%d target=%d bearer=%d repeated-POST=%d injected-hook=%d", originHits.Load(), badAuth.Load(), targetHits.Load(), forwarded.Load(), repeatedPosts.Load(), hookCalls.Load())
					}
					if client.httpClient != injected || injected.Timeout != 3*time.Second || injected.CheckRedirect(&http.Request{}, nil) != nil {
						t.Fatal("the injected client was modified")
					}
				})
			}
		}
	}
}

type controllerErrorTransport func(*http.Request) (*http.Response, error)

func (f controllerErrorTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestControllerClientRedactsTransportErrorsAndPreservesCause(t *testing.T) {
	const secret = "synthetic-private-transport-detail"
	for _, cause := range []error{errors.New(secret), context.Canceled, context.DeadlineExceeded} {
		endpoint, _ := url.Parse("https://controller.example.invalid")
		client := &ControllerClient{baseURL: endpoint, token: secret, httpClient: &http.Client{Transport: controllerErrorTransport(func(*http.Request) (*http.Response, error) { return nil, cause })}}
		var output any
		err := client.postJSON(context.Background(), "/v1/tasks/t/dispatch", struct{}{}, &output)
		if err == nil || strings.Contains(err.Error(), secret) || !errors.Is(err, cause) {
			t.Error("transport error must be redacted while preserving errors.Is classification")
		}
	}
}

func TestControllerClientRedactsMalformedRedirectLocation(t *testing.T) {
	const secret = "synthetic-private-location"
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "http://["+secret)
		w.WriteHeader(http.StatusFound)
	}))
	defer origin.Close()
	endpoint, _ := url.Parse(origin.URL)
	client := &ControllerClient{baseURL: endpoint, httpClient: origin.Client()}
	var output any
	err := client.postJSON(context.Background(), "/v1/tasks/t/dispatch", struct{}{}, &output)
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Error("malformed Location must not be echoed in proxy errors")
	}
}
