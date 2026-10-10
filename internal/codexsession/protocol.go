package codexsession

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxProtocolLineBytes = 8 << 20
	eventQueueSize       = 256
	requestQueueSize     = 32
	// writeInterruptGrace is how long a write that outlived its context may
	// still complete before the stream is abandoned.
	writeInterruptGrace = 50 * time.Millisecond
)

var ErrProtocolClosed = errors.New("App Server protocol client closed")

// Event is a server notification that does not require a JSON-RPC response.
type Event struct {
	Method string
	Params json.RawMessage
}

// ServerRequest is a server-initiated JSON-RPC request. The caller must answer
// it explicitly with Respond; this client never auto-approves a request.
type ServerRequest struct {
	ID     json.RawMessage
	Method string
	Params json.RawMessage
}

// ProtocolRPCError intentionally omits provider-supplied error text, which may
// contain sensitive request details. Callers can classify the numeric code.
type ProtocolRPCError struct {
	Method string
	Code   int
}

func (e *ProtocolRPCError) Error() string {
	return fmt.Sprintf("App Server RPC %s failed with code %d", e.Method, e.Code)
}

type callResult struct {
	result json.RawMessage
	err    error
}

type rpcMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code int `json:"code"`
	} `json:"error"`
}

type rpcCall struct {
	method string
	result chan callResult
}

// ProtocolClient multiplexes concurrent JSON-RPC calls over one App Server
// stdio stream and dispatches notifications and server requests from one
// reader goroutine.
type ProtocolClient struct {
	reader io.ReadCloser
	writer io.Writer

	// writeSem admits one writer at a time. It is a channel, not a mutex, so a
	// caller queued behind a stalled writer still honors its own deadline.
	writeSem    chan struct{}
	mu          sync.Mutex
	pending     map[string]rpcCall
	nextID      atomic.Uint64
	closed      bool
	closeOnce   sync.Once
	started     sync.Once
	startedFlag atomic.Bool
	startErr    error
	err         error
	abortErr    error
	done        chan struct{}
	events      chan Event
	requests    chan ServerRequest
}

func NewProtocolClient(reader io.ReadCloser, writer io.Writer) *ProtocolClient {
	return &ProtocolClient{
		reader:   reader,
		writer:   writer,
		pending:  make(map[string]rpcCall),
		writeSem: make(chan struct{}, 1),
		done:     make(chan struct{}),
		events:   make(chan Event, eventQueueSize),
		requests: make(chan ServerRequest, requestQueueSize),
	}
}

func (c *ProtocolClient) Start() error {
	c.started.Do(func() {
		c.mu.Lock()
		closed := c.closed
		c.mu.Unlock()
		if closed {
			c.startErr = ErrProtocolClosed
			return
		}
		c.startedFlag.Store(true)
		go c.readLoop()
	})
	return c.startErr
}

func (c *ProtocolClient) Events() <-chan Event { return c.events }

func (c *ProtocolClient) ServerRequests() <-chan ServerRequest { return c.requests }

func (c *ProtocolClient) Done() <-chan struct{} { return c.done }

func (c *ProtocolClient) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *ProtocolClient) Call(ctx context.Context, method string, params, result any) error {
	if err := c.Start(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if method == "" {
		return errors.New("App Server RPC method is required")
	}
	id := c.nextID.Add(1)
	idRaw, _ := json.Marshal(id)
	key := string(idRaw)
	call := rpcCall{method: method, result: make(chan callResult, 1)}
	c.mu.Lock()
	if c.closed {
		err := c.err
		if err == nil {
			err = ErrProtocolClosed
		}
		c.mu.Unlock()
		return err
	}
	c.pending[key] = call
	c.mu.Unlock()

	request := struct {
		ID     uint64 `json:"id"`
		Method string `json:"method"`
		Params any    `json:"params"`
	}{ID: id, Method: method, Params: params}
	if err := c.writeJSON(ctx, request); err != nil {
		c.removePending(key)
		return fmt.Errorf("write App Server RPC %s: %w", method, err)
	}

	decodeResponse := func(response callResult) error {
		if response.err != nil {
			return response.err
		}
		if result == nil || len(response.result) == 0 || string(response.result) == "null" {
			return nil
		}
		if err := json.Unmarshal(response.result, result); err != nil {
			return fmt.Errorf("decode App Server RPC %s result: %w", method, err)
		}
		return nil
	}

	select {
	case response := <-call.result:
		return decodeResponse(response)
	case <-ctx.Done():
		c.removePending(key)
		return ctx.Err()
	case <-c.done:
		// readLoop may have delivered the final response and then observed EOF
		// before this select runs. Prefer that already-buffered response over
		// the closed stream notification.
		select {
		case response := <-call.result:
			return decodeResponse(response)
		default:
		}
		c.removePending(key)
		if err := c.Err(); err != nil {
			return err
		}
		return ErrProtocolClosed
	}
}

func (c *ProtocolClient) Notify(ctx context.Context, method string, params any) error {
	if err := c.Start(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if method == "" {
		return errors.New("App Server notification method is required")
	}
	return c.writeJSON(ctx, struct {
		Method string `json:"method"`
		Params any    `json:"params"`
	}{Method: method, Params: params})
}

func (c *ProtocolClient) Respond(ctx context.Context, id json.RawMessage, result any) error {
	if err := c.Start(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(id) == 0 || !json.Valid(id) || string(id) == "null" {
		return errors.New("App Server server-request ID is invalid")
	}
	return c.writeJSON(ctx, struct {
		ID     json.RawMessage `json:"id"`
		Result any             `json:"result"`
	}{ID: id, Result: result})
}

// RespondError explicitly rejects a server-initiated request. It is used for
// approval request shapes the UI cannot safely represent; it never grants
// permissions or executes a command.
func (c *ProtocolClient) RespondError(ctx context.Context, id json.RawMessage, code int, message string) error {
	if err := c.Start(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(id) == 0 || !json.Valid(id) || string(id) == "null" {
		return errors.New("App Server server-request ID is invalid")
	}
	if code == 0 || message == "" {
		return errors.New("App Server rejection requires an error code and message")
	}
	return c.writeJSON(ctx, struct {
		ID    json.RawMessage `json:"id"`
		Error struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}{ID: id, Error: struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}{Code: code, Message: message}})
}

func (c *ProtocolClient) Close() error {
	c.closeOnce.Do(func() {
		c.mu.Lock()
		c.closed = true
		c.mu.Unlock()
		_ = c.reader.Close()
	})
	if c.startedFlag.Load() {
		<-c.done
	}
	return nil
}

func (c *ProtocolClient) readLoop() {
	var terminalErr error
	defer func() {
		c.mu.Lock()
		if c.abortErr != nil {
			terminalErr = c.abortErr
		}
		if terminalErr == nil {
			terminalErr = io.EOF
		}
		c.closed = true
		c.err = terminalErr
		for key, pending := range c.pending {
			pending.result <- callResult{err: terminalErr}
			delete(c.pending, key)
		}
		close(c.events)
		close(c.requests)
		close(c.done)
		c.mu.Unlock()
	}()

	scanner := bufio.NewScanner(c.reader)
	scanner.Buffer(make([]byte, 64*1024), maxProtocolLineBytes)
	for scanner.Scan() {
		var message rpcMessage
		if err := json.Unmarshal(scanner.Bytes(), &message); err != nil {
			terminalErr = fmt.Errorf("decode App Server JSON-RPC message: %w", err)
			return
		}
		if message.Method != "" {
			if len(message.ID) != 0 && string(message.ID) != "null" {
				request := ServerRequest{ID: append(json.RawMessage(nil), message.ID...), Method: message.Method, Params: message.Params}
				select {
				case c.requests <- request:
				default:
					terminalErr = errors.New("App Server request queue is full")
					return
				}
			} else {
				event := Event{Method: message.Method, Params: message.Params}
				select {
				case c.events <- event:
				default:
					terminalErr = errors.New("App Server event queue is full")
					return
				}
			}
			continue
		}
		if len(message.ID) == 0 || !json.Valid(message.ID) {
			terminalErr = errors.New("App Server JSON-RPC message has neither a method nor a valid ID")
			return
		}
		key := string(message.ID)
		c.mu.Lock()
		pending, ok := c.pending[key]
		if ok {
			delete(c.pending, key)
		}
		c.mu.Unlock()
		if !ok {
			continue
		}
		if message.Error != nil {
			pending.result <- callResult{err: &ProtocolRPCError{Method: pending.method, Code: message.Error.Code}}
			continue
		}
		pending.result <- callResult{result: message.Result}
	}
	if err := scanner.Err(); err != nil {
		terminalErr = fmt.Errorf("read App Server JSON-RPC stream: %w", err)
	}
}

// writeJSON sends one message. Both the admission to write and the write
// itself honor ctx: an App Server that stops draining stdin must not hold a
// caller, or every later writer, past its deadline. A write interrupted by ctx
// may have delivered all, part or none of the line, so the stream is abandoned
// and the request outcome stays ambiguous; callers must not replay it.
func (c *ProtocolClient) writeJSON(ctx context.Context, value any) error {
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("encode App Server JSON-RPC message: %w", err)
	}
	select {
	case c.writeSem <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	case <-c.done:
		return c.closedError()
	}
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		<-c.writeSem
		return c.closedError()
	}
	written := make(chan error, 1)
	go func() {
		_, err := c.writer.Write(append(encoded, '\n'))
		<-c.writeSem
		written <- err
	}()
	finish := func(err error) error {
		if err != nil {
			return fmt.Errorf("write App Server JSON-RPC stream: %w", err)
		}
		return nil
	}
	select {
	case err := <-written:
		return finish(err)
	case <-ctx.Done():
		// A write that finishes just as ctx ends has delivered the request
		// to a healthy stream; give it a moment so a cancellation racing a
		// completed write does not poison the stream.
		grace := time.NewTimer(writeInterruptGrace)
		defer grace.Stop()
		select {
		case err := <-written:
			return finish(err)
		case <-grace.C:
		}
		c.abandon(ctx.Err())
		return ctx.Err()
	}
}

func (c *ProtocolClient) closedError() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return c.err
	}
	return ErrProtocolClosed
}

// abandon tears the stream down after an interrupted write. Closing the
// transport also releases the blocked write goroutine and fails every other
// pending call with the abandonment error.
func (c *ProtocolClient) abandon(cause error) {
	c.mu.Lock()
	if c.abortErr == nil {
		c.abortErr = fmt.Errorf("App Server stream abandoned after an interrupted write: %w", cause)
	}
	c.closed = true
	c.mu.Unlock()
	_ = c.reader.Close()
	if closer, ok := c.writer.(io.Closer); ok {
		_ = closer.Close()
	}
}

func (c *ProtocolClient) removePending(key string) {
	c.mu.Lock()
	delete(c.pending, key)
	c.mu.Unlock()
}
