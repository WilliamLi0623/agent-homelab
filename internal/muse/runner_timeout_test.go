package muse

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// A provider that accepts a request and then goes silent must end the run with
// an error, and the request must not be sent again.
func TestRunnerBoundsUnansweredProviderRequest(t *testing.T) {
	responses := func(server *httptest.Server) ResponsesClient {
		return NewHTTPClient(server.URL, "test-key", server.Client())
	}
	chat := func(server *httptest.Server) ResponsesClient {
		return NewChatHTTPClient(server.URL, "test-key", server.Client())
	}
	for _, test := range []struct {
		name      string
		client    func(*httptest.Server) ResponsesClient
		startBody bool
	}{
		{name: "responses without headers", client: responses},
		{name: "responses with an unfinished body", client: responses, startBody: true},
		{name: "chat without headers", client: chat},
		{name: "chat with an unfinished body", client: chat, startBody: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var requests atomic.Int32
			release := make(chan struct{})
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				if test.startBody {
					_, _ = w.Write([]byte(`{"id":`))
					w.(http.Flusher).Flush()
				}
				<-release
			}))
			server.EnableHTTP2 = true // The production chat client speaks HTTP/2.
			server.StartTLS()
			defer server.Close()
			defer close(release)

			runner := NewRunner(test.client(server), NewTerminal(t.TempDir()), "muse-spark-1.3-contributor")
			runner.RequestTimeout = 2 * time.Second
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := runner.Run(ctx, "do it")
				done <- err
			}()
			select {
			case err := <-done:
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("error = %v, want a deadline error", err)
				}
			case <-time.After(30 * time.Second):
				t.Fatal("the run is still waiting for a provider that never answers")
			}
			if got := requests.Load(); got != 1 {
				t.Fatalf("provider requests = %d, want 1", got)
			}
		})
	}
}

type deadlineClient struct {
	scriptedClient
	deadlines []time.Time
}

func (c *deadlineClient) CreateResponse(ctx context.Context, request Request) (Response, error) {
	deadline, _ := ctx.Deadline()
	c.deadlines = append(c.deadlines, deadline)
	time.Sleep(50 * time.Millisecond)
	return c.scriptedClient.CreateResponse(ctx, request)
}

// The limit belongs to one request: a later request gets all of it again, and a
// Runner built without the field still has the default.
func TestRunnerGivesEachRequestItsOwnTimeout(t *testing.T) {
	client := &deadlineClient{scriptedClient: scriptedClient{responses: []Response{
		functionCallResponse("resp-1", "call-1", `{"command":"echo ok"}`),
		messageResponse("resp-2", "done"),
	}}}
	runner := &Runner{Client: client, Terminal: NewTerminal(t.TempDir()), Model: "muse-spark-1.3-contributor"}
	started := time.Now()
	if _, err := runner.Run(context.Background(), "do it"); err != nil {
		t.Fatal(err)
	}
	finished := time.Now()
	if len(client.deadlines) != 2 {
		t.Fatalf("requests = %d, want 2", len(client.deadlines))
	}
	for i, deadline := range client.deadlines {
		if deadline.Before(started.Add(defaultRequestTimeout)) || deadline.After(finished.Add(defaultRequestTimeout)) {
			t.Fatalf("request %d deadline = %v, want %v after it started", i+1, deadline, defaultRequestTimeout)
		}
	}
	if second := client.deadlines[1].Sub(client.deadlines[0]); second < 50*time.Millisecond {
		t.Fatalf("second deadline is %v after the first; the requests share one limit", second)
	}
}
