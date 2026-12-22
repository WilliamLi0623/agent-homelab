// Package agentd speaks the stable Codex App Server JSONL protocol for one
// headless task process. It is deliberately transport-focused: Controller
// persistence and executor lifecycle remain outside the coding harness.
package agentd

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/WilliamLi0623/agent-homelab/internal/jsonstrict"
)

// maxLineBytes bounds one App Server JSONL line, newline included. The App
// Server puts a whole item (command output, diff, message, resumed history) on
// one line, so bufio's 64 KiB default is too small. The value matches the limit
// internal/codexsession applies to the same protocol. A line is copied several
// times while it is checked and decoded, so 8 MiB costs tens of MiB at its peak
// for ordinary items: small against a worker's memory limit (4 GiB for the
// smallest example size), which the App Server and the task's tools share.
// A longer line fails the read, which callers treat as an unknown outcome.
const maxLineBytes = 8 << 20

type Event struct {
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type Client struct {
	reader      *bufio.Scanner
	writer      io.Writer
	nextID      int
	initialized bool
	pending     []Event
}

func NewClient(input io.Reader, output io.Writer) *Client {
	reader := bufio.NewScanner(input)
	reader.Buffer(nil, maxLineBytes)
	return &Client{reader: reader, writer: output, nextID: 1}
}

func (c *Client) Initialize(ctx context.Context) error {
	if c.initialized {
		return nil
	}
	if _, err := c.call(ctx, "initialize", map[string]any{
		"clientInfo": map[string]string{"name": "codex-homelab-agentd", "title": "Codex Homelab Agent", "version": "0.1.0"},
	}); err != nil {
		return err
	}
	if err := c.notify("initialized", map[string]any{}); err != nil {
		return err
	}
	c.initialized = true
	return nil
}

// ReadAccountRateLimits calls the read-only account quota RPC. It exposes no
// account identifiers or provider credentials to callers.
func (c *Client) ReadAccountRateLimits(ctx context.Context) (json.RawMessage, error) {
	if !c.initialized {
		return nil, fmt.Errorf("app server client is not initialized")
	}
	result, err := c.call(ctx, "account/rateLimits/read", map[string]any{})
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("read account rate limits failed")
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		return nil, fmt.Errorf("encode account rate limits result failed")
	}
	return encoded, nil
}

func (c *Client) StartNewTurn(ctx context.Context, prompt string) (string, []Event, error) {
	if err := c.Initialize(ctx); err != nil {
		return "", nil, err
	}
	threadID, err := c.StartThread(ctx)
	if err != nil {
		return "", nil, err
	}
	if _, err := c.StartTurn(ctx, threadID, prompt); err != nil {
		return "", nil, err
	}
	events, err := c.CollectTurnEvents(ctx)
	return threadID, events, err
}

func (c *Client) StartThread(ctx context.Context) (string, error) {
	if !c.initialized {
		return "", fmt.Errorf("app server client is not initialized")
	}
	result, err := c.call(ctx, "thread/start", map[string]any{})
	if err != nil {
		return "", err
	}
	return nestedID(result, "thread")
}

func (c *Client) ResumeThread(ctx context.Context, threadID string) error {
	if !c.initialized {
		return fmt.Errorf("app server client is not initialized")
	}
	result, err := c.call(ctx, "thread/resume", map[string]any{"threadId": threadID})
	if err != nil {
		return err
	}
	returned, err := nestedID(result, "thread")
	if err != nil || returned != threadID {
		return fmt.Errorf("app server resume identity mismatch")
	}
	return nil
}

func (c *Client) StartTurn(ctx context.Context, threadID, prompt string) (string, error) {
	if !c.initialized {
		return "", fmt.Errorf("app server client is not initialized")
	}
	result, err := c.call(ctx, "turn/start", map[string]any{
		"threadId":       threadID,
		"input":          []map[string]string{{"type": "text", "text": prompt}},
		"approvalPolicy": "never",
	})
	if err != nil {
		return "", err
	}
	return nestedID(result, "turn")
}

func (c *Client) InterruptTurn(ctx context.Context, threadID, turnID string) error {
	if !c.initialized {
		return fmt.Errorf("app server client is not initialized")
	}
	_, err := c.call(ctx, "turn/interrupt", map[string]any{"threadId": threadID, "turnId": turnID})
	return err
}

func (c *Client) CollectTurnEvents(ctx context.Context) ([]Event, error) {
	events := append([]Event(nil), c.pending...)
	c.pending = nil
	// A terminal notification may precede its turn/start ACK. Return the
	// whole queued batch so the caller can reject contradictory terminals.
	for _, event := range events {
		if event.Method == "turn/completed" {
			return events, nil
		}
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !c.reader.Scan() {
			if err := c.reader.Err(); err != nil {
				return nil, fmt.Errorf("read app server event: %w", err)
			}
			return nil, io.EOF
		}
		var message wireMessage
		if err := decodeWireMessage(c.reader.Bytes(), &message); err != nil {
			return nil, fmt.Errorf("decode app server event: %w", err)
		}
		if message.Method == "" {
			continue
		}
		event := Event{Method: message.Method, Params: message.Params}
		events = append(events, event)
		if event.Method == "turn/completed" {
			return events, nil
		}
	}
}

func (c *Client) call(ctx context.Context, method string, params any) (map[string]json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	id := c.nextID
	c.nextID++
	if err := c.write(map[string]any{"id": id, "method": method, "params": params}); err != nil {
		return nil, err
	}
	for {
		if !c.reader.Scan() {
			if err := c.reader.Err(); err != nil {
				return nil, fmt.Errorf("read app server response: %w", err)
			}
			return nil, io.EOF
		}
		var message wireMessage
		if err := decodeWireMessage(c.reader.Bytes(), &message); err != nil {
			return nil, fmt.Errorf("decode app server response: %w", err)
		}
		if message.Method != "" {
			c.pending = append(c.pending, Event{Method: message.Method, Params: message.Params})
			continue
		}
		if message.ID != id {
			continue
		}
		if message.Error != nil {
			return nil, fmt.Errorf("app server %s: %s", method, message.Error.Message)
		}
		var result map[string]json.RawMessage
		if err := json.Unmarshal(message.Result, &result); err != nil || result == nil {
			return nil, fmt.Errorf("decode app server %s result: %w", method, err)
		}
		return result, nil
	}
}

func (c *Client) notify(method string, params any) error {
	return c.write(map[string]any{"method": method, "params": params})
}

func (c *Client) write(message any) error {
	encoded, err := json.Marshal(message)
	if err != nil {
		return fmt.Errorf("encode app server request: %w", err)
	}
	if _, err := fmt.Fprintf(c.writer, "%s\n", encoded); err != nil {
		return fmt.Errorf("write app server request: %w", err)
	}
	return nil
}

type wireMessage struct {
	ID     int             `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *wireError      `json:"error"`
}

type wireError struct {
	Message string `json:"message"`
}

func nestedID(result map[string]json.RawMessage, key string) (string, error) {
	var object map[string]json.RawMessage
	if json.Unmarshal(result[key], &object) != nil {
		return "", fmt.Errorf("invalid app server identity")
	}
	var id string
	if json.Unmarshal(object["id"], &id) != nil || id == "" {
		return "", fmt.Errorf("app server returned invalid identity")
	}
	return id, nil
}

func decodeWireMessage(raw []byte, message *wireMessage) error {
	invalid := fmt.Errorf("ambiguous or malformed app server message")
	if jsonstrict.Check(raw) != nil {
		return invalid
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return invalid
	}
	for key := range fields {
		for _, name := range []string{"id", "method", "params", "result", "error"} {
			if strings.EqualFold(key, name) && key != name {
				return invalid
			}
		}
	}
	if json.Unmarshal(raw, message) != nil {
		return invalid
	}
	_, method := fields["method"]
	_, id := fields["id"]
	_, result := fields["result"]
	_, failure := fields["error"]
	if method {
		if message.Method == "" || id || result || failure {
			return invalid
		}
	} else {
		if !id || message.ID <= 0 || result == failure || fields["params"] != nil {
			return invalid
		}
		if result {
			var object map[string]json.RawMessage
			if json.Unmarshal(message.Result, &object) != nil || object == nil {
				return invalid
			}
		} else if message.Error == nil {
			return invalid
		}
	}
	return nil
}
