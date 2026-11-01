package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/WilliamLi0623/agent-homelab/internal/opsmcp"
)

const protocolVersion = "2025-06-18"
const maxPayload = 1 << 20

// The offline recipe sets this from the full source commit, without VCS stamping.
var version = "0.0.0+development"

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
	// Explicit local commands precede configuration, admission and audit IO.
	if len(os.Args) > 1 {
		if len(os.Args) != 2 {
			fmt.Fprintln(os.Stderr, "homelab-ops-mcp: unsupported arguments")
			os.Exit(2)
		}
		switch os.Args[1] {
		case "--version":
			fmt.Println("homelab-ops-mcp " + version)
			return
		case "--help":
			fmt.Println("Usage: homelab-ops-mcp [--help | --version | initialize-journal | check-config]\nWithout arguments, serves MCP over stdio using deployment configuration.\ninitialize-journal uses HOMELAB_OPS_MCP_STATE_PATH in an empty service-owned 0700 directory.\ncheck-config validates local configuration, trust, custody, production pins and admission without serving, network or writes.")
			return
		case "check-config":
			if err := checkConfig(); err != nil {
				category, code := checkConfigRefusal(err)
				fmt.Fprintln(os.Stderr, "check-config: refused "+category)
				os.Exit(code)
			}
			fmt.Println("check-config: ok config=true trust=true custody=true pins=true admission=true")
			return
		case "initialize-journal":
			path := os.Getenv("HOMELAB_OPS_MCP_STATE_PATH")
			if !filepath.IsAbs(path) || filepath.Clean(path) != path || filepath.Base(path) != "journal.json" {
				fmt.Fprintln(os.Stderr, "homelab-ops-mcp: invalid initialization path")
				os.Exit(2)
			}
			if err := opsmcp.InitializeJournal(path); err != nil {
				// Filesystem/parser errors can contain private deployment paths.
				var refusal *opsmcp.AdmissionError
				if errors.As(err, &refusal) {
					fmt.Fprintln(os.Stderr, "homelab-ops-mcp: "+refusal.Error())
				} else {
					fmt.Fprintln(os.Stderr, "homelab-ops-mcp: journal initialization refused")
				}
				os.Exit(78)
			}
			fmt.Println("journal_initialized")
			return
		default:
			fmt.Fprintln(os.Stderr, "homelab-ops-mcp: unsupported arguments")
			os.Exit(2)
		}
	}
	if err := run(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "homelab-ops-mcp: %v\n", err)
		code := opsmcp.ExitCodeFor(err)
		if code == 0 {
			code = 1
		}
		os.Exit(code)
	}
}

func processEnvironment() map[string]string {
	env := map[string]string{}
	for _, entry := range os.Environ() {
		name, value, ok := strings.Cut(entry, "=")
		if ok {
			env[name] = value
		}
	}
	return env
}

func run(stdin io.Reader, stdout io.Writer) error {
	// Configuration only through env vars or a config file. Real values are
	// deployment configuration; this binary never embeds them.
	config, err := opsmcp.LoadConfig(processEnvironment())
	if err != nil {
		return err
	}
	if err := opsmcp.NewServer(nil, nil, config, opsmcp.NullAudit()).CheckAdmission(); err != nil {
		return err
	}
	pve := opsmcp.NewProxmoxHTTPFromConfig(config)
	ssh, err := opsmcp.NewSSHExecutor(config)
	if err != nil {
		return err
	}
	server := opsmcp.NewServer(pve, ssh, config, opsmcp.NullAudit())
	defer ssh.Close()
	auditFile, err := server.OpenAuditSink()
	if err != nil {
		return err
	}
	defer auditFile.Close()
	backend := newBackend(server)
	return serve(stdin, stdout, backend)
}
func serve(stdin io.Reader, stdout io.Writer, backend *stdioBackend) error {
	if backend.server != nil {
		if err := backend.server.CheckAdmission(); err != nil {
			return err
		}
	}
	writer := bufio.NewWriter(stdout)
	scanner := bufio.NewScanner(stdin)
	scanner.Buffer(make([]byte, 64*1024), maxPayload)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(bytesTrimSpace(line)) == 0 {
			continue
		}
		if len(line) > maxPayload {
			if err := writeResponse(writer, rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32700, Message: "Parse error"}}); err != nil {
				return err
			}
			continue
		}
		var input rpcRequest
		if err := json.Unmarshal(line, &input); err != nil {
			if err := writeResponse(writer, rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32700, Message: "Parse error"}}); err != nil {
				return err
			}
			continue
		}
		response := backend.dispatch(input)
		if len(input.ID) != 0 {
			if err := writeResponse(writer, response); err != nil {
				if backend.uncertain {
					return opsmcp.ErrOutcomeUncertain
				}
				return err
			}
		}
		if backend.uncertain {
			return opsmcp.ErrOutcomeUncertain
		}
	}
	return scanner.Err()
}

func bytesTrimSpace(line []byte) []byte { return []byte(strings.TrimSpace(string(line))) }

// stdioBackend owns MCP framing and the configured guardrailed server.
type stdioBackend struct {
	server    *opsmcp.Server
	uncertain bool
}

func newBackend(server *opsmcp.Server) *stdioBackend { return &stdioBackend{server: server} }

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
	b.uncertain = false
	id := input.ID
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	if input.JSONRPC != "2.0" || strings.TrimSpace(input.Method) == "" {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32600, Message: "Invalid Request"}}
	}
	if b.server != nil {
		if err := b.server.CheckAdmission(); err != nil {
			b.uncertain = true
			return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32001, Message: toolErrorText(err)}}
		}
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
			if b.server != nil {
				err := b.server.RefuseToolCall()
				if errors.Is(err, opsmcp.ErrOutcomeUncertain) {
					b.uncertain = true
					return toolResult(id, toolErrorText(err), true)
				}
			}
			return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "Invalid params"}}
		}
		if b.server == nil {
			return toolResult(id, "tool backend not configured", true)
		}
		value, err := b.server.CallTool(context.Background(), params.Name, params.Arguments)
		if err != nil {
			b.uncertain = errors.Is(err, opsmcp.ErrOutcomeUncertain)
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
	var admission *opsmcp.AdmissionError
	if errors.As(err, &admission) {
		return admission.Error()
	}
	switch {
	case errors.Is(err, opsmcp.ErrV1Unsupported):
		return opsmcp.ErrV1Unsupported.Error()
	case errors.Is(err, opsmcp.ErrAttemptUnsettled):
		return opsmcp.ErrAttemptUnsettled.Error()
	case errors.Is(err, opsmcp.ErrResultUnavailable):
		return opsmcp.ErrResultUnavailable.Error()
	case errors.Is(err, opsmcp.ErrInvalidArguments):
		return "invalid tool arguments"
	case errors.Is(err, opsmcp.ErrUnsupportedRunContract):
		return opsmcp.ErrUnsupportedRunContract.Error()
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

func writeResponse(writer *bufio.Writer, response rpcResponse) error {
	encoded, err := json.Marshal(response)
	if err != nil || len(encoded) > maxPayload {
		return errors.New("reply exceeds transport bounds")
	}
	if _, err = writer.Write(append(encoded, '\n')); err != nil {
		return err
	}
	return writer.Flush()
}
