package responsesbridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

const testClientSecret = "synthetic-local-client-secret"
const testAllowedHost = "127.0.0.1:17842"

func newTestBridge(t *testing.T, config BridgeConfig) *Bridge {
	t.Helper()
	if config.AllowedHost == "" {
		config.AllowedHost = testAllowedHost
	}
	config.ClientSecret = testClientSecret
	config.AllowLoopbackHTTP = true
	b, err := NewBridge(config)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func boundaryBridge(t *testing.T, client *http.Client) *Bridge {
	return newTestBridge(t, BridgeConfig{UpstreamURL: "https://example.invalid/v1", Client: client, MaxActiveStreams: 1})
}

func authorizedRequest(method, path string, body io.Reader) *http.Request {
	r := httptest.NewRequest(method, path, body)
	r.Host = testAllowedHost
	r.Header.Set("Authorization", "Bearer "+testClientSecret)
	r.Header.Set("Content-Type", "application/json")
	return r
}

type readProbe struct{ reads int }

func (p *readProbe) Read([]byte) (int, error) {
	p.reads++
	return 0, errors.New("synthetic-body-detail")
}

func TestBridgeBoundaryRejectsBeforeReadingOrAdmission(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*http.Request)
		status int
	}{
		{"foreign origin", func(r *http.Request) { r.Header.Set("Origin", "https://example.invalid") }, 403},
		{"same origin browser", func(r *http.Request) { r.Header.Set("Origin", "http://"+testAllowedHost) }, 403},
		{"null origin", func(r *http.Request) { r.Header.Set("Origin", "null") }, 403},
		{"empty origin", func(r *http.Request) { r.Header["Origin"] = []string{""} }, 403},
		{"rebound host", func(r *http.Request) { r.Host = "example.invalid:17842" }, 403},
		{"other loopback host", func(r *http.Request) { r.Host = "127.0.0.2:17842" }, 403},
		{"wrong port", func(r *http.Request) { r.Host = "127.0.0.1:17843" }, 403},
		{"missing host", func(r *http.Request) { r.Host = "" }, 403},
		{"missing origin and auth", func(r *http.Request) { r.Header.Del("Authorization") }, 401},
		{"invalid secret", func(r *http.Request) { r.Header.Set("Authorization", "Bearer synthetic-wrong-secret") }, 401},
		{"duplicate auth", func(r *http.Request) { r.Header.Add("Authorization", "Bearer "+testClientSecret) }, 401},
		{"query secret", func(r *http.Request) { r.Header.Del("Authorization"); r.URL.RawQuery = "secret=" + testClientSecret }, 401},
		{"simple text post", func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, 415},
		{"missing media type", func(r *http.Request) { r.Header.Del("Content-Type") }, 415},
		{"duplicate media type", func(r *http.Request) { r.Header.Add("Content-Type", "text/plain") }, 415},
		{"malformed media type", func(r *http.Request) { r.Header.Set("Content-Type", "application/json; charset") }, 415},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			bridge := boundaryBridge(t, &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				calls++
				return nil, errors.New("unexpected upstream call")
			})})
			bridge.semaphore <- struct{}{} // Rejections cannot wait for a stream slot.
			probe := &readProbe{}
			r := authorizedRequest(http.MethodPost, "/v1/responses", probe)
			tc.change(r)
			ctx, cancel := context.WithCancel(r.Context())
			cancel() // Bound a broken admission path without a timing assertion.
			w := httptest.NewRecorder()
			bridge.ServeHTTP(w, r.WithContext(ctx))
			if w.Code != tc.status || probe.reads != 0 || calls != 0 || len(bridge.semaphore) != 1 {
				t.Fatalf("status=%d want=%d reads=%d upstream_calls=%d slots=%d", w.Code, tc.status, probe.reads, calls, len(bridge.semaphore))
			}
			if w.Header().Get("Access-Control-Allow-Origin") != "" || strings.Contains(w.Body.String(), testClientSecret) {
				t.Fatal("rejection exposed a secret or enabled CORS")
			}
		})
	}
}

func TestBridgeBoundaryAcceptsAuthenticatedCLIJSON(t *testing.T) {
	for _, mediaType := range []string{"application/json", "application/json; charset=utf-8"} {
		calls := 0
		bridge := boundaryBridge(t, &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			if strings.Contains(r.Header.Get("Authorization"), testClientSecret) {
				t.Error("local client secret forwarded upstream")
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"choices":[{"message":{"content":"ok"}}]}`)), Header: make(http.Header)}, nil
		})})
		r := authorizedRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":"hello"}`))
		r.Header.Set("Content-Type", mediaType)
		w := httptest.NewRecorder()
		bridge.ServeHTTP(w, r)
		if w.Code != 200 || calls != 1 || !strings.Contains(w.Body.String(), `"status":"completed"`) {
			t.Fatalf("status=%d calls=%d", w.Code, calls)
		}
	}
}

func TestBridgeBoundaryErrorsAreBoundedAndSanitized(t *testing.T) {
	secret := strings.Repeat("synthetic-private-detail", 400)
	for _, body := range []string{`{"input":"hello","` + secret + `":true}`, `{"model":"` + secret + `","input":"hello"}`} {
		bridge := boundaryBridge(t, nil)
		w := httptest.NewRecorder()
		bridge.ServeHTTP(w, authorizedRequest(http.MethodPost, "/v1/responses", strings.NewReader(body)))
		if w.Code != 400 || len(w.Body.Bytes()) > 512 || strings.Contains(w.Body.String(), "synthetic-private-detail") {
			t.Fatalf("status=%d response_bytes=%d; error was not bounded and sanitized", w.Code, w.Body.Len())
		}
	}
}

func TestBridgeBoundaryRejectsUnconfiguredAuthentication(t *testing.T) {
	for _, change := range []func(*BridgeConfig){
		func(c *BridgeConfig) { c.ClientSecret = "" },
		func(c *BridgeConfig) { c.ClientSecret = c.APIKey },
		func(c *BridgeConfig) { c.AllowedHost = "" },
		func(c *BridgeConfig) { c.AllowedHost = "example.invalid:17842" },
	} {
		config := BridgeConfig{AllowedHost: testAllowedHost, ClientSecret: testClientSecret, APIKey: "synthetic-provider-secret", UpstreamURL: "https://example.invalid/v1"}
		change(&config)
		if b, err := NewBridge(config); err == nil || b != nil {
			t.Fatal("invalid boundary configuration accepted")
		}
	}
}

func TestBridgeBoundaryCancellationWhileWaitingForAdmission(t *testing.T) {
	calls := 0
	b := boundaryBridge(t, &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return nil, errors.New("unexpected upstream call")
	})})
	b.semaphore <- struct{}{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	w := httptest.NewRecorder()
	b.ServeHTTP(w, authorizedRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":"hello"}`)).WithContext(ctx))
	if w.Code != http.StatusRequestTimeout || calls != 0 || len(b.semaphore) != 1 {
		t.Fatalf("status=%d calls=%d slots=%d", w.Code, calls, len(b.semaphore))
	}
}

func TestBridgeBoundaryCancellationClosesActiveStream(t *testing.T) {
	reader, writer := io.Pipe()
	defer writer.Close()
	started := make(chan context.Context, 1)
	b := boundaryBridge(t, &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		started <- r.Context()
		return &http.Response{StatusCode: 200, Body: reader, Header: make(http.Header)}, nil
	})})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		b.ServeHTTP(w, authorizedRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":"hello","stream":true}`)).WithContext(ctx))
	}()
	var upstreamCtx context.Context
	select {
	case upstreamCtx = <-started:
	case <-time.After(time.Second):
		t.Fatal("upstream did not start")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("bridge did not honor cancellation")
	}
	if upstreamCtx.Err() != context.Canceled || len(b.semaphore) != 0 || strings.Contains(w.Body.String(), "response.completed") {
		t.Fatal("cancellation did not propagate, leaked admission or emitted completion")
	}
	if _, err := writer.Write([]byte("ignored")); err != io.ErrClosedPipe {
		t.Fatalf("upstream body was not closed: %v", err)
	}
}

type privateErrorReader struct{}

func (privateErrorReader) Read([]byte) (int, error) {
	return 0, errors.New("synthetic-private-stream-detail")
}

func TestBridgeBoundarySanitizesUpstreamFailuresAndLogs(t *testing.T) {
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(previous)
	for _, stream := range []bool{false, true} {
		b := boundaryBridge(t, &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(privateErrorReader{}), Header: make(http.Header)}, nil
		})})
		w := httptest.NewRecorder()
		b.ServeHTTP(w, authorizedRequest(http.MethodPost, "/v1/responses", strings.NewReader(fmt.Sprintf(`{"input":"hello","stream":%t}`, stream))))
		if strings.Contains(w.Body.String()+logs.String(), "synthetic-private") || w.Body.Len() > 2048 || strings.Contains(w.Body.String(), "response.completed") {
			t.Fatal("upstream failure leaked details, exceeded bound or emitted completion")
		}
		if stream && !strings.Contains(w.Body.String(), "event: error") {
			t.Fatal("stream failure missing error event")
		}
		if !stream && w.Code != 502 {
			t.Fatalf("nonstream failure status=%d", w.Code)
		}
	}
}

func TestBridgeCredentialsNeverReachLogsOrResponses(t *testing.T) {
	for _, fixture := range []struct{ name, local, provider string }{
		// Punctuation absent from normal output detects every literal nonempty
		// substring, including single characters and fragments split across records.
		{"punctuation", "~~~+++~~~+++", "^^^|||^^^|||"},
		// Mixed case, padding and distinct standard/URL-safe base64 alphabets make
		// the encoded checks meaningful; long forms avoid matching ordinary output.
		{"mixed_case", "~~~+++SyNtHeTiC-LoCaL7", "^^^|||???SyNtHeTiC-PrOvIdEr9"},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			testBridgeCredentialsNeverReachLogsOrResponses(t, fixture.local, fixture.provider)
		})
	}
}

func credentialOutputForms(secret string) map[string]string {
	forms := map[string]string{
		"literal":        secret,
		"lowercase":      strings.ToLower(secret),
		"uppercase":      strings.ToUpper(secret),
		"base64":         base64.StdEncoding.EncodeToString([]byte(secret)),
		"base64_raw":     base64.RawStdEncoding.EncodeToString([]byte(secret)),
		"base64_url":     base64.URLEncoding.EncodeToString([]byte(secret)),
		"base64_url_raw": base64.RawURLEncoding.EncodeToString([]byte(secret)),
		"hex_lower":      hex.EncodeToString([]byte(secret)),
		"hex_upper":      strings.ToUpper(hex.EncodeToString([]byte(secret))),
	}
	for name, escaped := range map[string]string{"url_query": url.QueryEscape(secret), "url_path": url.PathEscape(secret)} {
		forms[name+"_upper_hex"] = escaped
		// Lower only the percent-escape digits, preserving mixed-case literal text.
		lower := []byte(escaped)
		for i := 0; i+2 < len(lower); i++ {
			if lower[i] == '%' {
				copy(lower[i+1:i+3], strings.ToLower(string(lower[i+1:i+3])))
				i += 2
			}
		}
		forms[name+"_lower_hex"] = string(lower)
	}
	return forms
}

func testBridgeCredentialsNeverReachLogsOrResponses(t *testing.T, localSecret, providerSecret string) {
	t.Helper()
	const wrongSecret = "@@@!!!@@@!!!"
	privateDetail := localSecret + " " + providerSecret
	forms := make(map[string]map[string]string)
	for name, secret := range map[string]string{"local": localSecret, "provider": providerSecret, "wrong": wrongSecret} {
		forms[name] = credentialOutputForms(secret)
		// Encoding the whole header shifts base64 groups relative to the token.
		forms[name+" authorization"] = credentialOutputForms("Bearer " + secret)
	}
	assertNoCredentials := func(t *testing.T, surface, output string) {
		t.Helper()
		for name, fragments := range map[string]string{"local": "~+", "provider": "^|?", "wrong": "@!"} {
			if strings.ContainsAny(output, fragments) {
				t.Errorf("%s contains a %s credential fragment", surface, name)
			}
		}
		for name, representations := range forms {
			for encoding, value := range representations {
				if strings.Contains(output, value) {
					t.Errorf("%s contains a %s credential in %s form", surface, name, encoding)
				}
			}
		}
	}

	// Keep these subtests serial: log.SetOutput changes the process-wide logger.
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			type testCase struct {
				name           string
				change         func(*http.Request)
				upstreamStatus int
				upstreamBody   string
				transportError error
				readError      bool
				wantStatus     int
				wantClass      string
				wantCalls      int
			}
			cases := []testCase{
				{name: "success", wantStatus: 200, wantCalls: 1},
				{name: "unauthenticated", change: func(r *http.Request) { r.Header.Del("Authorization") }, wantStatus: 401, wantClass: "unauthorized"},
				{name: "wrong credential", change: func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+wrongSecret) }, wantStatus: 401, wantClass: "unauthorized"},
				{name: "provider credential as caller", change: func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+providerSecret) }, wantStatus: 401, wantClass: "unauthorized"},
				{name: "malformed scheme", change: func(r *http.Request) { r.Header.Set("Authorization", "Basic "+localSecret) }, wantStatus: 401, wantClass: "unauthorized"},
				{name: "malformed separator", change: func(r *http.Request) { r.Header.Set("Authorization", "Bearer\t"+localSecret) }, wantStatus: 401, wantClass: "unauthorized"},
				{name: "duplicate authorization", change: func(r *http.Request) { r.Header.Add("Authorization", "Bearer "+providerSecret) }, wantStatus: 401, wantClass: "unauthorized"},
				{name: "foreign origin", change: func(r *http.Request) { r.Header.Set("Origin", "https://other.example.invalid") }, wantStatus: 403, wantClass: "forbidden_origin"},
				{name: "unexpected host", change: func(r *http.Request) { r.Host = "other.example.invalid" }, wantStatus: 403, wantClass: "forbidden_host"},
				{name: "wrong media type", change: func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, wantStatus: 415, wantClass: "unsupported_media_type"},
				{name: "invalid request", change: func(r *http.Request) {
					r.Body = io.NopCloser(strings.NewReader(fmt.Sprintf(`{"input":"hello",%q:true}`, privateDetail)))
				}, wantStatus: 400, wantClass: "invalid_request"},
				{name: "transport error", transportError: errors.New(privateDetail), wantStatus: 502, wantClass: "upstream_network", wantCalls: 1},
				{name: "transport timeout", transportError: fmt.Errorf("%s: %w", privateDetail, context.DeadlineExceeded), wantStatus: 504, wantClass: "upstream_timeout", wantCalls: 1},
				{name: "transport cancellation", transportError: fmt.Errorf("%s: %w", privateDetail, context.Canceled), wantStatus: 499, wantClass: "upstream_client_cancelled", wantCalls: 1},
			}
			for _, status := range []int{301, 302, 303, 307, 308} {
				cases = append(cases, testCase{name: fmt.Sprintf("redirect %d", status), upstreamStatus: status, upstreamBody: privateDetail, wantStatus: 502, wantClass: "upstream_redirect_refused", wantCalls: 1})
			}
			for _, failure := range []struct {
				status int
				class  string
			}{{400, "invalid_request"}, {401, "authentication"}, {403, "authentication"}, {429, "rate_limit"}, {500, "provider_failure"}, {502, "provider_failure"}, {503, "provider_failure"}, {504, "provider_failure"}} {
				cases = append(cases, testCase{name: fmt.Sprintf("provider %d", failure.status), upstreamStatus: failure.status, upstreamBody: privateDetail, wantStatus: failure.status, wantClass: "upstream_" + failure.class, wantCalls: 1})
			}
			if stream {
				cases = append(cases,
					testCase{name: "body read error", readError: true, wantStatus: 200, wantClass: "stream_interrupted", wantCalls: 1},
					testCase{name: "malformed body", upstreamBody: "data: " + privateDetail + "\n\n", wantStatus: 200, wantClass: "malformed_sse", wantCalls: 1})
			} else {
				cases = append(cases,
					testCase{name: "body read error", readError: true, wantStatus: 502, wantClass: "upstream_read", wantCalls: 1},
					testCase{name: "malformed body", upstreamBody: privateDetail, wantStatus: 502, wantClass: "malformed_upstream", wantCalls: 1})
			}
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					var logs bytes.Buffer
					previous := log.Writer()
					log.SetOutput(&logs)
					t.Cleanup(func() { log.SetOutput(previous) })
					// Prove the standard logger reaches this buffer before each case.
					// Remove the canary so it cannot satisfy the application-log check.
					const canary = "bridge credential capture benign canary"
					log.Print(canary)
					if !strings.Contains(logs.String(), canary) {
						t.Fatal("process log capture did not receive the benign canary")
					}
					logs.Reset()
					assertLogWriter := func() {
						t.Helper()
						if log.Writer() != &logs {
							t.Error("process log writer was replaced during the case")
						}
					}
					calls, redirects := 0, 0
					client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { redirects++; return nil }}
					client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
						assertLogWriter()
						calls++
						if r.Header.Get("Authorization") != "Bearer "+providerSecret {
							t.Error("upstream did not receive only the configured provider credential")
						}
						if calls > 1 {
							t.Error("upstream request was retried or redirected")
							return nil, errors.New("unexpected additional request")
						}
						if tc.transportError != nil {
							return nil, tc.transportError
						}
						status := tc.upstreamStatus
						if status == 0 {
							status = http.StatusOK
						}
						body := tc.upstreamBody
						if body == "" {
							body = `{"choices":[{"message":{"content":"ok"}}]}`
							if stream {
								body = "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n"
							}
						}
						reader := io.Reader(strings.NewReader(body))
						if tc.readError {
							reader = iotest.ErrReader(errors.New(privateDetail))
						}
						headers := http.Header{"X-Provider-Diagnostic": []string{privateDetail}}
						if status >= 300 && status < 400 {
							headers.Set("Location", "/redirected?detail="+url.QueryEscape(privateDetail))
						}
						return &http.Response{StatusCode: status, Header: headers, Body: io.NopCloser(reader)}, nil
					})
					b, err := NewBridge(BridgeConfig{AllowedHost: testAllowedHost, ClientSecret: localSecret, APIKey: providerSecret, UpstreamURL: "https://example.invalid/v1", Client: client})
					if err != nil {
						t.Fatal("synthetic bridge configuration was rejected")
					}
					r := authorizedRequest(http.MethodPost, "/v1/responses", strings.NewReader(fmt.Sprintf(`{"input":"hello","stream":%t}`, stream)))
					r.Header.Set("Authorization", "Bearer "+localSecret)
					if tc.change != nil {
						tc.change(r)
					}
					w := httptest.NewRecorder()
					assertLogWriter()
					b.ServeHTTP(w, r)
					assertLogWriter()
					// Upstream failures log in either mode; accepted streaming responses
					// also log completion or parser/read failure. Early rejections and
					// successful HTTP nonstream responses legitimately produce no log.
					wantLog := tc.wantCalls > 0 && (stream || tc.transportError != nil || tc.upstreamStatus >= 300)
					if wantLog && logs.Len() == 0 {
						t.Error("expected application log record was not captured")
					}
					response := w.Result()
					defer response.Body.Close()
					body, err := io.ReadAll(response.Body)
					if err != nil {
						t.Fatal("could not read recorded response")
					}
					assertNoCredentials(t, "process log", logs.String())
					assertNoCredentials(t, "response body", string(body))
					// Include committed headers, trailers and any late header mutations.
					for _, headers := range []http.Header{response.Header, response.Trailer, w.Header()} {
						for name, values := range headers {
							assertNoCredentials(t, "response header name", name)
							for _, value := range values {
								assertNoCredentials(t, "response header value", value)
							}
						}
					}
					if response.StatusCode != tc.wantStatus || calls != tc.wantCalls || redirects != 0 {
						t.Errorf("status=%d want=%d calls=%d want=%d redirects=%d", response.StatusCode, tc.wantStatus, calls, tc.wantCalls, redirects)
					}
					if tc.wantClass != "" && !strings.Contains(string(body), `"type":"`+tc.wantClass+`"`) {
						t.Error("response missing expected error class")
					}
					if completed := strings.Contains(string(body), `"status":"completed"`); completed != (tc.wantClass == "") {
						t.Error("response completion did not match the exercised path")
					}
				})
			}
		})
	}
}

func TestBridgeBoundaryAuthenticatedInMemoryStreamCompletes(t *testing.T) {
	b := boundaryBridge(t, &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")), Header: make(http.Header)}, nil
	})})
	w := httptest.NewRecorder()
	b.ServeHTTP(w, authorizedRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":"hello","stream":true}`)))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "response.completed") || len(b.semaphore) != 0 {
		t.Fatalf("stream status=%d; completion or stream release missing", w.Code)
	}
}

func parseBridgeEvents(t *testing.T, body string) []map[string]any {
	t.Helper()
	var events []map[string]any
	for _, block := range strings.Split(body, "\n\n") {
		for _, line := range strings.Split(block, "\n") {
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			var event map[string]any
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &event); err != nil {
				t.Fatal(err)
			}
			events = append(events, event)
		}
	}
	return events
}

func TestBridgeTextStreamEmitsCompletedOnlyAfterUpstreamDone(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			t.Fatalf("upstream path = %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"BRIDGE_OK\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()

	bridge := newTestBridge(t, BridgeConfig{UpstreamURL: upstream.URL, Model: "glm-5.3-flash"})
	req := authorizedRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"glm-5.3-flash","stream":true,"input":"Reply with exactly BRIDGE_OK"}`))
	res := httptest.NewRecorder()
	bridge.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", res.Code, res.Body.String())
	}
	body := res.Body.String()
	if !strings.Contains(body, "response.output_text.delta") || !strings.Contains(body, "response.completed") {
		t.Fatalf("missing Responses lifecycle: %s", body)
	}
	if strings.Count(body, `"type":"response.output_text.delta"`) != 1 {
		t.Fatalf("text delta count = %d", strings.Count(body, `"type":"response.output_text.delta"`))
	}
}

func TestBridgeSendsProgressHeartbeatDuringLongUpstreamThink(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer upstream.Close()

	bridgeServer := httptest.NewUnstartedServer(nil)
	bridgeServer.Config.Handler = newTestBridge(t, BridgeConfig{UpstreamURL: upstream.URL, Model: DefaultModel, AllowedHost: bridgeServer.Listener.Addr().String()})
	bridgeServer.Start()
	defer bridgeServer.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, bridgeServer.URL+"/v1/responses", strings.NewReader(`{"model":"glm-5.3-flash","stream":true,"input":"think"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+testClientSecret)
	req.Header.Set("Content-Type", "application/json")
	resp, err := bridgeServer.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	frames := make(chan string, 1)
	go func() {
		reader := bufio.NewReader(resp.Body)
		var frame strings.Builder
		count := 0
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			frame.WriteString(line)
			if line == "\n" {
				count++
				if count == 3 {
					frames <- frame.String()
					return
				}
				frame.Reset()
			}
		}
	}()
	select {
	case frame := <-frames:
		if !strings.Contains(frame, "event: response.in_progress") {
			t.Fatalf("third event was not an in-progress heartbeat: %q", frame)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("bridge did not send a progress event while upstream was idle")
	}
}

func TestBridgeTextStreamEmitsCompleteResponsesMessageLifecycle(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()

	bridge := newTestBridge(t, BridgeConfig{UpstreamURL: upstream.URL, Model: DefaultModel})
	res := httptest.NewRecorder()
	bridge.ServeHTTP(res, authorizedRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"glm-5.3-flash","stream":true,"input":"hello"}`)))

	var lifecycle []string
	for _, event := range parseBridgeEvents(t, res.Body.String()) {
		lifecycle = append(lifecycle, event["type"].(string))
	}
	want := []string{
		"response.created",
		"response.in_progress",
		"response.output_item.added",
		"response.content_part.added",
		"response.output_text.delta",
		"response.output_text.done",
		"response.content_part.done",
		"response.output_item.done",
		"response.completed",
	}
	if strings.Join(lifecycle, ",") != strings.Join(want, ",") {
		t.Fatalf("lifecycle = %v, want %v", lifecycle, want)
	}
}

func TestBridgeResponsesEventsUseOfficialEnvelopesAndUsageFields(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2,\"total_tokens\":5},\"choices\":[]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()
	bridge := newTestBridge(t, BridgeConfig{UpstreamURL: upstream.URL, Model: DefaultModel})
	res := httptest.NewRecorder()
	bridge.ServeHTTP(res, authorizedRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"glm-5.3-flash","stream":true,"input":"hello"}`)))
	events := parseBridgeEvents(t, res.Body.String())
	created, completed := events[0], events[len(events)-1]
	if created["type"] != "response.created" || created["response"] == nil {
		t.Fatalf("created envelope = %#v", created)
	}
	response, ok := completed["response"].(map[string]any)
	if !ok || completed["type"] != "response.completed" {
		t.Fatalf("completed envelope = %#v", completed)
	}
	if response["object"] != "response" {
		t.Fatalf("response object = %#v", response)
	}
	usage := response["usage"].(map[string]any)
	if usage["input_tokens"] != float64(3) || usage["output_tokens"] != float64(2) || usage["total_tokens"] != float64(5) {
		t.Fatalf("usage = %#v", usage)
	}
	if _, ok := response["output"].([]any); !ok {
		t.Fatalf("complete output missing: %#v", response)
	}
}

func TestBridgeMixedTextAndToolsUseDistinctOutputIndexes(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"text\",\"tool_calls\":[{\"index\":0,\"id\":\"call_a\",\"function\":{\"name\":\"a\",\"arguments\":\"{}\"}}]}}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()
	bridge := newTestBridge(t, BridgeConfig{UpstreamURL: upstream.URL, Model: DefaultModel})
	res := httptest.NewRecorder()
	bridge.ServeHTTP(res, authorizedRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"glm-5.3-flash","stream":true,"input":"hello","tools":[{"type":"function","name":"a","parameters":{"type":"object"}}]}`)))
	var indexes []float64
	var textIndex, argsIndex any
	for _, event := range parseBridgeEvents(t, res.Body.String()) {
		if event["type"] == "response.output_item.added" || event["type"] == "response.output_item.done" {
			if value, ok := event["output_index"].(float64); ok {
				indexes = append(indexes, value)
			}
		}
		if event["type"] == "response.output_text.delta" {
			textIndex = event["output_index"]
		}
		if event["type"] == "response.function_call_arguments.done" {
			argsIndex = event["output_index"]
		}
	}
	if len(indexes) != 4 || indexes[0] != 0 || indexes[1] != 0 || indexes[2] != 1 || indexes[3] != 1 {
		t.Fatalf("output indexes = %#v", indexes)
	}
	if textIndex != float64(0) || argsIndex != float64(1) {
		t.Fatalf("text/tool indexes = %v/%v", textIndex, argsIndex)
	}
}

func TestBridgeFlattensNamespaceToolAndRestoresCodexNamespaceCall(t *testing.T) {
	namespaceTool := ResponseTool{Type: "namespace", Name: "agents", Description: "Agent tools", NamespaceTools: []ResponseTool{{Type: "function", Name: "wait_agent", Description: "Wait", InputSchema: json.RawMessage(`{"type":"object"}`)}}}
	converted, _, err := convertTools([]ResponseTool{namespaceTool})
	if err != nil {
		t.Fatal(err)
	}
	chatName := converted[0].Function.Name
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var chat ChatRequest
		if err := json.NewDecoder(r.Body).Decode(&chat); err != nil {
			t.Errorf("decode Chat request: %v", err)
		}
		if len(chat.Tools) != 1 || chat.Tools[0].Function.Name != chatName {
			t.Errorf("upstream namespace was not flattened deterministically: %#v", chat.Tools)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_ns_1\",\"type\":\"function\",\"function\":{\"name\":%q,\"arguments\":\"{}\"}}]}}]}\n\n", chatName)
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()
	bridge := newTestBridge(t, BridgeConfig{UpstreamURL: upstream.URL, Model: DefaultModel})
	body, _ := json.Marshal(map[string]any{"model": DefaultModel, "stream": true, "input": "run agent tool", "tools": []ResponseTool{namespaceTool}})
	res := httptest.NewRecorder()
	bridge.ServeHTTP(res, authorizedRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body)))
	if !strings.Contains(res.Body.String(), `"type":"response.completed"`) || !strings.Contains(res.Body.String(), `"name":"wait_agent"`) || !strings.Contains(res.Body.String(), `"namespace":"agents"`) {
		t.Fatalf("namespace call was not restored in Responses output: %s", res.Body.String())
	}
}

func TestBridgeUpstreamFailureDoesNotEmitCompleted(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"message":"provider unavailable"}}`, http.StatusServiceUnavailable)
	}))
	defer upstream.Close()

	bridge := newTestBridge(t, BridgeConfig{UpstreamURL: upstream.URL, Model: "glm-5.3-flash"})
	req := authorizedRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"glm-5.3-flash","stream":true,"input":"hello"}`))
	res := httptest.NewRecorder()
	bridge.ServeHTTP(res, req)
	if res.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, body = %s", res.Code, res.Body.String())
	}
	if strings.Contains(res.Body.String(), "response.completed") {
		t.Fatal("failed request emitted response.completed")
	}
}

func TestBridgeInterruptedStreamDoesNotEmitCompleted(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n")
	}))
	defer upstream.Close()

	bridge := newTestBridge(t, BridgeConfig{UpstreamURL: upstream.URL, Model: "glm-5.3-flash"})
	req := authorizedRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"glm-5.3-flash","stream":true,"input":"hello"}`))
	res := httptest.NewRecorder()
	bridge.ServeHTTP(res, req)
	if strings.Contains(res.Body.String(), "response.completed") {
		t.Fatal("interrupted stream emitted response.completed")
	}
	if !strings.Contains(res.Body.String(), "partial") {
		t.Fatalf("partial delta was not forwarded: %s", res.Body.String())
	}
	if !strings.Contains(res.Body.String(), "event: error") || !strings.Contains(res.Body.String(), "request_id") {
		t.Fatalf("missing safe stream error: %s", res.Body.String())
	}
}

func TestBridgeMalformedStreamEmitsStructuredError(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {not-json}\n\n")
	}))
	defer upstream.Close()
	bridge := newTestBridge(t, BridgeConfig{UpstreamURL: upstream.URL, Model: DefaultModel})
	res := httptest.NewRecorder()
	bridge.ServeHTTP(res, authorizedRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"glm-5.3-flash","stream":true,"input":"hello"}`)))
	if strings.Contains(res.Body.String(), "response.completed") || !strings.Contains(res.Body.String(), "malformed_sse") {
		t.Fatalf("malformed stream body = %s", res.Body.String())
	}
}

func TestBridgeEmptyDoneFixtureEmitsErrorWithoutCompleted(t *testing.T) {
	fixture := string(loadFixture(t, "stream_empty_done.sse"))
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, fixture)
	}))
	defer upstream.Close()

	bridge := newTestBridge(t, BridgeConfig{UpstreamURL: upstream.URL, Model: DefaultModel})
	res := httptest.NewRecorder()
	bridge.ServeHTTP(res, authorizedRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"glm-5.3-flash","stream":true,"input":"hello"}`)))
	body := res.Body.String()
	if strings.Contains(body, "response.completed") {
		t.Fatal("empty upstream stream emitted response.completed")
	}
	if !strings.Contains(body, "event: error") || !strings.Contains(body, `"type":"malformed_upstream"`) {
		t.Fatalf("missing sanitized empty-upstream error: %s", body)
	}
}

func TestBridgeStreamToolValidationPreventsCompleted(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c\",\"function\":{\"name\":\"x\",\"arguments\":\"not-json\"}}]}}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()
	bridge := newTestBridge(t, BridgeConfig{UpstreamURL: upstream.URL, Model: DefaultModel})
	res := httptest.NewRecorder()
	bridge.ServeHTTP(res, authorizedRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"glm-5.3-flash","stream":true,"input":"hello","tools":[{"type":"function","name":"x","parameters":{"type":"object"}}]}`)))
	if strings.Contains(res.Body.String(), "response.completed") || !strings.Contains(res.Body.String(), "invalid_tool_call") {
		t.Fatalf("invalid tool stream body = %s", res.Body.String())
	}
}

func TestBridgeRejectsEmptySuccessfulChatResponse(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, `{}`) }))
	defer upstream.Close()
	bridge := newTestBridge(t, BridgeConfig{UpstreamURL: upstream.URL, Model: DefaultModel})
	res := httptest.NewRecorder()
	bridge.ServeHTTP(res, authorizedRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"glm-5.3-flash","input":"hello"}`)))
	if res.Code != http.StatusBadGateway || !strings.Contains(res.Body.String(), "malformed_upstream") {
		t.Fatalf("status/body = %d %s", res.Code, res.Body.String())
	}
}

func TestBridgeRejectsMultipleNonStreamChoices(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"one"}},{"message":{"content":"two"}}]}`)
	}))
	defer upstream.Close()
	bridge := newTestBridge(t, BridgeConfig{UpstreamURL: upstream.URL, Model: DefaultModel})
	res := httptest.NewRecorder()
	bridge.ServeHTTP(res, authorizedRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"glm-5.3-flash","input":"hello"}`)))
	if res.Code != http.StatusBadGateway || !strings.Contains(res.Body.String(), "malformed_upstream") {
		t.Fatalf("status/body = %d %s", res.Code, res.Body.String())
	}
}

func TestBridgeRejectsMalformedNonStreamToolCalls(t *testing.T) {
	for name, message := range map[string]string{
		"missing call id":       `{"tool_calls":[{"id":"","type":"function","function":{"name":"x","arguments":"{}"}}]}`,
		"duplicate call id":     `{"tool_calls":[{"id":"same","type":"function","function":{"name":"x","arguments":"{}"}},{"id":"same","type":"function","function":{"name":"y","arguments":"{}"}}]}`,
		"unsupported tool type": `{"tool_calls":[{"id":"c","type":"custom","function":{"name":"x","arguments":"{}"}}]}`,
		"empty name":            `{"tool_calls":[{"id":"c","type":"function","function":{"name":"","arguments":"{}"}}]}`,
		"non-json arguments":    `{"tool_calls":[{"id":"c","type":"function","function":{"name":"x","arguments":"not-json"}}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, `{"choices":[{"message":`+message+`}]}`)
			}))
			defer upstream.Close()

			bridge := newTestBridge(t, BridgeConfig{UpstreamURL: upstream.URL, Model: DefaultModel})
			res := httptest.NewRecorder()
			bridge.ServeHTTP(res, authorizedRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"glm-5.3-flash","input":"hello"}`)))
			if res.Code != http.StatusBadGateway || !strings.Contains(res.Body.String(), "malformed_upstream") {
				t.Fatalf("status/body = %d %s", res.Code, res.Body.String())
			}
		})
	}
}

func TestBridgeRoutesOnlyExpectedEndpoints(t *testing.T) {
	bridge := newTestBridge(t, BridgeConfig{UpstreamURL: "http://127.0.0.1:1", Model: "glm-5.3-flash"})
	for _, tc := range []struct {
		method string
		path   string
		status int
	}{
		{http.MethodGet, "/healthz", http.StatusOK},
		{http.MethodGet, "/v1/responses", http.StatusMethodNotAllowed},
		{http.MethodPost, "/v1/models", http.StatusNotFound},
	} {
		res := httptest.NewRecorder()
		req := authorizedRequest(tc.method, tc.path, nil).WithContext(context.Background())
		bridge.ServeHTTP(res, req)
		if res.Code != tc.status {
			t.Errorf("%s %s = %d, want %d", tc.method, tc.path, res.Code, tc.status)
		}
	}
}
