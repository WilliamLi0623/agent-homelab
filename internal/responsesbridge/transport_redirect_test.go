package responsesbridge

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

type redirectRoundTripper func(*http.Request) (*http.Response, error)

func (f redirectRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestHTTPUpstreamRefusesRedirectsWithoutForwardingAuthorization(t *testing.T) {
	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		for _, location := range []string{
			"http://provider.example.invalid:80/capture",
			"https://provider.example.invalid:8443/capture",
		} {
			t.Run(http.StatusText(status)+" "+location, func(t *testing.T) {
				calls := 0
				client := &http.Client{Transport: redirectRoundTripper(func(r *http.Request) (*http.Response, error) {
					calls++
					if calls > 1 {
						return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("{}")), Request: r}, nil
					}
					return &http.Response{
						StatusCode: status,
						Header:     http.Header{"Location": []string{location}},
						Body:       io.NopCloser(strings.NewReader("")),
						Request:    r,
					}, nil
				})}
				upstream := HTTPUpstream{URL: "https://provider.example.invalid", APIKey: "synthetic", Client: client}
				resp, err := upstream.Do(context.Background(), ChatRequest{})
				if resp != nil {
					resp.Body.Close()
					t.Fatalf("redirect produced a response with status %d", resp.StatusCode)
				}
				var upstreamErr *UpstreamError
				if !errors.As(err, &upstreamErr) || upstreamErr.Status != http.StatusBadGateway || upstreamErr.Class != "redirect_refused" {
					t.Fatalf("error = %v, want 502 redirect_refused UpstreamError", err)
				}
				if calls != 1 {
					t.Fatalf("redirect was followed: transport requests=%d", calls)
				}
			})
		}
	}
}

func TestHTTPUpstreamDefaultClientDoesNotFollowRedirect(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
	}))
	defer target.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/capture", http.StatusTemporaryRedirect)
	}))
	defer origin.Close()

	resp, err := HTTPUpstream{URL: origin.URL, APIKey: "synthetic"}.Do(context.Background(), ChatRequest{})
	if resp != nil {
		resp.Body.Close()
		t.Fatalf("redirect produced a response with status %d", resp.StatusCode)
	}
	if err == nil {
		t.Fatal("redirect was accepted")
	}
	if targetHits.Load() != 0 {
		t.Fatalf("redirect target received %d requests", targetHits.Load())
	}
}
