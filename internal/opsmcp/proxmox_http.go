package opsmcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// ProxmoxHTTPConfig configures the Proxmox HTTP boundary. The token arrives
// from deployment configuration (env var name in Config.TokenEnvVar), never
// from source.
type ProxmoxHTTPConfig struct {
	BaseURL string
	Node    string
	Pool    string
	Token   string
	Client  *http.Client
}

// ProxmoxHTTP is the production Proxmox boundary. Tests use fakes; this type
// exists so the redirect-refusal and reply-framing policy is shared and
// reviewed in one place.
type ProxmoxHTTP struct {
	baseURL string
	node    string
	pool    string
	token   string
	client  *http.Client
}

// NewProxmoxHTTP builds the boundary with redirect refusal on the client.
func NewProxmoxHTTP(config ProxmoxHTTPConfig) *ProxmoxHTTP {
	client := config.Client
	if client == nil {
		client = http.DefaultClient
	}
	// Never follow redirects: a redirect on a mutating call keeps the outcome
	// UNKNOWN (H4) instead of resubmitting credentials or bodies elsewhere.
	refusing := *client
	refusing.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &ProxmoxHTTP{
		baseURL: strings.TrimRight(config.BaseURL, "/"),
		node:    config.Node,
		pool:    config.Pool,
		token:   config.Token,
		client:  &refusing,
	}
}

func (p *ProxmoxHTTP) endpoint(path string) string { return p.baseURL + "/api2/json" + path }

func (p *ProxmoxHTTP) do(ctx context.Context, method, path string, form url.Values) (*http.Response, error) {
	var body *strings.Reader
	if form == nil {
		body = strings.NewReader("")
	} else {
		body = strings.NewReader(form.Encode())
	}
	request, err := http.NewRequestWithContext(ctx, method, p.endpoint(path), body)
	if err != nil {
		return nil, err
	}
	if p.token != "" {
		request.Header.Set("Authorization", p.token)
	}
	if form != nil {
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	response, err := p.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("%w: proxmox %s %s: %v", ErrOutcomeUncertain, method, path, err)
	}
	// Refused redirects stay UNKNOWN on mutating calls (H4). Reads surface a
	// plain error so callers do not mistake a redirect for data.
	if response.StatusCode >= 300 && response.StatusCode < 400 {
		_ = response.Body.Close()
		if method != http.MethodGet {
			return nil, fmt.Errorf("%w: proxmox %s %s redirect %s", ErrOutcomeUncertain, method, path, response.Status)
		}
		return nil, fmt.Errorf("proxmox %s %s redirect %s", method, path, response.Status)
	}
	return response, nil
}

// MutateForTest exposes the redirect-refusal policy to tests.
func (p *ProxmoxHTTP) MutateForTest(ctx context.Context, method, path string, form url.Values) error {
	response, err := p.do(ctx, method, path, form)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		_, _ = io.ReadAll(io.LimitReader(response.Body, 4096))
		if method != http.MethodGet {
			return fmt.Errorf("%w: proxmox %s %s returned %s", ErrOutcomeUncertain, method, path, response.Status)
		}
		return fmt.Errorf("proxmox %s %s returned %s", method, path, response.Status)
	}
	// Bounded, single-document JSON framing: trailing garbage or oversized
	// replies are unproven and never settle an operation.
	payload, err := io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
	if err != nil {
		return fmt.Errorf("%w: read proxmox %s %s: %v", ErrOutcomeUncertain, method, path, err)
	}
	if len(payload) > 1<<20 {
		return fmt.Errorf("%w: proxmox %s %s response exceeds the size limit", ErrOutcomeUncertain, method, path)
	}
	var decoded any
	if err := json.Unmarshal(payload, &decoded); err != nil {
		return fmt.Errorf("%w: decode proxmox %s %s: %v", ErrOutcomeUncertain, method, path, err)
	}
	return nil
}
