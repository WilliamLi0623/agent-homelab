package sessionruntime

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// recordingTransport answers from a fixed script and records every request it
// receives. It opens no socket.
type recordingTransport struct {
	mu       sync.Mutex
	requests []*http.Request
	reply    func(*http.Request) *http.Response
}

func (t *recordingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	t.mu.Lock()
	t.requests = append(t.requests, request)
	t.mu.Unlock()
	return t.reply(request), nil
}

func (t *recordingTransport) seen() []*http.Request {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]*http.Request(nil), t.requests...)
}

func scriptedResponse(request *http.Request, status int, header http.Header, body string) *http.Response {
	if header == nil {
		header = http.Header{}
	}
	return &http.Response{StatusCode: status, Status: http.StatusText(status), Header: header, Body: io.NopCloser(strings.NewReader(body)), Request: request, ProtoMajor: 1, ProtoMinor: 1}
}

const auditSessionToken = "synthetic-session-credential-7f3a"

// A Session platform reply that redirects (here an HTTPS endpoint answering
// with a same-host plain-HTTP location) must not be followed for any method:
// the credential would be sent again, possibly in clear text, and the second
// body would become availability evidence.
func TestSessionPlatformGETNeverFollowsRedirects(t *testing.T) {
	t.Parallel()
	for _, location := range []string{
		"http://pve.example.invalid/api2/json/cluster/nextid?vmid=4000",
		"https://pve.example.invalid/api2/json/cluster/other?vmid=4000",
		"https://other.example.invalid/api2/json/cluster/nextid?vmid=4000",
	} {
		t.Run(location, func(t *testing.T) {
			transport := &recordingTransport{reply: func(request *http.Request) *http.Response {
				if request.URL.Scheme == "https" && request.URL.Host == "pve.example.invalid" && request.URL.Path == "/api2/json/cluster/nextid" {
					return scriptedResponse(request, http.StatusFound, http.Header{"Location": {location}}, "")
				}
				return scriptedResponse(request, http.StatusOK, nil, `{"data":"4000"}`)
			}}
			var callbacks int
			client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { callbacks++; return nil }}
			runtime, err := NewProxmoxRuntime(ProxmoxConfig{BaseURL: "https://pve.example.invalid", Node: "pve-node", Token: auditSessionToken, Client: client})
			if err != nil {
				t.Fatal(err)
			}
			available, err := runtime.TargetAvailable(context.Background(), 4000)
			requests := transport.seen()
			if err == nil || available || len(requests) != 1 || callbacks != 0 {
				t.Fatalf("redirected availability = %v, %v; requests=%d callbacks=%d; want one request, refusal, no caller redirect callback", available, err, len(requests), callbacks)
			}
			for _, request := range requests[1:] {
				if request.Header.Get("Authorization") != "" {
					t.Fatalf("credential forwarded to %s", request.URL)
				}
			}
			// The caller's client is not modified.
			if client.CheckRedirect == nil {
				t.Fatal("caller client redirect policy was cleared")
			}
		})
	}
}

// A direct 200 reply still proves availability (positive control).
func TestSessionPlatformGETWithoutRedirectStillWorks(t *testing.T) {
	t.Parallel()
	transport := &recordingTransport{reply: func(request *http.Request) *http.Response {
		if request.Header.Get("Authorization") != auditSessionToken {
			return scriptedResponse(request, http.StatusUnauthorized, nil, "")
		}
		return scriptedResponse(request, http.StatusOK, nil, `{"data":"4000"}`)
	}}
	runtime, err := NewProxmoxRuntime(ProxmoxConfig{BaseURL: "https://pve.example.invalid", Node: "pve-node", Token: auditSessionToken, Client: &http.Client{Transport: transport}})
	if err != nil {
		t.Fatal(err)
	}
	if available, err := runtime.TargetAvailable(context.Background(), 4000); err != nil || !available || len(transport.seen()) != 1 {
		t.Fatalf("availability = %v, %v; requests=%d", available, err, len(transport.seen()))
	}
}

const auditPrivateReply = "PRIVATE-UPSTREAM-DIAGNOSTIC-7f3a"

// Upstream reply bodies are kept for internal classification only: no
// printable error, for a read or for a mutation, carries them.
func TestSessionPlatformErrorsDoNotCarryReplyBodies(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		method string
		status int
	}{
		{"get-502", http.MethodGet, http.StatusBadGateway},
		{"get-403", http.MethodGet, http.StatusForbidden},
		{"post-500", http.MethodPost, http.StatusInternalServerError},
		{"post-400", http.MethodPost, http.StatusBadRequest},
		{"post-302", http.MethodPost, http.StatusFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var arrivals atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				arrivals.Add(1)
				if tc.status == http.StatusFound {
					w.Header().Set("Location", "/elsewhere")
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, `{"errors":{"detail":"`+auditPrivateReply+`"}}`)
			}))
			defer server.Close()
			runtime, err := NewProxmoxRuntime(ProxmoxConfig{BaseURL: server.URL, Node: "pve-node", Token: auditSessionToken, Client: server.Client()})
			if err != nil {
				t.Fatal(err)
			}
			var err2 error
			if tc.method == http.MethodGet {
				_, err2 = runtime.TargetAvailable(context.Background(), 4000)
			} else {
				err2 = runtime.request(context.Background(), tc.method, "/mutation", url.Values{"value": {"1"}}, nil)
			}
			if arrivals.Load() != 1 {
				t.Fatalf("arrivals = %d, want exactly one", arrivals.Load())
			}
			if err2 == nil {
				t.Fatal("upstream failure was not reported")
			}
			if strings.Contains(err2.Error(), auditPrivateReply) || strings.Contains(err2.Error(), auditSessionToken) {
				t.Fatalf("error text carries the upstream reply: %q", err2.Error())
			}
		})
	}
}

// The body still classifies the global VMID collision (positive control).
func TestSessionPlatformCollisionClassificationStillReadsTheBody(t *testing.T) {
	t.Parallel()
	transport := &recordingTransport{reply: func(request *http.Request) *http.Response {
		return scriptedResponse(request, http.StatusBadRequest, nil, `{"errors":{"vmid":"VM 4000 already exists"}}`)
	}}
	runtime, err := NewProxmoxRuntime(ProxmoxConfig{BaseURL: "https://pve.example.invalid", Node: "pve-node", Token: auditSessionToken, Client: &http.Client{Transport: transport}})
	if err != nil {
		t.Fatal(err)
	}
	available, err := runtime.TargetAvailable(context.Background(), 4000)
	if err != nil || available {
		t.Fatalf("collision = %v, %v; want unavailable without error", available, err)
	}
	var statusErr *proxmoxHTTPError
	err = runtime.request(context.Background(), http.MethodGet, "/x", nil, nil)
	if !errors.As(err, &statusErr) || statusErr.StatusCode != http.StatusBadRequest {
		t.Fatalf("typed status error lost: %v", err)
	}
}
