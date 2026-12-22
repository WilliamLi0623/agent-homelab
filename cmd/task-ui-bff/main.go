package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/WilliamLi0623/agent-homelab/internal/safehttp"
)

const defaultUIListenAddress = "127.0.0.1:8081"

// Server limits. Every response except the event stream must finish within
// uiWriteTimeout; the event stream instead gets a deadline per write.
const (
	uiReadHeaderTimeout = 5 * time.Second
	uiReadTimeout       = 15 * time.Second // the whole request, body included
	uiIdleTimeout       = 60 * time.Second
	uiWriteTimeout      = 30 * time.Second
	uiMaxHeaderBytes    = 16 << 10
	uiMaxRequestBody    = 1 << 20 // larger bodies are refused with 413
)

// Concurrency limits for authenticated API traffic. Requests over a limit are
// refused with 503 and Retry-After, never queued.
const (
	uiMaxEventStreams    = 16
	uiMaxProxiedRequests = 64
	uiRetryAfterSeconds  = "2"
)

// Event stream limits. A reader that accepts nothing for uiStreamWriteTimeout
// is dropped, and every stream ends after uiMaxStreamLifetime; the browser
// reconnects with its last event id (?after=).
const (
	uiStreamWriteTimeout = 30 * time.Second
	uiMaxStreamLifetime  = 15 * time.Minute
)

// Upstream (Controller) limits on the BFF's dedicated transport.
const (
	uiUpstreamDialTimeout           = 5 * time.Second
	uiUpstreamTLSHandshakeTimeout   = 5 * time.Second
	uiUpstreamResponseHeaderTimeout = 20 * time.Second // also the event stream: the Controller flushes its headers within one 250 ms tick
	uiUpstreamRequestTimeout        = 25 * time.Second // a whole non-stream exchange
	uiMaxUpstreamErrorBody          = 4 << 10
)

// minOperatorTokenLength is the start-up floor for TASK_UI_AUTH_TOKEN.
const minOperatorTokenLength = 32

// Fixed machine reasons the BFF sends instead of upstream error text.
const (
	intakePausedReason         = "intake_paused"
	controllerAuthFailedReason = "controller_auth_failed"
	requestTooLargeReason      = "request_too_large"
	readOnlyModeReason         = "read_only_mode"
)

// uiContentSecurityPolicy fits the Vite build: module scripts, stylesheets and
// assets come from the same origin, API calls and the event stream are
// same-origin, and nothing inline is needed.
const uiContentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

type uiLimits struct {
	writeTimeout                  time.Duration
	maxRequestBody                int64
	maxEventStreams               int
	maxProxiedRequests            int
	streamWriteTimeout            time.Duration
	maxStreamLifetime             time.Duration
	upstreamDialTimeout           time.Duration
	upstreamTLSHandshakeTimeout   time.Duration
	upstreamResponseHeaderTimeout time.Duration
	upstreamRequestTimeout        time.Duration
}

func defaultUILimits() uiLimits {
	return uiLimits{
		writeTimeout:                  uiWriteTimeout,
		maxRequestBody:                uiMaxRequestBody,
		maxEventStreams:               uiMaxEventStreams,
		maxProxiedRequests:            uiMaxProxiedRequests,
		streamWriteTimeout:            uiStreamWriteTimeout,
		maxStreamLifetime:             uiMaxStreamLifetime,
		upstreamDialTimeout:           uiUpstreamDialTimeout,
		upstreamTLSHandshakeTimeout:   uiUpstreamTLSHandshakeTimeout,
		upstreamResponseHeaderTimeout: uiUpstreamResponseHeaderTimeout,
		upstreamRequestTimeout:        uiUpstreamRequestTimeout,
	}
}

type uiConfig struct {
	ListenAddress          string
	ControllerURL          *url.URL
	OperatorToken          string
	ControllerServiceToken string
	StaticDirectory        string
	ReadOnly               bool
	// PublicOrigin is the console's exact public origin; state-changing
	// browser requests must come from it.
	PublicOrigin string
	// Access enables Cloudflare Access verification when non-nil.
	Access *accessSettings
	// limits defaults to defaultUILimits() when left zero.
	limits uiLimits
	// upstreamClient replaces the dedicated Controller client in tests only.
	upstreamClient *http.Client
}

func main() {
	listen := flag.String("listen", "", "private UI BFF listen address")
	controller := flag.String("controller", "", "Controller URL")
	operatorToken := flag.String("operator-token", "", "operator Bearer token")
	serviceToken := flag.String("controller-token", "", "optional Controller service token")
	staticDirectory := flag.String("static-dir", "", "optional static UI directory; defaults to TASK_UI_STATIC_DIR")
	readOnly := flag.Bool("read-only", false, "disable mutating UI routes; defaults to TASK_UI_READ_ONLY")
	flag.Parse()
	readOnlyArg := ""
	if *readOnly {
		readOnlyArg = "true"
	}
	config, err := loadUIConfig(func(name string) string { return os.Getenv(name) }, *listen, *controller, *operatorToken, *serviceToken, *staticDirectory, readOnlyArg)
	if err != nil {
		log.Fatal(err)
	}
	server := newUIServer(config)
	log.Printf("task UI BFF listening on %s", config.ListenAddress)
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

func newUIServer(config uiConfig) *http.Server {
	return &http.Server{
		Addr:              config.ListenAddress,
		Handler:           newUIHandler(config),
		ReadHeaderTimeout: uiReadHeaderTimeout,
		ReadTimeout:       uiReadTimeout,
		WriteTimeout:      uiWriteTimeout,
		IdleTimeout:       uiIdleTimeout,
		MaxHeaderBytes:    uiMaxHeaderBytes,
	}
}

func loadUIConfig(getenv func(string) string, flagListen, flagController, flagOperatorToken, flagServiceToken string, staticFlags ...string) (uiConfig, error) {
	listen := strings.TrimSpace(flagListen)
	if listen == "" {
		listen = strings.TrimSpace(getenv("TASK_UI_LISTEN"))
	}
	if listen == "" {
		listen = defaultUIListenAddress
	}
	if err := validatePrivateAddress(listen); err != nil {
		return uiConfig{}, err
	}
	controllerRaw := strings.TrimSpace(flagController)
	if controllerRaw == "" {
		controllerRaw = strings.TrimSpace(getenv("TASK_UI_CONTROLLER_URL"))
	}
	controllerURL, err := url.Parse(controllerRaw)
	if err != nil || (controllerURL.Scheme != "http" && controllerURL.Scheme != "https") || controllerURL.Host == "" {
		return uiConfig{}, fmt.Errorf("TASK_UI_CONTROLLER_URL must be an HTTP(S) URL")
	}
	controllerURL.Path = strings.TrimRight(controllerURL.Path, "/")
	operator := strings.TrimSpace(flagOperatorToken)
	if operator == "" {
		operator = strings.TrimSpace(getenv("TASK_UI_AUTH_TOKEN"))
	}
	if operator == "" {
		return uiConfig{}, fmt.Errorf("TASK_UI_AUTH_TOKEN is required")
	}
	if utf8.RuneCountInString(operator) < minOperatorTokenLength {
		return uiConfig{}, fmt.Errorf("TASK_UI_AUTH_TOKEN is too short: it must be at least %d characters; generate a random value of at least 32 bytes", minOperatorTokenLength)
	}
	service := strings.TrimSpace(flagServiceToken)
	if service == "" {
		service = strings.TrimSpace(getenv("TASK_UI_CONTROLLER_TOKEN"))
	}
	staticDirectory := ""
	if len(staticFlags) > 0 {
		staticDirectory = strings.TrimSpace(staticFlags[0])
	}
	if staticDirectory == "" {
		staticDirectory = strings.TrimSpace(getenv("TASK_UI_STATIC_DIR"))
	}
	readOnlyRaw := ""
	if len(staticFlags) > 1 {
		readOnlyRaw = strings.TrimSpace(staticFlags[1])
	}
	if readOnlyRaw == "" {
		readOnlyRaw = getenv("TASK_UI_READ_ONLY")
	}
	var readOnly bool
	switch readOnlyRaw {
	case "", "0", "false":
		readOnly = false
	case "1", "true":
		readOnly = true
	default:
		return uiConfig{}, errors.New("TASK_UI_READ_ONLY must be 1, true, 0, false or empty")
	}
	access, publicOrigin, err := loadAccessSettings(getenv)
	if err != nil {
		return uiConfig{}, err
	}
	return uiConfig{ListenAddress: listen, ControllerURL: controllerURL, OperatorToken: operator, ControllerServiceToken: service, StaticDirectory: staticDirectory, ReadOnly: readOnly, PublicOrigin: publicOrigin, Access: access, limits: defaultUILimits()}, nil
}

func validatePrivateAddress(address string) error {
	host, _, err := net.SplitHostPort(address)
	host = strings.TrimSpace(host)
	if err != nil || host == "" {
		return fmt.Errorf("UI BFF listen address must include a private host and port")
	}
	if host == "*" {
		return fmt.Errorf("UI BFF must use a private listener")
	}
	// Same rule as the MCP gateway: compare parsed addresses, not spellings.
	// [::0], [::ffff:0.0.0.0] and a zoned [::%eth0] all bind every interface.
	if parsed, err := netip.ParseAddr(host); err == nil {
		if parsed.WithZone("").Unmap().IsUnspecified() {
			return fmt.Errorf("UI BFF must use a private listener")
		}
		return nil
	}
	// A host that is not a canonical address but starts like a number (0, 0x0,
	// 00.0.0.0) is a legacy numeric form the system resolver may read as an
	// address, including the wildcard. Refuse it as ambiguous.
	if host[0] >= '0' && host[0] <= '9' && strings.Trim(strings.ToLower(host), "0123456789abcdefx.") == "" {
		return fmt.Errorf("UI BFF must use a private listener given as a canonical address or a host name")
	}
	return nil
}

// newUpstreamClient builds the Controller client: its own transport with dial,
// TLS and response-header timeouts, and no redirects.
func newUpstreamClient(limits uiLimits) *http.Client {
	dialer := &net.Dialer{Timeout: limits.upstreamDialTimeout, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           dialer.DialContext,
		TLSHandshakeTimeout:   limits.upstreamTLSHandshakeTimeout,
		ResponseHeaderTimeout: limits.upstreamResponseHeaderTimeout,
		ExpectContinueTimeout: time.Second,
		MaxIdleConns:          16,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       90 * time.Second,
		ForceAttemptHTTP2:     true,
	}
	return safehttp.NoRedirect(&http.Client{Transport: transport})
}

type uiHandler struct {
	config        uiConfig
	limits        uiLimits
	apiClient     *http.Client
	eventStreams  chan struct{}
	proxiedCalls  chan struct{}
	staticHandler http.Handler
	access        *accessVerifier
}

func newUIHandler(config uiConfig) http.Handler {
	limits := config.limits
	if limits == (uiLimits{}) {
		limits = defaultUILimits()
	}
	handler := &uiHandler{
		config:       config,
		limits:       limits,
		eventStreams: make(chan struct{}, limits.maxEventStreams),
		proxiedCalls: make(chan struct{}, limits.maxProxiedRequests),
	}
	if config.Access != nil {
		handler.access = newAccessVerifier(config.Access)
	}
	if config.upstreamClient != nil {
		handler.apiClient = safehttp.NoRedirect(config.upstreamClient)
	} else {
		handler.apiClient = newUpstreamClient(limits)
	}
	return handler
}

func (h *uiHandler) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	setSecurityHeaders(writer.Header())
	if !strings.HasPrefix(request.URL.Path, "/ui/api") {
		if h.config.StaticDirectory != "" && (request.Method == http.MethodGet || request.Method == http.MethodHead) {
			serveStatic(writer, request, h.config.StaticDirectory)
			return
		}
		writeUIError(writer, http.StatusNotFound, "UI route not found")
		return
	}
	writer.Header().Set("Cache-Control", "no-store")
	principal, ok := h.authenticate(request)
	if !ok {
		writer.Header().Set("WWW-Authenticate", "Bearer")
		if h.access != nil {
			// One fixed body: it never says which check failed.
			writeUIError(writer, http.StatusUnauthorized, accessSessionRequiredReason)
			return
		}
		writeUIError(writer, http.StatusUnauthorized, "UI authorization required")
		return
	}
	if !h.sameSiteRequest(request, principal) {
		writeUIError(writer, http.StatusForbidden, crossSiteRefusedReason)
		return
	}
	if request.Method == http.MethodGet && request.URL.Path == "/ui/api/status" {
		if !tryAcquire(h.proxiedCalls) {
			writeBusy(writer)
			return
		}
		defer release(h.proxiedCalls)
		h.serveStatus(writer, request)
		return
	}
	upstreamPath, ok := allowlistedControllerPath(request.Method, request.URL.Path)
	if !ok {
		writeUIError(writer, http.StatusNotFound, "UI route not found")
		return
	}
	if h.config.ReadOnly && isStateChanging(request.Method) {
		writeUIError(writer, http.StatusForbidden, readOnlyModeReason)
		return
	}
	if isStateChanging(request.Method) {
		// Audit: who changed what. Never a token, cookie or header value.
		log.Printf("task UI BFF: %s %q by %s", request.Method, request.URL.Path, principal)
	}
	if request.Method == http.MethodGet && strings.HasSuffix(upstreamPath, "/events/stream") {
		if !tryAcquire(h.eventStreams) {
			writeBusy(writer)
			return
		}
		defer release(h.eventStreams)
		h.proxyEventStream(writer, request, upstreamPath)
		return
	}
	if !tryAcquire(h.proxiedCalls) {
		writeBusy(writer)
		return
	}
	defer release(h.proxiedCalls)
	h.proxyController(writer, request, upstreamPath)
}

func setSecurityHeaders(header http.Header) {
	header.Set("Content-Security-Policy", uiContentSecurityPolicy)
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("X-Frame-Options", "DENY")
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
	header.Set("Cross-Origin-Opener-Policy", "same-origin")
}

func tryAcquire(slots chan struct{}) bool {
	select {
	case slots <- struct{}{}:
		return true
	default:
		return false
	}
}

func release(slots chan struct{}) { <-slots }

func writeBusy(writer http.ResponseWriter) {
	writer.Header().Set("Retry-After", uiRetryAfterSeconds)
	writeUIError(writer, http.StatusServiceUnavailable, "UI backend is busy")
}

type staticCacheWriter struct {
	http.ResponseWriter
	immutable bool
	wroteHead bool
}

func (w *staticCacheWriter) WriteHeader(code int) {
	if !w.wroteHead {
		w.wroteHead = true
		if code >= 400 {
			w.Header().Set("Cache-Control", "no-store")
		} else if w.immutable {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *staticCacheWriter) Write(p []byte) (int, error) {
	if !w.wroteHead {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(p)
}

// serveStatic serves the built UI. It never lists a directory, never serves a
// name that starts with a dot, and never follows a symlink out of the root.
func serveStatic(writer http.ResponseWriter, request *http.Request, directory string) {
	root, err := os.OpenRoot(directory)
	if err != nil {
		writer.Header().Set("Cache-Control", "no-store")
		http.NotFound(writer, request)
		return
	}
	defer root.Close()
	wrapped := &staticCacheWriter{
		ResponseWriter: writer,
		immutable:      strings.HasPrefix(request.URL.Path, "/assets/"),
	}
	http.FileServerFS(staticFS{root.FS()}).ServeHTTP(wrapped, request)
}

type staticFS struct{ fs.FS }

func (s staticFS) Open(name string) (fs.File, error) {
	for _, element := range strings.Split(name, "/") {
		if strings.HasPrefix(element, ".") && name != "." {
			return nil, fs.ErrNotExist
		}
	}
	file, err := s.FS.Open(name)
	if err != nil {
		// Escaping symlinks, permission errors and missing files all read as
		// "not found"; no reason is disclosed.
		return nil, fs.ErrNotExist
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	if info.IsDir() {
		// A directory is served only through its index.html; never as a listing.
		index, err := fs.Stat(s.FS, path.Join(name, "index.html"))
		if err != nil || !index.Mode().IsRegular() {
			_ = file.Close()
			return nil, fs.ErrNotExist
		}
	} else if !info.Mode().IsRegular() {
		_ = file.Close()
		return nil, fs.ErrNotExist
	}
	return file, nil
}

func authorizedUIRequest(request *http.Request, expected string) bool {
	const prefix = "Bearer "
	value := request.Header.Get("Authorization")
	if !strings.HasPrefix(value, prefix) {
		return false
	}
	provided := strings.TrimSpace(strings.TrimPrefix(value, prefix))
	return subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) == 1
}

func allowlistedControllerPath(method, path string) (string, bool) {
	if !strings.HasPrefix(path, "/ui/api") {
		return "", false
	}
	controllerPath := strings.TrimPrefix(path, "/ui/api")
	if controllerPath == "/tasks" && (method == http.MethodGet || method == http.MethodPost) {
		return "/v1/tasks", true
	}
	if !strings.HasPrefix(controllerPath, "/tasks/") {
		return "", false
	}
	parts := strings.Split(strings.Trim(strings.TrimPrefix(controllerPath, "/tasks/"), "/"), "/")
	if len(parts) == 1 && method == http.MethodGet {
		return "/v1/tasks/" + parts[0], true
	}
	if len(parts) == 2 && parts[1] == "attempts" && method == http.MethodGet {
		return "/v1/tasks/" + parts[0] + "/attempts", true
	}
	if len(parts) == 4 && parts[1] == "attempts" && parts[3] == "diff" && method == http.MethodGet {
		return "/v1/tasks/" + parts[0] + "/attempts/" + parts[2] + "/diff", true
	}
	if len(parts) == 2 && parts[1] == "messages" && (method == http.MethodGet || method == http.MethodPost) {
		return "/v1/tasks/" + parts[0] + "/messages", true
	}
	if len(parts) == 2 && parts[1] == "events" && method == http.MethodGet {
		return "/v1/tasks/" + parts[0] + "/events", true
	}
	if len(parts) == 3 && parts[1] == "events" && parts[2] == "stream" && method == http.MethodGet {
		return "/v1/tasks/" + parts[0] + "/events/stream", true
	}
	if len(parts) == 2 && method == http.MethodPost && (parts[1] == "attempts" || parts[1] == "turns" || parts[1] == "cancel" || parts[1] == "cancellations" || parts[1] == "retry") {
		return "/v1/tasks/" + parts[0] + "/" + parts[1], true
	}
	return "", false
}

// readRequestBody buffers the client body up to the limit before anything is
// sent upstream, so an oversized body is a 413 and never a Controller error.
func (h *uiHandler) readRequestBody(writer http.ResponseWriter, request *http.Request) ([]byte, bool) {
	if request.Body == nil || request.Body == http.NoBody {
		return nil, true
	}
	if request.ContentLength > h.limits.maxRequestBody {
		writeUIError(writer, http.StatusRequestEntityTooLarge, requestTooLargeReason)
		return nil, false
	}
	body, err := io.ReadAll(http.MaxBytesReader(writer, request.Body, h.limits.maxRequestBody))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeUIError(writer, http.StatusRequestEntityTooLarge, requestTooLargeReason)
		return nil, false
	}
	if err != nil {
		writeUIError(writer, http.StatusBadRequest, "request body could not be read")
		return nil, false
	}
	return body, true
}

// sendUpstream forwards the request and returns a 2xx response, or writes the
// mapped error and returns nil.
func (h *uiHandler) sendUpstream(ctx context.Context, writer http.ResponseWriter, request *http.Request, client *http.Client, upstreamPath string, body []byte) *http.Response {
	var reader io.Reader = http.NoBody
	if len(body) > 0 {
		reader = bytes.NewReader(body)
	}
	upstreamURL := *h.config.ControllerURL
	upstreamURL.Path = strings.TrimRight(h.config.ControllerURL.Path, "/") + upstreamPath
	upstreamURL.RawQuery = request.URL.RawQuery
	upstreamRequest, err := http.NewRequestWithContext(ctx, request.Method, upstreamURL.String(), reader)
	if err != nil {
		writeUIError(writer, http.StatusBadGateway, "Controller request could not be created")
		return nil
	}
	if contentType := request.Header.Get("Content-Type"); contentType != "" {
		upstreamRequest.Header.Set("Content-Type", contentType)
	}
	if lastEventID := request.Header.Get("Last-Event-ID"); lastEventID != "" {
		upstreamRequest.Header.Set("Last-Event-ID", lastEventID)
	}
	if h.config.ControllerServiceToken != "" {
		upstreamRequest.Header.Set("Authorization", "Bearer "+h.config.ControllerServiceToken)
	}
	response, err := client.Do(upstreamRequest)
	if err != nil {
		writeUIError(writer, http.StatusBadGateway, "Controller is unavailable")
		return nil
	}
	if response.StatusCode >= http.StatusOK && response.StatusCode < http.StatusMultipleChoices {
		return response
	}
	defer response.Body.Close()
	switch {
	case response.StatusCode >= http.StatusMultipleChoices && response.StatusCode < http.StatusBadRequest:
		writeUIError(writer, http.StatusBadGateway, "Controller redirected the request")
	case response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden:
		// The operator passed the BFF check; this is the BFF's own Controller
		// credential (TASK_UI_CONTROLLER_TOKEN) or its scopes.
		log.Printf("task UI BFF: the Controller refused the BFF service credential with status %d for %s %q", response.StatusCode, request.Method, upstreamPath)
		writeUIError(writer, http.StatusBadGateway, controllerAuthFailedReason)
	case response.StatusCode == http.StatusServiceUnavailable && isIntakePaused(response.Body):
		writeUIError(writer, http.StatusServiceUnavailable, intakePausedReason)
	default:
		writeUIError(writer, response.StatusCode, "Controller operation failed")
	}
	return nil
}

// isIntakePaused accepts exactly the Controller's fixed intake-pause body.
func isIntakePaused(body io.Reader) bool {
	decoder := json.NewDecoder(io.LimitReader(body, uiMaxUpstreamErrorBody))
	decoder.DisallowUnknownFields()
	var payload struct {
		Error string `json:"error"`
	}
	if err := decoder.Decode(&payload); err != nil {
		return false
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return false
	}
	return payload.Error == intakePausedReason
}

func (h *uiHandler) serveStatus(writer http.ResponseWriter, request *http.Request) {
	_ = http.NewResponseController(writer).SetWriteDeadline(time.Now().Add(h.limits.writeTimeout))
	ctx, cancel := context.WithTimeout(request.Context(), h.limits.upstreamRequestTimeout)
	defer cancel()
	response := h.sendUpstream(ctx, writer, request, h.apiClient, "/v1/status", nil)
	if response == nil {
		return
	}
	defer response.Body.Close()
	var payload map[string]any
	if err := json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&payload); err != nil || payload == nil {
		payload = map[string]any{}
	}
	payload["read_only"] = h.config.ReadOnly
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(writer).Encode(payload)
}

func (h *uiHandler) proxyController(writer http.ResponseWriter, request *http.Request, upstreamPath string) {
	_ = http.NewResponseController(writer).SetWriteDeadline(time.Now().Add(h.limits.writeTimeout))
	body, ok := h.readRequestBody(writer, request)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(request.Context(), h.limits.upstreamRequestTimeout)
	defer cancel()
	response := h.sendUpstream(ctx, writer, request, h.apiClient, upstreamPath, body)
	if response == nil {
		return
	}
	defer response.Body.Close()
	copyResponseHeaders(writer.Header(), response.Header)
	writer.WriteHeader(response.StatusCode)
	_, _ = io.Copy(writer, response.Body)
}

// proxyEventStream relays the Controller's event stream, flushing the headers
// at once and every chunk as it arrives.
func (h *uiHandler) proxyEventStream(writer http.ResponseWriter, request *http.Request, upstreamPath string) {
	controller := http.NewResponseController(writer)
	extend := func() { _ = controller.SetWriteDeadline(time.Now().Add(h.limits.streamWriteTimeout)) }
	extend()
	ctx, cancel := context.WithTimeout(request.Context(), h.limits.maxStreamLifetime)
	defer cancel()
	response := h.sendUpstream(ctx, writer, request, h.apiClient, upstreamPath, nil)
	if response == nil {
		return
	}
	defer response.Body.Close()
	copyResponseHeaders(writer.Header(), response.Header)
	extend()
	writer.WriteHeader(response.StatusCode)
	if err := controller.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return
	}
	buffer := make([]byte, 32<<10)
	for {
		n, readErr := response.Body.Read(buffer)
		if n > 0 {
			extend()
			if _, err := writer.Write(buffer[:n]); err != nil {
				return
			}
			if err := controller.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
				return
			}
		}
		if readErr != nil {
			return
		}
	}
}

func copyResponseHeaders(destination, source http.Header) {
	for _, header := range []string{"Content-Type", "Connection", "Last-Event-ID"} {
		if value := source.Get(header); value != "" {
			destination.Set(header, value)
		}
	}
}

func writeUIError(writer http.ResponseWriter, status int, message string) {
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(status)
	_, _ = fmt.Fprintf(writer, "{\"error\":%q}\n", message)
}
