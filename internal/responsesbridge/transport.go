package responsesbridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type Upstream interface {
	Do(ctx context.Context, request ChatRequest) (*http.Response, error)
}

type HTTPUpstream struct {
	AllowLoopbackHTTP bool
	URL               string
	APIKey            string
	UserAgent         string
	Client            *http.Client
	Timeout           time.Duration
}

// ValidateUpstreamURL permits plaintext only when explicitly enabled for a
// literal loopback development server. No DNS name qualifies for that exception.
func ValidateUpstreamURL(rawURL string, allowLoopbackHTTP bool) error {
	u, err := url.Parse(rawURL)
	if err != nil || u.Hostname() == "" || u.Opaque != "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(rawURL, "#") || strings.TrimSpace(rawURL) != rawURL {
		return fmt.Errorf("invalid upstream URL configuration")
	}
	if strings.HasSuffix(u.Host, ":") {
		return fmt.Errorf("invalid upstream URL port")
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return fmt.Errorf("invalid upstream URL port")
		}
	}
	if u.Scheme == "https" {
		return nil
	}
	if u.Scheme == "http" && allowLoopbackHTTP {
		if ip := net.ParseIP(u.Hostname()); ip != nil && ip.IsLoopback() {
			return nil
		}
	}
	return fmt.Errorf("upstream requires HTTPS or explicitly enabled literal loopback HTTP")
}

func (u HTTPUpstream) Do(ctx context.Context, request ChatRequest) (*http.Response, error) {
	if err := ValidateUpstreamURL(u.URL, u.AllowLoopbackHTTP); err != nil {
		return nil, &UpstreamError{Status: http.StatusBadGateway, Class: "configuration"}
	}
	body, err := json.Marshal(request)
	if err != nil {
		return nil, &UpstreamError{Status: http.StatusBadGateway, Class: "invalid_request"}
	}
	// Never alter a caller-owned client or rely on its redirect callback.
	client := http.Client{}
	if u.Client != nil {
		client = *u.Client
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	requestCtx := ctx
	var cancel context.CancelFunc
	if u.Timeout > 0 {
		requestCtx, cancel = context.WithTimeout(ctx, u.Timeout)
	}
	url := strings.TrimRight(u.URL, "/")
	if !strings.HasSuffix(url, "/chat/completions") {
		url += "/chat/completions"
	}
	req, err := http.NewRequestWithContext(requestCtx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		if cancel != nil {
			cancel()
		}
		return nil, &UpstreamError{Status: http.StatusBadGateway, Class: "configuration"}
	}
	// A POST is never replayed by this bridge, including after an uncertain result.
	req.GetBody = nil
	req.Header.Set("Content-Type", "application/json")
	if u.UserAgent != "" {
		req.Header.Set("User-Agent", u.UserAgent)
	}
	if u.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+u.APIKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		ctxErr := requestCtx.Err()
		if cancel != nil {
			cancel()
		}
		if errors.Is(ctxErr, context.Canceled) || errors.Is(err, context.Canceled) {
			return nil, &UpstreamError{Status: 499, Class: "client_cancelled"}
		}
		if errors.Is(ctxErr, context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
			return nil, &UpstreamError{Status: http.StatusGatewayTimeout, Class: "timeout"}
		}
		return nil, &UpstreamError{Status: http.StatusBadGateway, Class: "network"}
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		_ = resp.Body.Close()
		if cancel != nil {
			cancel()
		}
		return nil, &UpstreamError{Status: http.StatusBadGateway, Class: "redirect_refused"}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		if cancel != nil {
			cancel()
		}
		class := "provider_failure"
		switch resp.StatusCode {
		case 400:
			class = "invalid_request"
		case 401, 403:
			class = "authentication"
		case 429:
			class = "rate_limit"
		}
		return nil, &UpstreamError{Status: resp.StatusCode, Class: class}
	}
	if cancel != nil {
		resp.Body = &cancelOnCloseReadCloser{ReadCloser: resp.Body, cancel: cancel}
	}
	return resp, nil
}

type cancelOnCloseReadCloser struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelOnCloseReadCloser) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}
