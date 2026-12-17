package opsmcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/opsmcp/testfixture"
)

// The preflight schema requires site.network.pve_transport == "https";
// tools/provisioning/preflight.py enforces that const without a loopback exception.
var refusedProxmoxURLs = []struct{ name, base string }{
	{"dns", "http://pve-node.example.invalid:8006"},
	{"ipv4", "http://192.0.2.1:8006"},
	{"localhost", "http://localhost:8006"},
	{"localhost-uppercase", "http://LOCALHOST:8006"},
	{"localhost-dot", "http://localhost.:8006"},
	{"localhost-lookalike", "http://localhost.example.invalid:8006"},
	{"ipv4-loopback", "http://127.0.0.1:8006"},
	{"ipv4-loopback-range", "http://127.255.255.254:8006"},
	{"ipv6-loopback", "http://[::1]:8006"},
	{"ipv6-expanded", "http://[0:0:0:0:0:0:0:1]:8006"},
	// Construct a URL value so hygiene need not classify a mapped IPv6 URL authority.
	{"ipv6-mapped", (&url.URL{Scheme: "http", Host: "[::ffff:127.0.0.1]:8006"}).String()},
	{"ipv6-zone", "http://[::1%25lo]:8006"},
	{"userinfo-host", "http://localhost@pve-node.example.invalid:8006"},
	{"userinfo-loopback", "http://pve-node.example.invalid@localhost:8006"},
	{"userinfo-encoded", "http://localhost%40pve-node.example.invalid@192.0.2.1:8006"},
	{"https-userinfo", "https://user:synthetic-password@pve-node.example.invalid:8006"},
	{"relative", "//pve-node.example.invalid:8006"},
	{"opaque", "https:pve-node.example.invalid"},
	{"other-scheme", "ftp://pve-node.example.invalid:8006"},
	{"missing-host", "https://:8006"},
	{"malformed", "http://[::1"},
}

var acceptedProxmoxURLs = []string{
	"https://pve-node.example.invalid:8006",
	"https://192.0.2.1:8006",
	"https://localhost:8006",
	"https://127.0.0.1:8006",
	"https://[::1]:8006",
	"https://pve-node.example.invalid/proxmox/",
}

func TestN01LoadConfigRequiresHTTPS(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	env := map[string]string{
		"HOMELAB_OPS_MCP_PVE_NODE":            "pve-node",
		"HOMELAB_OPS_MCP_SSH_HOSTS":           "worker.example.invalid,pve-node",
		"HOMELAB_OPS_MCP_MAX_WORKERS":         "2",
		"HOMELAB_OPS_MCP_RUN_RUNTIME_SECONDS": "60",
		"HOMELAB_OPS_MCP_RUN_FILE_SIZE_BYTES": "1048576",
		"HOMELAB_OPS_MCP_MAX_LARGE":           "1",
		"HOMELAB_OPS_MCP_VM101_MAX_RUNS":      "1",
		"HOMELAB_OPS_MCP_VM101_HOST":          "pve-node",
		"HOMELAB_OPS_MCP_STATE_PATH":          filepath.Join(dir, "state.json"),
		"HOMELAB_OPS_MCP_CLIENT_GENERATION":   "1",
		"HOMELAB_OPS_MCP_AUDIT_PATH":          filepath.Join(dir, "audit.ndjson"),
		"HOMELAB_OPS_MCP_SSH_BINARY":          "/usr/bin/ssh",
		"HOMELAB_OPS_MCP_PVE_TOKEN":           "synthetic-n01-token",
	}
	for k, v := range testfixture.TrustFiles(t, "worker.example.invalid") {
		env[k] = v
	}
	for _, tc := range refusedProxmoxURLs {
		t.Run(tc.name, func(t *testing.T) {
			env["HOMELAB_OPS_MCP_PVE_BASE_URL"] = tc.base
			if _, err := LoadConfig(env); !errors.Is(err, ErrInvalidArguments) {
				t.Fatalf("unsafe endpoint accepted or wrong error: %v", err)
			}
		})
	}
	for _, base := range acceptedProxmoxURLs {
		t.Run(base, func(t *testing.T) {
			env["HOMELAB_OPS_MCP_PVE_BASE_URL"] = base
			cfg, err := LoadConfig(env)
			if err != nil || cfg.PVEBaseURL != base {
				t.Fatalf("HTTPS endpoint rejected: %v", err)
			}
		})
	}
}

type n01RoundTripper func(*http.Request) (*http.Response, error)

func (f n01RoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func n01Response(r *http.Request, status int, headers http.Header) *http.Response {
	return &http.Response{
		StatusCode: status, Status: fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header: headers, Body: io.NopCloser(strings.NewReader(`{"data":[]}`)), Request: r,
	}
}

func TestN01ProxmoxTransportRequiresHTTPS(t *testing.T) {
	t.Parallel()
	for _, tc := range refusedProxmoxURLs {
		for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodDelete} {
			t.Run(tc.name+"/"+method, func(t *testing.T) {
				calls, authorized := 0, 0
				client := &http.Client{Transport: n01RoundTripper(func(r *http.Request) (*http.Response, error) {
					calls++
					if r.Header.Get("Authorization") != "" {
						authorized++
					}
					return n01Response(r, http.StatusOK, nil), nil
				})}
				// Deliberately bypass LoadConfig: the HTTP boundary must protect itself.
				p := NewProxmoxHTTP(ProxmoxHTTPConfig{BaseURL: tc.base, Token: "synthetic-n01-token", Client: client})
				response, err := p.do(context.Background(), method, "/cluster/resources?type=vm", nil)
				if response != nil {
					response.Body.Close()
				}
				if err == nil || calls != 0 || authorized != 0 {
					t.Fatalf("unsafe endpoint reached transport: error=%v calls=%d authorized=%d", err, calls, authorized)
				}
				if strings.Contains(err.Error(), "synthetic-") {
					t.Fatal("refusal exposed synthetic credentials")
				}
			})
		}
	}
}

func TestN01ProxmoxTransportAcceptsHTTPS(t *testing.T) {
	t.Parallel()
	for _, base := range acceptedProxmoxURLs {
		t.Run(base, func(t *testing.T) {
			calls := 0
			client := &http.Client{Transport: n01RoundTripper(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.URL.Scheme != "https" || r.Header.Get("Authorization") != "synthetic-n01-token" {
					t.Error("HTTPS request missing configured authorization")
				}
				if r.URL.RawQuery != "type=vm" {
					t.Error("API query lost")
				}
				return n01Response(r, http.StatusOK, nil), nil
			})}
			p := NewProxmoxHTTP(ProxmoxHTTPConfig{BaseURL: base, Token: "synthetic-n01-token", Client: client})
			if _, err := p.ListWorkers(context.Background()); err != nil || calls != 1 {
				t.Fatalf("HTTPS request failed: error=%v calls=%d", err, calls)
			}
		})
	}
}

func TestN01ProxmoxRedirectsNeverForwardCredentials(t *testing.T) {
	t.Parallel()
	targets := []string{
		"/redirected", "https://pve-node.example.invalid/redirected",
		"https://other.example.invalid/redirected", "http://pve-node.example.invalid/redirected",
		"http://192.0.2.1/redirected", "http://localhost/redirected",
		"http://127.0.0.1/redirected", "http://[::1]/redirected",
		"http://[0:0:0:0:0:0:0:1]/redirected", "http://localhost.example.invalid/redirected",
		"http://localhost@pve-node.example.invalid/redirected",
	}
	for _, status := range []int{301, 302, 303, 307, 308} {
		for _, target := range targets {
			for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
				t.Run(fmt.Sprintf("%d/%s/%s", status, method, target), func(t *testing.T) {
					calls, redirectChecks := 0, 0
					transport := n01RoundTripper(func(r *http.Request) (*http.Response, error) {
						calls++
						if calls > 1 {
							t.Error("redirect target reached transport")
							return n01Response(r, http.StatusOK, nil), nil
						}
						if r.URL.Scheme != "https" || r.Header.Get("Authorization") != "synthetic-n01-token" {
							t.Error("initial HTTPS request missing configured authorization")
						}
						return n01Response(r, status, http.Header{"Location": {target}}), nil
					})
					client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
						redirectChecks++
						return nil
					}}
					p := NewProxmoxHTTP(ProxmoxHTTPConfig{BaseURL: "https://pve-node.example.invalid", Token: "synthetic-n01-token", Client: client})
					err := p.MutateForTest(context.Background(), method, "/mutation", url.Values{"value": {"1"}})
					if err == nil || (method != http.MethodGet && !errors.Is(err, ErrOutcomeUncertain)) {
						t.Fatalf("redirect did not preserve refusal/UNKNOWN: %v", err)
					}
					if calls != 1 || redirectChecks != 0 {
						t.Fatalf("redirect followed: calls=%d caller redirect checks=%d", calls, redirectChecks)
					}
					// Constructor must override only its own copy of the client.
					if err := client.CheckRedirect(nil, nil); err != nil || redirectChecks != 1 {
						t.Fatal("caller redirect policy was modified")
					}
				})
			}
		}
	}
}
