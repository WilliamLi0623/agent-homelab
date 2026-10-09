package codexrouting

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type redirectRoundTripper func(*http.Request) (*http.Response, error)

func (f redirectRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestHTTPModeSinkRefusesRedirectsWithoutSecondRequest(t *testing.T) {
	state := RoutingState{Mode: ModeNormal, ObservedAt: time.Now(), Generation: 1}
	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		for _, location := range []string{
			"http://controller.example.invalid:80/landing",
			"https://controller.example.invalid:8443/landing",
		} {
			t.Run(http.StatusText(status)+" "+location, func(t *testing.T) {
				calls := 0
				client := &http.Client{Transport: redirectRoundTripper(func(r *http.Request) (*http.Response, error) {
					calls++
					if calls > 1 {
						return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
					}
					return &http.Response{
						StatusCode: status,
						Header:     http.Header{"Location": []string{location}},
						Body:       io.NopCloser(strings.NewReader("")),
						Request:    r,
					}, nil
				})}
				sink := HTTPModeSink{URL: "https://controller.example.invalid/internal/v1/routing-state", Token: strings.Repeat("x", 32), Client: client}
				if err := sink.Publish(context.Background(), state); err == nil {
					t.Fatal("redirect was accepted as a successful publication")
				}
				if calls != 1 {
					t.Fatalf("redirect was followed: transport requests=%d", calls)
				}
			})
		}
	}
}

func TestHTTPModeSinkDefaultClientDoesNotFollowRedirectWithAuthorization(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
	}))
	defer target.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/capture", http.StatusTemporaryRedirect)
	}))
	defer origin.Close()

	sink := NewHTTPModeSink(origin.URL, strings.Repeat("x", 32))
	if err := sink.Publish(context.Background(), RoutingState{Mode: ModeNormal, ObservedAt: time.Now(), Generation: 1}); err == nil {
		t.Fatal("redirect was accepted as a successful publication")
	}
	if targetHits.Load() != 0 {
		t.Fatalf("redirect target received %d requests", targetHits.Load())
	}
}

func TestHTTPModeSinkRedirectKeepsRoutingPublicationPending(t *testing.T) {
	var hits atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Redirect(w, r, "http://controller.example.invalid/landing", http.StatusFound)
	}))
	defer origin.Close()
	initial := RoutingState{Mode: ModeNormal, Generation: 7, ObservedAt: time.Date(2026, 9, 24, 1, 2, 3, 4, time.UTC)}
	store := &testStore{state: initial, ok: true}
	reader := &testReader{snaps: []QuotaSnapshot{{OrdinaryUsageAllowed: quotaAllowed(true)}}}
	coordinator := newCoordinatorForTest(t, reader, &HTTPModeSink{URL: origin.URL, Token: "test-token"}, store)
	if err := coordinator.PollOnce(context.Background()); err == nil {
		t.Fatal("PollOnce succeeded for a redirected publication")
	}
	if hits.Load() != 1 {
		t.Fatalf("origin requests=%d, want 1", hits.Load())
	}
	if store.state != initial || len(store.saves) != 0 {
		t.Fatalf("routing state advanced after a redirected publication: state=%+v saves=%+v", store.state, store.saves)
	}
}
