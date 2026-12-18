package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

type principalContextKey struct{}

func withPrincipal(ctx context.Context, principal *Principal) context.Context {
	return context.WithValue(ctx, principalContextKey{}, principal)
}

func principalFromContext(ctx context.Context) *Principal {
	if ctx == nil {
		return nil
	}
	p, _ := ctx.Value(principalContextKey{}).(*Principal)
	return p
}

const (
	defaultProtocolVersion = "2025-06-18"
	maxTransportPayload    = 1 << 20
	// maxRequestIDBytes bounds the client's JSON-RPC id, which every reply
	// echoes, so that a reply's size budget does not depend on it.
	maxRequestIDBytes = 256
)

var ErrUnauthorized = errors.New("MCP authentication failed")

type Authenticator interface {
	Authenticate(*http.Request) error
}

type AuthenticatorFunc func(*http.Request) error

func (f AuthenticatorFunc) Authenticate(request *http.Request) error {
	return f(request)
}

type Transport struct {
	Server *Server
	Auth   Authenticator
	// Audit receives one line per tools/call: principal name, tool name and
	// outcome only. Nil disables the audit log.
	Audit       *log.Logger
	rateLimiter *gatewayRateLimiter
}

// GatewayRateLimitConfig separates read/cancel traffic from write/dispatch
// mutations so throttled writes never starve read-back or cancellation.
type GatewayRateLimitConfig struct {
	ReadCancelRate           float64
	ReadCancelBurst          int
	ReadCancelMaxInFlight    int
	WriteDispatchRate        float64
	WriteDispatchBurst       int
	WriteDispatchMaxInFlight int
}

// DefaultGatewayRateLimitConfig returns production defaults for per-principal
// gateway rate limiting.
func DefaultGatewayRateLimitConfig() GatewayRateLimitConfig {
	return GatewayRateLimitConfig{
		ReadCancelRate:           60,
		ReadCancelBurst:          120,
		ReadCancelMaxInFlight:    32,
		WriteDispatchRate:        20,
		WriteDispatchBurst:       40,
		WriteDispatchMaxInFlight: 16,
	}
}

func (t *Transport) EnableRateLimits(cfg GatewayRateLimitConfig) {
	t.rateLimiter = newGatewayRateLimiter(cfg)
}

type gatewayBucketKey struct {
	principal string
	readClass bool
}

type gatewayBucketState struct {
	tokens   float64
	last     time.Time
	inFlight int
}

type gatewayRateLimiter struct {
	mu      sync.Mutex
	cfg     GatewayRateLimitConfig
	now     func() time.Time
	buckets map[gatewayBucketKey]*gatewayBucketState
}

func newGatewayRateLimiter(cfg GatewayRateLimitConfig) *gatewayRateLimiter {
	if cfg.ReadCancelRate <= 0 {
		cfg.ReadCancelRate = 60
	}
	if cfg.ReadCancelBurst < 1 {
		cfg.ReadCancelBurst = 120
	}
	if cfg.ReadCancelMaxInFlight < 1 {
		cfg.ReadCancelMaxInFlight = 32
	}
	if cfg.WriteDispatchRate <= 0 {
		cfg.WriteDispatchRate = 20
	}
	if cfg.WriteDispatchBurst < 1 {
		cfg.WriteDispatchBurst = 40
	}
	if cfg.WriteDispatchMaxInFlight < 1 {
		cfg.WriteDispatchMaxInFlight = 16
	}
	return &gatewayRateLimiter{cfg: cfg, now: time.Now, buckets: make(map[gatewayBucketKey]*gatewayBucketState)}
}

func isReadOrCancelTool(name string) bool {
	switch name {
	case "get_task", "list_tasks", "get_task_events", "get_task_by_idempotency_key", "list_task_attempts", "cancel_task":
		return true
	default:
		return false
	}
}

func (l *gatewayRateLimiter) allow(principal, toolName string) (func(), bool) {
	if l == nil {
		return func() {}, true
	}
	readClass := isReadOrCancelTool(toolName)
	rate, burst, maxInFlight := l.cfg.WriteDispatchRate, l.cfg.WriteDispatchBurst, l.cfg.WriteDispatchMaxInFlight
	if readClass {
		rate, burst, maxInFlight = l.cfg.ReadCancelRate, l.cfg.ReadCancelBurst, l.cfg.ReadCancelMaxInFlight
	}
	key := gatewayBucketKey{principal: principal, readClass: readClass}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	state, ok := l.buckets[key]
	if !ok {
		state = &gatewayBucketState{tokens: float64(burst), last: now}
		l.buckets[key] = state
	} else if now.After(state.last) {
		state.tokens += now.Sub(state.last).Seconds() * rate
		if state.tokens > float64(burst) {
			state.tokens = float64(burst)
		}
		state.last = now
	}
	if state.inFlight >= maxInFlight || state.tokens < 1.0 {
		return nil, false
	}
	state.tokens -= 1.0
	state.inFlight++
	released := false
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if released {
			return
		}
		released = true
		if state.inFlight > 0 {
			state.inFlight--
		}
	}, true
}

func NewTransport(server *Server, auth Authenticator) *Transport {
	return &Transport{Server: server, Auth: auth, Audit: log.Default()}
}

const (
	auditOK     = "ok"
	auditDenied = "denied"
	auditError  = "error"

	// maxAuditToolName bounds the client-controlled tool name in audit lines.
	maxAuditToolName = 64
)

// errToolNotPermitted is the JSON-RPC error for a tool outside the principal's
// allowlist. It is identical for existing and non-existing tool names.
var errToolNotPermitted = rpcError{Code: -32001, Message: "Tool not permitted"}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type initializeParams struct {
	ProtocolVersion string         `json:"protocolVersion"`
	Capabilities    map[string]any `json:"capabilities"`
	ClientInfo      map[string]any `json:"clientInfo"`
	Meta            map[string]any `json:"_meta"`
}

type initializeResult struct {
	ProtocolVersion string `json:"protocolVersion"`
	Capabilities    struct {
		Tools map[string]any `json:"tools"`
	} `json:"capabilities"`
	ServerInfo struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	} `json:"serverInfo"`
}

type toolsListResult struct {
	Tools []Tool `json:"tools"`
}

type toolCallParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
	Meta      map[string]any  `json:"_meta"`
}

type toolsListParams struct {
	Cursor string         `json:"cursor"`
	Meta   map[string]any `json:"_meta"`
}

type toolCallResult struct {
	Content []toolContent `json:"content"`
	IsError bool          `json:"isError,omitempty"`
}

type toolContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

func (t *Transport) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	if request.Method == http.MethodGet && strings.HasPrefix(request.URL.Path, "/.well-known/oauth-") {
		// This gateway intentionally does not implement OAuth/DCR. Returning a
		// real 404 lets tunnel-client classify it as a plain MCP target instead
		// of treating the transport's generic 405 as malformed metadata.
		writer.WriteHeader(http.StatusNotFound)
		return
	}
	if request.Method != http.MethodPost {
		writer.Header().Set("Allow", http.MethodPost)
		writeHTTPError(writer, http.StatusMethodNotAllowed, "MCP transport requires POST")
		return
	}
	principal := DefaultPrincipal()
	if t.Auth != nil {
		var err error
		if identifying, ok := t.Auth.(PrincipalAuthenticator); ok {
			principal, err = identifying.AuthenticatePrincipal(request)
		} else {
			err = t.Auth.Authenticate(request)
		}
		if err != nil || principal == nil {
			writer.Header().Set("WWW-Authenticate", "Bearer")
			writeHTTPError(writer, http.StatusUnauthorized, "MCP authentication failed")
			return
		}
	}
	var input rpcRequest
	decoder := json.NewDecoder(http.MaxBytesReader(writer, request.Body, maxTransportPayload))
	if err := decoder.Decode(&input); err != nil {
		writeRPCError(writer, http.StatusBadRequest, nil, -32700, "Parse error")
		return
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		writeRPCError(writer, http.StatusBadRequest, input.ID, -32700, "Parse error")
		return
	}
	if len(input.ID) > maxRequestIDBytes {
		writeRPCError(writer, http.StatusOK, nil, -32600, "Invalid Request")
		return
	}
	if input.JSONRPC != "2.0" || strings.TrimSpace(input.Method) == "" {
		writeRPCError(writer, http.StatusOK, input.ID, -32600, "Invalid Request")
		return
	}

	result, rpcErr := t.handle(request, input, principal)
	if rpcErr != nil {
		writeRPCError(writer, http.StatusOK, input.ID, rpcErr.Code, rpcErr.Message)
		return
	}
	if result == nil {
		// JSON-RPC notifications do not receive a response. The current
		// Controller surface has no mutating notification methods, but keeping
		// this branch makes the transport safe for notifications/initialized.
		writer.WriteHeader(http.StatusAccepted)
		return
	}
	writeRPCResult(writer, http.StatusOK, input.ID, result)
}

func (t *Transport) handle(request *http.Request, input rpcRequest, principal *Principal) (any, *rpcError) {
	switch input.Method {
	case "initialize":
		var params initializeParams
		if err := decodeParams(input.Params, &params); err != nil {
			return nil, &rpcError{Code: -32602, Message: "Invalid params"}
		}
		result := initializeResult{ProtocolVersion: defaultProtocolVersion}
		result.Capabilities.Tools = map[string]any{}
		result.ServerInfo.Name = "codex-controller"
		result.ServerInfo.Version = "v3"
		return result, nil
	case "notifications/initialized":
		return nil, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		var params toolsListParams
		if err := decodeParams(input.Params, &params); err != nil {
			return nil, &rpcError{Code: -32602, Message: "Invalid params"}
		}
		if t.Server == nil {
			return nil, &rpcError{Code: -32603, Message: "MCP server is not configured"}
		}
		tools := t.Server.Tools()
		visible := make([]Tool, 0, len(tools))
		for _, tool := range tools {
			if principal.Allows(tool.Name) {
				visible = append(visible, tool)
			}
		}
		return toolsListResult{Tools: visible}, nil
	case "tools/call":
		var params toolCallParams
		if err := decodeParams(input.Params, &params); err != nil || strings.TrimSpace(params.Name) == "" {
			t.audit(principal, "", auditError)
			return nil, &rpcError{Code: -32602, Message: "Invalid params"}
		}
		if t.Server == nil {
			return nil, &rpcError{Code: -32603, Message: "MCP server is not configured"}
		}
		// The allowlist is enforced before any tool code runs: a denied call
		// reaches neither the store nor the Controller.
		if !principal.Allows(params.Name) {
			t.audit(principal, params.Name, auditDenied)
			denied := errToolNotPermitted
			return nil, &denied
		}
		arguments := params.Arguments
		if len(arguments) == 0 || string(arguments) == "null" {
			arguments = json.RawMessage(`{}`)
		}
		if !receiptFitsEnvelope(params.Name, arguments, input.ID) {
			// Refused before any effect: the receipt of this mutation could
			// not be returned, and a lost receipt cannot be recovered by replay.
			t.audit(principal, params.Name, auditError)
			return toolCallResult{IsError: true, Content: []toolContent{{Type: "text", Text: "tool result would exceed the response size limit"}}}, nil
		}
		if t.rateLimiter != nil {
			release, allowed := t.rateLimiter.allow(principal.Name, params.Name)
			if !allowed {
				t.audit(principal, params.Name, auditDenied)
				return nil, &rpcError{Code: -32002, Message: "Rate limit exceeded; retry after backoff"}
			}
			defer release()
		}
		value, err := t.Server.CallTool(withPrincipal(request.Context(), principal), params.Name, arguments)
		if err != nil {
			t.audit(principal, params.Name, auditError)
			return toolCallResult{IsError: true, Content: []toolContent{{Type: "text", Text: toolErrorText(err)}}}, nil
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			t.audit(principal, params.Name, auditError)
			return toolCallResult{IsError: true, Content: []toolContent{{Type: "text", Text: "tool result encoding failed"}}}, nil
		}
		t.audit(principal, params.Name, auditOK)
		return toolCallResult{Content: []toolContent{{Type: "text", Text: string(encoded)}}}, nil
	default:
		return nil, &rpcError{Code: -32601, Message: "Method not found"}
	}
}

// audit writes one line naming the principal, the tool and the outcome. It
// never receives tokens, hashes, arguments or results. The tool name comes from
// the client, so it is quoted and bounded.
func (t *Transport) audit(principal *Principal, tool, outcome string) {
	if t.Audit == nil {
		return
	}
	if len(tool) > maxAuditToolName {
		tool = tool[:maxAuditToolName]
	}
	t.Audit.Printf("mcp tools/call principal=%s tool=%q outcome=%s", principal.Name, tool, outcome)
}

func decodeParams(raw json.RawMessage, destination any) error {
	if len(raw) == 0 || string(raw) == "null" {
		raw = json.RawMessage(`{}`)
	}
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return fmt.Errorf("multiple JSON values")
	}
	return nil
}

func toolErrorText(err error) string {
	switch {
	case errors.Is(err, ErrInvalidArguments):
		return "invalid tool arguments"
	case errors.Is(err, ErrUnknownTool):
		return "unknown tool"
	case errors.Is(err, ErrIntakePaused):
		return "intake_paused: Controller intake is paused; nothing was recorded"
	case errors.Is(err, ErrDispatcherUnavailable):
		return "dispatcher unavailable"
	case errors.Is(err, ErrContinuationUnavailable), errors.Is(err, store.ErrContinuationSenderUnavailable):
		return "continuation sender unavailable"
	case errors.Is(err, store.ErrTaskNotFound):
		return "task not found"
	case errors.Is(err, store.ErrAttemptNotFound):
		return "attempt not found"
	default:
		return "tool execution failed"
	}
}

func writeRPCResult(writer http.ResponseWriter, status int, id json.RawMessage, result any) {
	encoded, err := json.Marshal(result)
	if err != nil {
		writeRPCError(writer, http.StatusInternalServerError, id, -32603, "Internal error")
		return
	}
	writeRPC(writer, status, rpcResponse{JSONRPC: "2.0", ID: responseID(id), Result: encoded})
}

func writeRPCError(writer http.ResponseWriter, status int, id json.RawMessage, code int, message string) {
	writeRPC(writer, status, rpcResponse{JSONRPC: "2.0", ID: responseID(id), Error: &rpcError{Code: code, Message: message}})
}

func writeRPC(writer http.ResponseWriter, status int, response rpcResponse) {
	encoded, err := json.Marshal(response)
	if err == nil && len(encoded)+1 > maxTransportPayload && response.Error == nil {
		// A read whose reply is too large gets a bounded, explicit error
		// rather than an empty server error.
		encoded, err = json.Marshal(rpcResponse{JSONRPC: "2.0", ID: response.ID, Error: &rpcError{Code: -32603, Message: "Response exceeds the size limit"}})
	}
	if err != nil || len(encoded)+1 > maxTransportPayload {
		writer.WriteHeader(http.StatusInternalServerError)
		return
	}
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(status)
	_, _ = writer.Write(append(encoded, '\n'))
}

func writeHTTPError(writer http.ResponseWriter, status int, message string) {
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(status)
	_ = json.NewEncoder(writer).Encode(map[string]string{"error": message})
}

func responseID(id json.RawMessage) json.RawMessage {
	if len(id) == 0 {
		return json.RawMessage("null")
	}
	return id
}

// receiptFitsEnvelope reports whether the receipt of a mutation that echoes its
// input can be returned inside one MCP response. Only submit_task echoes
// caller text (the objective, repository, base ref and key, escaped once in
// the receipt and again as tool text). Server-assigned fields are budgeted at
// their maximum accepted length. Arguments that do not decode are left to the
// tool, which refuses them.
func receiptFitsEnvelope(name string, arguments, id json.RawMessage) bool {
	if name != "submit_task" {
		return true
	}
	var in submitTaskArguments
	if json.Unmarshal(arguments, &in) != nil {
		return true
	}
	placeholder := strings.Repeat("x", 128)
	receipt, err := json.Marshal(SubmitTaskResult{Task: Task{ID: placeholder, Repository: in.Repository, BaseRef: in.BaseRef, Objective: in.Objective, ExecutionClass: placeholder, State: placeholder}, Created: true, IdempotencyKey: in.IdempotencyKey})
	if err != nil {
		return false
	}
	result, err := json.Marshal(toolCallResult{Content: []toolContent{{Type: "text", Text: string(receipt)}}})
	if err != nil {
		return false
	}
	response, err := json.Marshal(rpcResponse{JSONRPC: "2.0", ID: responseID(id), Result: result})
	return err == nil && len(response)+1 <= maxTransportPayload
}
