package sessionruntime

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// TestTransport_MutatingRequestsNoRedirect verifies that mutating requests
// (e.g. POST /status/start, PUT /config, DELETE) reject 3xx redirects
// instead of following them, ensuring at most one HTTP arrival per mutation issuance.
func TestTransport_MutatingRequestsNoRedirect(t *testing.T) {
	var arrivals int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/tasks/") {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"data":{"status":"stopped","exitstatus":"OK"}}`))
			return
		}
		atomic.AddInt32(&arrivals, 1)
		if r.URL.Path == "/api2/json/nodes/pve-node/lxc/4001/status/start" {
			http.Redirect(w, r, "/api2/json/nodes/pve-node/lxc/4001/redirected", http.StatusTemporaryRedirect)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"data":"UPID:pve-node:00000001:00000001:00000001:vzstart:4001:root@pam:"}`))
	}))
	defer server.Close()

	runtime, err := NewProxmoxRuntime(ProxmoxConfig{
		BaseURL: server.URL,
		Node:    "pve-node",
		Token:   "token",
		Client:  server.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Mutating request Start must NOT follow redirect to /redirected
	err = runtime.Start(context.Background(), 4001)
	if err == nil {
		t.Fatalf("expected error on redirect for mutating request, got nil")
	}

	if got := atomic.LoadInt32(&arrivals); got != 1 {
		t.Fatalf("expected exactly 1 arrival for mutating request on redirect, got %d", got)
	}
}

// TestTransport_MutatingRequestsNoRetryOnDroppedConnection verifies that when a
// connection drops mid-flight on a mutating request, the transport does not
// silently re-send the request body on a new connection.
func TestTransport_MutatingRequestsNoRetryOnDroppedConnection(t *testing.T) {
	var arrivals int32
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			atomic.AddInt32(&arrivals, 1)
			buf := make([]byte, 512)
			_, _ = conn.Read(buf)
			// Close connection immediately without responding
			_ = conn.Close()
		}
	}()

	runtime, err := NewProxmoxRuntime(ProxmoxConfig{
		BaseURL: "http://" + listener.Addr().String(),
		Node:    "pve-node",
		Token:   "token",
	})
	if err != nil {
		t.Fatal(err)
	}

	err = runtime.Start(context.Background(), 4001)
	if err == nil {
		t.Fatalf("expected error on dropped connection, got nil")
	}

	if got := atomic.LoadInt32(&arrivals); got != 1 {
		t.Fatalf("expected exactly 1 arrival on dropped connection, got %d", got)
	}
}
