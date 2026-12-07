package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A synthetic operator token long enough for the start-up strength floor.
const hardeningToken = "synthetic-operator-token-0123456789"

func hardeningConfig(t *testing.T, upstream string, adjust func(*uiLimits)) uiConfig {
	t.Helper()
	parsed, err := url.Parse(upstream)
	if err != nil {
		t.Fatal(err)
	}
	limits := defaultUILimits()
	if adjust != nil {
		adjust(&limits)
	}
	return uiConfig{ControllerURL: parsed, OperatorToken: hardeningToken, ControllerServiceToken: "synthetic-service-token", limits: limits}
}

func authorized(t *testing.T, method, target string, body io.Reader) *http.Request {
	t.Helper()
	request, err := http.NewRequest(method, target, body)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+hardeningToken)
	return request
}

// startUIServer serves the handler with the production server settings.
func startUIServer(t *testing.T, config uiConfig) *httptest.Server {
	t.Helper()
	server := httptest.NewUnstartedServer(nil)
	server.Config = newUIServer(config)
	server.Start()
	t.Cleanup(server.Close)
	return server
}

// --- F3: the event stream is flushed as it arrives -------------------------

func TestUIBFFFlushesEventStreamWhileUpstreamIsOpen(t *testing.T) {
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		select {
		case <-time.After(100 * time.Millisecond):
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, "id: e1\nevent: task.created\ndata: {\"id\":\"e1\"}\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer upstream.Close()
	defer close(release)
	bff := startUIServer(t, hardeningConfig(t, upstream.URL, nil))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	response, err := http.DefaultClient.Do(authorized(t, http.MethodGet, bff.URL+"/ui/api/tasks/t1/events/stream", nil).WithContext(ctx))
	if err != nil {
		t.Fatalf("no response headers while the upstream stream is open: %v", err)
	}
	defer response.Body.Close()
	line, err := bufio.NewReader(response.Body).ReadString('\n')
	if err != nil || !strings.HasPrefix(line, "id: e1") {
		t.Fatalf("first event not delivered while the stream is open: line=%q err=%v", line, err)
	}
}

// --- F4 / F12: fixed reasons pass through; upstream auth is distinct -------

func TestUIBFFPassesIntakePausedReasonThrough(t *testing.T) {
	status, body := http.StatusServiceUnavailable, `{"error":"intake_paused"}`
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	defer upstream.Close()
	handler := newUIHandler(hardeningConfig(t, upstream.URL, nil))
	do := func() (int, string) {
		request := httptest.NewRequest(http.MethodPost, "/ui/api/tasks", strings.NewReader("{}"))
		request.Header.Set("Authorization", "Bearer "+hardeningToken)
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		return recorder.Code, recorder.Body.String()
	}
	if code, got := do(); code != http.StatusServiceUnavailable || strings.TrimSpace(got) != `{"error":"intake_paused"}` {
		t.Fatalf("intake paused = %d %q, want 503 with the fixed reason", code, got)
	}
	for _, other := range []struct {
		status int
		body   string
	}{
		{http.StatusServiceUnavailable, `{"error":"database is locked at /private/path"}`},
		{http.StatusInternalServerError, `{"error":"intake_paused"}`},
		{http.StatusServiceUnavailable, `{"error":"intake_paused","detail":"secret"}`},
	} {
		status, body = other.status, other.body
		if code, got := do(); code != other.status || strings.TrimSpace(got) != `{"error":"Controller operation failed"}` {
			t.Fatalf("upstream %d %q -> %d %q, want redacted", other.status, other.body, code, got)
		}
	}
}

func TestUIBFFSeparatesControllerAuthFailureFromOperatorAuth(t *testing.T) {
	for _, upstreamStatus := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(upstreamStatus)
			_, _ = io.WriteString(w, `{"error":"missing scope turn"}`)
		}))
		handler := newUIHandler(hardeningConfig(t, upstream.URL, nil))
		request := httptest.NewRequest(http.MethodGet, "/ui/api/tasks", nil)
		request.Header.Set("Authorization", "Bearer "+hardeningToken)
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		upstream.Close()
		if recorder.Code != http.StatusBadGateway || strings.TrimSpace(recorder.Body.String()) != `{"error":"controller_auth_failed"}` {
			t.Fatalf("upstream %d -> %d %q, want 502 controller_auth_failed", upstreamStatus, recorder.Code, recorder.Body.String())
		}
	}
	// An unauthenticated client sees exactly what it saw before.
	recorder := httptest.NewRecorder()
	newUIHandler(hardeningConfig(t, "http://127.0.0.1:1", nil)).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/ui/api/tasks", nil))
	if recorder.Code != http.StatusUnauthorized || strings.TrimSpace(recorder.Body.String()) != `{"error":"UI authorization required"}` || recorder.Header().Get("WWW-Authenticate") != "Bearer" {
		t.Fatalf("unauthenticated = %d %q", recorder.Code, recorder.Body.String())
	}
}

// --- F6: server and upstream limits ----------------------------------------

func TestUIServerUsesNamedTimeoutsAndHeaderLimit(t *testing.T) {
	server := newUIServer(hardeningConfig(t, "http://127.0.0.1:1", nil))
	if server.ReadHeaderTimeout != uiReadHeaderTimeout || server.ReadTimeout != uiReadTimeout || server.IdleTimeout != uiIdleTimeout ||
		server.WriteTimeout != uiWriteTimeout || server.MaxHeaderBytes != uiMaxHeaderBytes {
		t.Fatalf("server limits = %+v", server)
	}
	if uiReadHeaderTimeout <= 0 || uiReadTimeout <= 0 || uiIdleTimeout <= 0 || uiWriteTimeout <= 0 || uiMaxHeaderBytes <= 0 {
		t.Fatal("every server limit must be set")
	}
}

func TestUIServerRefusesOversizedHeaders(t *testing.T) {
	bff := startUIServer(t, hardeningConfig(t, "http://127.0.0.1:1", nil))
	request := authorized(t, http.MethodGet, bff.URL+"/ui/api/tasks", nil)
	request.Header.Set("X-Padding", strings.Repeat("a", 2*uiMaxHeaderBytes))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusRequestHeaderFieldsTooLarge {
		t.Fatalf("oversized header status = %d, want 431", response.StatusCode)
	}
}

func rawConnection(t *testing.T, server *httptest.Server) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func closedWithin(t *testing.T, conn net.Conn, within time.Duration) bool {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(within))
	_, err := io.Copy(io.Discard, conn)
	return err == nil // io.Copy returns nil on EOF (server closed); a deadline error means still open.
}

func TestUIServerCutsSlowHeadersAndBodies(t *testing.T) {
	config := hardeningConfig(t, "http://127.0.0.1:1", nil)
	server := httptest.NewUnstartedServer(nil)
	server.Config = newUIServer(config)
	server.Config.ReadHeaderTimeout = 200 * time.Millisecond
	server.Config.ReadTimeout = 300 * time.Millisecond
	server.Start()
	defer server.Close()
	headers := rawConnection(t, server)
	_, _ = io.WriteString(headers, "GET /ui/api/tasks HTTP/1.1\r\nHost: x\r\n")
	if !closedWithin(t, headers, 3*time.Second) {
		t.Fatal("a connection that never finishes its headers stays open")
	}
	bodyConn := rawConnection(t, server)
	_, _ = fmt.Fprintf(bodyConn, "POST /ui/api/tasks HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\nContent-Length: 100\r\n\r\n{", hardeningToken)
	if !closedWithin(t, bodyConn, 3*time.Second) {
		t.Fatal("a connection that never finishes its body stays open")
	}
}

func TestUIBFFWriteTimeoutDoesNotCutTheEventStream(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		for i := 0; ; i++ {
			_, _ = fmt.Fprintf(w, "id: e%d\ndata: {}\n\n", i)
			w.(http.Flusher).Flush()
			select {
			case <-time.After(50 * time.Millisecond):
			case <-r.Context().Done():
				return
			}
		}
	}))
	defer upstream.Close()
	config := hardeningConfig(t, upstream.URL, nil)
	server := httptest.NewUnstartedServer(nil)
	server.Config = newUIServer(config)
	server.Config.WriteTimeout = 200 * time.Millisecond
	server.Start()
	defer server.Close()
	response, err := http.DefaultClient.Do(authorized(t, http.MethodGet, server.URL+"/ui/api/tasks/t/events/stream", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	reader := bufio.NewReader(response.Body)
	deadline := time.Now().Add(700 * time.Millisecond)
	events := 0
	for time.Now().Before(deadline) {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("stream cut after %d events by the server write timeout: %v", events, err)
		}
		if strings.HasPrefix(line, "id: ") {
			events++
		}
	}
}

func TestUIBFFEndsAStalledEventStreamReader(t *testing.T) {
	var upstreamDone atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		chunk := "data: " + strings.Repeat("x", 32<<10) + "\n\n"
		for {
			if _, err := io.WriteString(w, chunk); err != nil {
				break
			}
			w.(http.Flusher).Flush()
			if r.Context().Err() != nil {
				break
			}
		}
		upstreamDone.Store(true)
	}))
	defer upstream.Close()
	bff := startUIServer(t, hardeningConfig(t, upstream.URL, func(l *uiLimits) { l.streamWriteTimeout = 200 * time.Millisecond }))
	conn := rawConnection(t, bff)
	if tcp, ok := conn.(*net.TCPConn); ok {
		_ = tcp.SetReadBuffer(4 << 10)
	}
	_, _ = fmt.Fprintf(conn, "GET /ui/api/tasks/t/events/stream HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\n\r\n", hardeningToken)
	// Never read. The BFF must give up on this reader and release the upstream.
	deadline := time.Now().Add(10 * time.Second)
	for !upstreamDone.Load() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !upstreamDone.Load() {
		t.Fatal("a stream whose reader stopped reading is held open")
	}
}

func TestUIBFFEndsEventStreamAtMaximumLifetime(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer upstream.Close()
	bff := startUIServer(t, hardeningConfig(t, upstream.URL, func(l *uiLimits) { l.maxStreamLifetime = 300 * time.Millisecond }))
	started := time.Now()
	response, err := http.DefaultClient.Do(authorized(t, http.MethodGet, bff.URL+"/ui/api/tasks/t/events/stream", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, response.Body)
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("stream lasted %v, want it ended near its maximum lifetime", elapsed)
	}
}

func TestUIBFFBoundsConcurrentEventStreams(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer upstream.Close()
	bff := startUIServer(t, hardeningConfig(t, upstream.URL, func(l *uiLimits) { l.maxEventStreams = 2 }))
	open := func() *http.Response {
		response, err := http.DefaultClient.Do(authorized(t, http.MethodGet, bff.URL+"/ui/api/tasks/t/events/stream", nil))
		if err != nil {
			t.Fatal(err)
		}
		return response
	}
	first, second := open(), open()
	if first.StatusCode != http.StatusOK || second.StatusCode != http.StatusOK {
		t.Fatalf("streams within the limit = %d %d", first.StatusCode, second.StatusCode)
	}
	third := open()
	third.Body.Close()
	if third.StatusCode != http.StatusServiceUnavailable || third.Header.Get("Retry-After") == "" {
		t.Fatalf("stream over the limit = %d Retry-After=%q, want 503 with Retry-After", third.StatusCode, third.Header.Get("Retry-After"))
	}
	first.Body.Close()
	deadline := time.Now().Add(3 * time.Second)
	for {
		again := open()
		again.Body.Close()
		if again.StatusCode == http.StatusOK {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("a closed stream did not release its slot")
		}
		time.Sleep(20 * time.Millisecond)
	}
	second.Body.Close()
}

func TestUIBFFBoundsConcurrentProxiedRequests(t *testing.T) {
	release := make(chan struct{})
	var started atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started.Add(1)
		select {
		case <-release:
		case <-r.Context().Done():
		}
		_, _ = io.WriteString(w, `{"tasks":[]}`)
	}))
	defer upstream.Close()
	handler := newUIHandler(hardeningConfig(t, upstream.URL, func(l *uiLimits) { l.maxProxiedRequests = 1 }))
	done := make(chan int, 1)
	go func() {
		request := httptest.NewRequest(http.MethodGet, "/ui/api/tasks", nil)
		request.Header.Set("Authorization", "Bearer "+hardeningToken)
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		done <- recorder.Code
	}()
	for started.Load() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	request := httptest.NewRequest(http.MethodGet, "/ui/api/tasks", nil)
	request.Header.Set("Authorization", "Bearer "+hardeningToken)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") == "" || started.Load() != 1 {
		t.Fatalf("request over the limit = %d Retry-After=%q upstream calls=%d", recorder.Code, recorder.Header().Get("Retry-After"), started.Load())
	}
	close(release)
	if code := <-done; code != http.StatusOK {
		t.Fatalf("request within the limit = %d", code)
	}
}

func TestUIBFFUsesDedicatedUpstreamTransportWithTimeouts(t *testing.T) {
	client := newUpstreamClient(defaultUILimits())
	if client == http.DefaultClient {
		t.Fatal("the BFF must not use http.DefaultClient")
	}
	transport, ok := client.Transport.(*http.Transport)
	if !ok || transport == http.DefaultTransport {
		t.Fatalf("transport = %T, want a dedicated *http.Transport", client.Transport)
	}
	if transport.ResponseHeaderTimeout != uiUpstreamResponseHeaderTimeout || transport.TLSHandshakeTimeout != uiUpstreamTLSHandshakeTimeout || transport.DialContext == nil {
		t.Fatalf("transport limits: header=%v tls=%v dial=%v", transport.ResponseHeaderTimeout, transport.TLSHandshakeTimeout, transport.DialContext != nil)
	}
	if client.CheckRedirect == nil || client.CheckRedirect(&http.Request{}, nil) != http.ErrUseLastResponse {
		t.Fatal("the upstream client must refuse redirects")
	}
}

func TestUIBFFTimesOutASilentController(t *testing.T) {
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer upstream.Close()
	defer close(release)
	for _, path := range []string{"/ui/api/tasks", "/ui/api/tasks/t/events/stream"} {
		handler := newUIHandler(hardeningConfig(t, upstream.URL, func(l *uiLimits) {
			l.upstreamResponseHeaderTimeout = 200 * time.Millisecond
			l.upstreamRequestTimeout = 400 * time.Millisecond
			// The Controller flushes the stream's headers on its first 250 ms
			// tick, so the stream gets a response-header deadline too; the long
			// lifetime proves that deadline, not the lifetime, ends the wait.
			l.maxStreamLifetime = time.Minute
		}))
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Header.Set("Authorization", "Bearer "+hardeningToken)
		recorder := httptest.NewRecorder()
		started := time.Now()
		handler.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusBadGateway || time.Since(started) > 3*time.Second {
			t.Fatalf("%s: silent Controller -> %d after %v, want 502 promptly", path, recorder.Code, time.Since(started))
		}
	}
}

func TestUIBFFTimesOutASlowControllerBody(t *testing.T) {
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"tasks":`)
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer upstream.Close()
	defer close(release)
	handler := newUIHandler(hardeningConfig(t, upstream.URL, func(l *uiLimits) { l.upstreamRequestTimeout = 300 * time.Millisecond }))
	request := httptest.NewRequest(http.MethodGet, "/ui/api/tasks", nil)
	request.Header.Set("Authorization", "Bearer "+hardeningToken)
	recorder := httptest.NewRecorder()
	started := time.Now()
	handler.ServeHTTP(recorder, request)
	if time.Since(started) > 3*time.Second {
		t.Fatalf("a Controller that stops sending its body held the request for %v", time.Since(started))
	}
}

// --- F9: request body limit ------------------------------------------------

func TestUIBFFRefusesOversizedBodiesWith413(t *testing.T) {
	var upstreamCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, "{}")
	}))
	defer upstream.Close()
	bff := startUIServer(t, hardeningConfig(t, upstream.URL, nil))
	oversized := strings.Repeat("a", uiMaxRequestBody+1)
	for _, chunked := range []bool{false, true} {
		var body io.Reader = strings.NewReader(oversized)
		if chunked {
			body = io.MultiReader(strings.NewReader(oversized)) // unknown length: sent chunked
		}
		request := authorized(t, http.MethodPost, bff.URL+"/ui/api/tasks", body)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatalf("chunked=%v: %v", chunked, err)
		}
		got, _ := io.ReadAll(response.Body)
		response.Body.Close()
		if response.StatusCode != http.StatusRequestEntityTooLarge || strings.TrimSpace(string(got)) != `{"error":"request_too_large"}` {
			t.Fatalf("chunked=%v: oversized body = %d %q, want 413", chunked, response.StatusCode, got)
		}
	}
	if upstreamCalls.Load() != 0 {
		t.Fatalf("an oversized body reached the Controller %d times", upstreamCalls.Load())
	}
	response, err := http.DefaultClient.Do(authorized(t, http.MethodPost, bff.URL+"/ui/api/tasks", strings.NewReader(strings.Repeat("a", uiMaxRequestBody))))
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusCreated || upstreamCalls.Load() != 1 {
		t.Fatalf("body at the limit = %d (upstream calls %d), want forwarded", response.StatusCode, upstreamCalls.Load())
	}
}

// --- F7: token strength floor ----------------------------------------------

func TestLoadUIConfigRefusesShortOperatorToken(t *testing.T) {
	load := func(token string) error {
		_, err := loadUIConfig(func(name string) string {
			return map[string]string{"TASK_UI_CONTROLLER_URL": "http://127.0.0.1:8080", "TASK_UI_AUTH_TOKEN": token}[name]
		}, "", "", "", "")
		return err
	}
	for _, token := range []string{"tok-1", strings.Repeat("q", minOperatorTokenLength-1), "  " + strings.Repeat("q", minOperatorTokenLength-1) + "  "} {
		err := load(token)
		if err == nil || !strings.Contains(err.Error(), "TASK_UI_AUTH_TOKEN") || !strings.Contains(err.Error(), fmt.Sprint(minOperatorTokenLength)) {
			t.Fatalf("token of %d characters: error = %v, want a clear refusal", len(strings.TrimSpace(token)), err)
		}
		if strings.Contains(err.Error(), strings.TrimSpace(token)) {
			t.Fatal("the refusal must not echo the token")
		}
	}
	if minOperatorTokenLength < 32 {
		t.Fatalf("minimum token length = %d, want at least 32", minOperatorTokenLength)
	}
	if err := load(strings.Repeat("x", minOperatorTokenLength)); err != nil {
		t.Fatalf("token at the floor refused: %v", err)
	}
}

// --- F8 / F11: static serving and security headers -------------------------

func staticFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	outside := t.TempDir()
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(filepath.Join(root, "index.html"), []byte("<title>console</title>"), 0o644))
	must(os.WriteFile(filepath.Join(root, "codex.html"), []byte("<title>sessions</title>"), 0o644))
	must(os.MkdirAll(filepath.Join(root, "assets"), 0o755))
	must(os.WriteFile(filepath.Join(root, "assets", "app-123.js"), []byte("js"), 0o644))
	must(os.MkdirAll(filepath.Join(root, "guide"), 0o755))
	must(os.WriteFile(filepath.Join(root, "guide", "index.html"), []byte("nested index"), 0o644))
	must(os.WriteFile(filepath.Join(root, ".env"), []byte("dotfile-content"), 0o644))
	must(os.MkdirAll(filepath.Join(root, ".git"), 0o755))
	must(os.WriteFile(filepath.Join(root, ".git", "config"), []byte("dotdir-content"), 0o644))
	must(os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("outside-content"), 0o644))
	must(os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(root, "link.txt")))
	must(os.Symlink(outside, filepath.Join(root, "linkdir")))
	must(os.Symlink(filepath.Join("assets", "app-123.js"), filepath.Join(root, "inside-link.js")))
	must(os.Symlink(filepath.Join(root, "assets", "app-123.js"), filepath.Join(root, "absolute-link.js")))
	return root
}

func TestUIBFFStaticServerRefusesListingsDotfilesAndEscapes(t *testing.T) {
	root := staticFixture(t)
	config := hardeningConfig(t, "http://127.0.0.1:1", nil)
	config.StaticDirectory = root
	bff := startUIServer(t, config)
	get := func(path string) (int, string) {
		response, err := http.Get(bff.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(response.Body)
		response.Body.Close()
		return response.StatusCode, string(body)
	}
	for _, refused := range []string{"/assets/", "/assets", "/.env", "/.git/config", "/.git/", "/link.txt", "/linkdir/secret.txt", "/linkdir/", "/%2eenv", "/assets/../.env", "/absolute-link.js"} {
		code, body := get(refused)
		if code == http.StatusOK || strings.Contains(body, "app-123.js") || strings.Contains(body, "content") {
			t.Errorf("%s served: %d %q", refused, code, body)
		}
	}
	for path, want := range map[string]string{"/": "<title>console</title>", "/codex.html": "<title>sessions</title>", "/assets/app-123.js": "js", "/guide/": "nested index", "/inside-link.js": "js"} {
		if code, body := get(path); code != http.StatusOK || body != want {
			t.Errorf("%s = %d %q, want %q", path, code, body, want)
		}
	}
}

func TestUIBFFSetsSecurityHeadersOnEveryResponse(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=600")
		_, _ = io.WriteString(w, `{"tasks":[]}`)
	}))
	defer upstream.Close()
	config := hardeningConfig(t, upstream.URL, nil)
	config.StaticDirectory = staticFixture(t)
	bff := startUIServer(t, config)
	cases := []struct {
		name string
		req  *http.Request
		api  bool
	}{
		{"static page", mustRequest(t, http.MethodGet, bff.URL+"/", ""), false},
		{"static asset", mustRequest(t, http.MethodGet, bff.URL+"/assets/app-123.js", ""), false},
		{"static not found", mustRequest(t, http.MethodGet, bff.URL+"/missing", ""), false},
		{"api unauthenticated", mustRequest(t, http.MethodGet, bff.URL+"/ui/api/tasks", ""), true},
		{"api not allowlisted", mustRequest(t, http.MethodGet, bff.URL+"/ui/api/admin", hardeningToken), true},
		{"api proxied", mustRequest(t, http.MethodGet, bff.URL+"/ui/api/tasks", hardeningToken), true},
	}
	for _, c := range cases {
		response, err := http.DefaultClient.Do(c.req)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		h := response.Header
		csp := h.Get("Content-Security-Policy")
		if !strings.Contains(csp, "default-src 'self'") || !strings.Contains(csp, "frame-ancestors 'none'") || !strings.Contains(csp, "object-src 'none'") ||
			h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Referrer-Policy") != "no-referrer" || h.Get("X-Frame-Options") != "DENY" {
			t.Errorf("%s: security headers missing: %v", c.name, h)
		}
		if c.api && h.Get("Cache-Control") != "no-store" {
			t.Errorf("%s: Cache-Control = %q, want no-store", c.name, h.Get("Cache-Control"))
		}
	}
}

func mustRequest(t *testing.T, method, target, token string) *http.Request {
	t.Helper()
	request, err := http.NewRequest(method, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	return request
}
