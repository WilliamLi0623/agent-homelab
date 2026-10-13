package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/WilliamLi0623/codex-homelab/internal/opsmcp"
)

const protocolVersion = "2025-06-18"
const maxPayload = 1 << 20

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

func main() {
	if err := run(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "homelab-ops-mcp: %v\n", err)
		os.Exit(1)
	}
}

func run(stdin io.Reader, stdout io.Writer) error {
	// Configuration only through env vars or a config file. Real values are
	// deployment configuration; this binary never embeds them.
	env := map[string]string{
		"HOMELAB_OPS_MCP_PVE_BASE_URL": os.Getenv("HOMELAB_OPS_MCP_PVE_BASE_URL"),
		"HOMELAB_OPS_MCP_PVE_NODE":     os.Getenv("HOMELAB_OPS_MCP_PVE_NODE"),
		"HOMELAB_OPS_MCP_SSH_HOSTS":    os.Getenv("HOMELAB_OPS_MCP_SSH_HOSTS"),
		"HOMELAB_OPS_MCP_MAX_WORKERS":  os.Getenv("HOMELAB_OPS_MCP_MAX_WORKERS"),
		"HOMELAB_OPS_MCP_MAX_LARGE":    os.Getenv("HOMELAB_OPS_MCP_MAX_LARGE"),
	}
	config, err := opsmcp.LoadConfig(env)
	if err != nil {
		return err
	}
	_ = config
	backend := newUnconfiguredBackend()
	writer := bufio.NewWriter(stdout)
	defer writer.Flush()
	scanner := bufio.NewScanner(stdin)
	scanner.Buffer(make([]byte, 64*1024), maxPayload)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(bytesTrimSpace(line)) == 0 {
			continue
		}
		if len(line) > maxPayload {
			writeResponse(writer, rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32700, Message: "Parse error"}})
			continue
		}
		var input rpcRequest
		if err := json.Unmarshal(line, &input); err != nil {
			writeResponse(writer, rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32700, Message: "Parse error"}})
			continue
		}
		writeResponse(writer, backend.dispatch(input))
	}
	return scanner.Err()
}

func bytesTrimSpace(line []byte) []byte { return []byte(strings.TrimSpace(string(line))) }

// stdioBackend owns the MCP framing plus the guardrailed server. Source
// only: production Proxmox/SSH wiring is deployment configuration; tests
// inject fakes through newBackendForTest.
type stdioBackend struct {
	server *opsmcp.Server
}

// newUnconfiguredBackend reports "tool backend not configured" for every
// tools/call until the deployment review wires the Proxmox HTTP and SSH
// executor backends. Framing (initialize/list/errors/bounds) is live.
func newUnconfiguredBackend() *stdioBackend { return &stdioBackend{} }

// newBackendForTest injects a guardrailed server (tests use fakes).
func newBackendForTest(server *opsmcp.Server) *stdioBackend { return &stdioBackend{server: server} }

type toolCallParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type toolCallResult struct {
	Content []toolContent `json:"content"`
	IsError bool          `json:"isError,omitempty"`
}

type toolContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

func (b *stdioBackend) dispatch(input rpcRequest) rpcResponse {
	id := input.ID
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	if input.JSONRPC != "2.0" || strings.TrimSpace(input.Method) == "" {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32600, Message: "Invalid Request"}}
	}
	switch input.Method {
	case "initialize":
		result := map[string]any{
			"protocolVersion": protocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "homelab-ops-mcp", "version": "v1"},
		}
		encoded, _ := json.Marshal(result)
		return rpcResponse{JSONRPC: "2.0", ID: id, Result: encoded}
	case "notifications/initialized":
		return rpcResponse{JSONRPC: "2.0", ID: id}
	case "ping":
		encoded, _ := json.Marshal(map[string]any{})
		return rpcResponse{JSONRPC: "2.0", ID: id, Result: encoded}
	case "tools/list":
		encoded, err := json.Marshal(map[string]any{"tools": opsmcp.ToolTable()})
		if err != nil {
			return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32603, Message: "Internal error"}}
		}
		if len(encoded) > maxPayload {
			return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32603, Message: "Internal error"}}
		}
		return rpcResponse{JSONRPC: "2.0", ID: id, Result: encoded}
	case "tools/call":
		var params toolCallParams
		if err := json.Unmarshal(firstObject(input.Params), &params); err != nil || strings.TrimSpace(params.Name) == "" {
			return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "Invalid params"}}
		}
		known := false
		for _, tool := range opsmcp.ToolTable() {
			if tool.Name == params.Name {
				known = true
				break
			}
		}
		if !known {
			return toolResult(id, "unknown tool", true)
		}
		if b.server == nil {
			return toolResult(id, "tool backend not configured", true)
		}
		value, err := b.server.CallTool(context.Background(), params.Name, params.Arguments)
		if err != nil {
			return toolResult(id, toolErrorText(err), true)
		}
		encoded, err := json.Marshal(value)
		if err != nil || len(encoded) > maxPayload {
			return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32603, Message: "Internal error"}}
		}
		return toolResult(id, string(encoded), false)
	default:
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32601, Message: "Method not found"}}
	}
}

func firstObject(raw json.RawMessage) json.RawMessage {
	if len(bytesTrimSpace(raw)) == 0 || string(bytesTrimSpace(raw)) == "null" {
		return json.RawMessage(`{}`)
	}
	return raw
}

// toolResult frames one bounded text reply. Error text is generic except for
// argument/unknown-tool cases; tokens, credentials and prompts never appear.
func toolResult(id json.RawMessage, text string, isError bool) rpcResponse {
	result := toolCallResult{Content: []toolContent{{Type: "text", Text: text}}, IsError: isError}
	encoded, err := json.Marshal(result)
	if err != nil || len(encoded) > maxPayload {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32603, Message: "Internal error"}}
	}
	return rpcResponse{JSONRPC: "2.0", ID: id, Result: encoded}
}

// toolErrorText maps guardrail errors to bounded reply text. Uncertain
// outcomes keep their outcome_uncertain marker so the caller exits 78 and
// reconciles instead of retrying.
func toolErrorText(err error) string {
	switch {
	case errors.Is(err, opsmcp.ErrInvalidArguments):
		return "invalid tool arguments"
	case errors.Is(err, opsmcp.ErrOutcomeUncertain):
		return "outcome_uncertain"
	case errors.Is(err, opsmcp.ErrIdempotencyConflict):
		return "idempotency conflict"
	case errors.Is(err, opsmcp.ErrLimitExceeded):
		return "limit exceeded"
	case errors.Is(err, opsmcp.ErrVMIDRefused):
		return "vmid refused"
	case errors.Is(err, opsmcp.ErrPoolMismatch), errors.Is(err, opsmcp.ErrTagMismatch):
		return "worker identity mismatch"
	case errors.Is(err, opsmcp.ErrNotFound):
		return "not found"
	case errors.Is(err, opsmcp.ErrUnknownUnresolved):
		return "unknown outcome must be reconciled"
	default:
		return "tool execution failed"
	}
}

func writeResponse(writer *bufio.Writer, response rpcResponse) {
	encoded, err := json.Marshal(response)
	if err != nil || len(encoded) > maxPayload {
		_, _ = writer.WriteString("{\"jsonrpc\":\"2.0\",\"id\":null,\"error\":{\"code\":-32603,\"message\":\"Internal error\"}}\n")
		_ = writer.Flush()
		return
	}
	_, _ = writer.Write(append(encoded, '\n'))
	_ = writer.Flush()
}
