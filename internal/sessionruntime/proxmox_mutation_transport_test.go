package sessionruntime

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
)

func TestMutationTransportRejectsRedirectWithoutSecondArrival(t *testing.T) {
	t.Parallel()
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		for _, code := range []int{301, 302, 303, 307, 308} {
			t.Run(fmt.Sprintf("%s/%d", method, code), func(t *testing.T) {
				var arrivals atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					arrivals.Add(1)
					if r.URL.Path == "/api2/json/mutation" {
						http.Redirect(w, r, "/redirected", code)
						return
					}
					fmt.Fprint(w, `{"data":null}`)
				}))
				defer server.Close()
				client := server.Client()
				var callbackCalls atomic.Int32
				client.CheckRedirect = func(*http.Request, []*http.Request) error { callbackCalls.Add(1); return nil }
				runtime, err := NewProxmoxRuntime(ProxmoxConfig{BaseURL: server.URL, Node: "pve-node", Token: "test", Client: client})
				if err != nil {
					t.Fatal(err)
				}
				err = runtime.request(context.Background(), method, "/mutation", url.Values{"value": {"1"}}, nil)
				if !errors.Is(err, ErrOutcomeUnknown) || arrivals.Load() != 1 || callbackCalls.Load() != 0 {
					t.Fatalf("redirect must remain ambiguous with one arrival and no caller redirect callback: err=%v arrivals=%d callbacks=%d", err, arrivals.Load(), callbackCalls.Load())
				}
				// Reads refuse redirects too (no credential is resent), and the
				// caller-owned client's callback is never consulted.
				if err := runtime.request(context.Background(), http.MethodGet, "/mutation", nil, nil); err == nil || arrivals.Load() != 2 {
					t.Fatalf("redirected read = %v arrivals=%d, want refusal after one more arrival", err, arrivals.Load())
				}
				if callbackCalls.Load() != 0 || client.CheckRedirect == nil {
					t.Fatal("caller redirect callback was consulted or cleared")
				}
			})
		}
	}
}

func TestMutationTransportDoesNotReuseConnectionOrReplayDroppedResponse(t *testing.T) {
	t.Parallel()
	var arrivals atomic.Int32
	var lastRemote string
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		arrivals.Add(1)
		mu.Lock()
		if lastRemote == r.RemoteAddr {
			t.Error("mutation reused a connection")
		}
		lastRemote = r.RemoteAddr
		mu.Unlock()
		if r.URL.Path == "/api2/json/drop" {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			conn.Close()
			return
		}
		fmt.Fprint(w, `{"data":null}`)
	}))
	defer server.Close()
	runtime, err := NewProxmoxRuntime(ProxmoxConfig{BaseURL: server.URL, Node: "pve-node", Token: "test", Client: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/first", "/second"} {
		if err := runtime.request(context.Background(), http.MethodPut, path, url.Values{"value": {"1"}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := runtime.request(context.Background(), http.MethodDelete, "/drop", nil, nil); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("dropped response: %v", err)
	}
	if arrivals.Load() != 3 {
		t.Fatalf("wanted 3 arrivals, got %d", arrivals.Load())
	}
}
