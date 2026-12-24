package agentd

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
)

const completedTurnLine = `{"method":"turn/completed","params":{"threadId":"thr-1","turn":{"id":"turn-1","status":"completed"}}}` + "\n"

// itemLine returns an item/completed notification of exactly size bytes,
// newline included.
func itemLine(t *testing.T, size int) string {
	t.Helper()
	const head, tail = `{"method":"item/completed","params":{"output":"`, `"}}` + "\n"
	fill := size - len(head) - len(tail)
	if fill < 0 {
		t.Fatalf("line size %d is too small", size)
	}
	return head + strings.Repeat("x", fill) + tail
}

func requireItemThenCompletion(t *testing.T, events []Event, size int) {
	t.Helper()
	if len(events) != 2 || events[0].Method != "item/completed" || events[1].Method != "turn/completed" {
		t.Fatalf("got %d events, want item/completed then turn/completed", len(events))
	}
	var params struct {
		Output string `json:"output"`
	}
	if err := json.Unmarshal(events[0].Params, &params); err != nil {
		t.Fatalf("decode item params: %v", err)
	}
	want := strings.Count(itemLine(t, size), "x")
	if len(params.Output) != want {
		t.Fatalf("item output length = %d, want %d (line truncated)", len(params.Output), want)
	}
}

func TestClientAcceptsLargeJSONLLines(t *testing.T) {
	for name, size := range map[string]int{
		"over 64 KiB":     200 << 10,
		"exactly the cap": maxLineBytes,
	} {
		t.Run("turn events/"+name, func(t *testing.T) {
			client := NewClient(strings.NewReader(itemLine(t, size)+completedTurnLine), io.Discard)
			events, err := client.CollectTurnEvents(context.Background())
			if err != nil {
				t.Fatalf("CollectTurnEvents() error = %v", err)
			}
			requireItemThenCompletion(t, events, size)
		})
		t.Run("notification during call/"+name, func(t *testing.T) {
			input := `{"id":1,"result":{}}` + "\n" + itemLine(t, size) +
				`{"id":2,"result":{"turn":{"id":"turn-1"}}}` + "\n" + completedTurnLine
			client := NewClient(strings.NewReader(input), io.Discard)
			if err := client.Initialize(context.Background()); err != nil {
				t.Fatalf("Initialize() error = %v", err)
			}
			if turn, err := client.StartTurn(context.Background(), "thr-1", "go"); err != nil || turn != "turn-1" {
				t.Fatalf("StartTurn() = %q, %v", turn, err)
			}
			events, err := client.CollectTurnEvents(context.Background())
			if err != nil {
				t.Fatalf("CollectTurnEvents() error = %v", err)
			}
			requireItemThenCompletion(t, events, size)
		})
	}
	t.Run("call result over 64 KiB", func(t *testing.T) {
		input := `{"id":1,"result":{}}` + "\n" +
			`{"id":2,"result":{"thread":{"id":"thr-1","history":"` + strings.Repeat("x", 200<<10) + `"}}}` + "\n"
		client := NewClient(strings.NewReader(input), io.Discard)
		if err := client.Initialize(context.Background()); err != nil {
			t.Fatalf("Initialize() error = %v", err)
		}
		if err := client.ResumeThread(context.Background(), "thr-1"); err != nil {
			t.Fatalf("ResumeThread() error = %v", err)
		}
	})
}

// unendingLine is a child that never finishes its line. It stops with a
// distinct error well past the cap, so a missing bound fails the test instead
// of exhausting memory.
type unendingLine struct{ read int }

var errUnbounded = errors.New("client read far past the line cap")

func (r *unendingLine) Read(p []byte) (int, error) {
	if r.read > 4*maxLineBytes {
		return 0, errUnbounded
	}
	for i := range p {
		p[i] = 'x'
	}
	r.read += len(p)
	return len(p), nil
}

func TestClientRejectsLinesOverCap(t *testing.T) {
	collect := func(c *Client) error {
		events, err := c.CollectTurnEvents(context.Background())
		if err != nil && events != nil {
			t.Errorf("CollectTurnEvents() returned %d events with an error", len(events))
		}
		return err
	}
	call := func(c *Client) error {
		c.initialized = true
		return c.ResumeThread(context.Background(), "thr-1")
	}
	for name, read := range map[string]func(*Client) error{"turn events": collect, "call": call} {
		t.Run(name+"/one byte over", func(t *testing.T) {
			// Valid lines follow the oversized one: the client must not skip
			// it and settle on them, now or on a later read.
			input := itemLine(t, maxLineBytes+1) + `{"id":1,"result":{"thread":{"id":"thr-1"}}}` + "\n" +
				`{"id":2,"result":{"thread":{"id":"thr-1"}}}` + "\n" + completedTurnLine
			client := NewClient(strings.NewReader(input), io.Discard)
			if err := read(client); !errors.Is(err, bufio.ErrTooLong) {
				t.Fatalf("error = %v, want bufio.ErrTooLong", err)
			}
			if err := read(client); err == nil {
				t.Fatal("a read after the oversized line succeeded")
			}
		})
		t.Run(name+"/unending", func(t *testing.T) {
			source := &unendingLine{}
			var output bytes.Buffer
			if err := read(NewClient(source, &output)); !errors.Is(err, bufio.ErrTooLong) {
				t.Fatalf("error = %v, want bufio.ErrTooLong", err)
			}
			if source.read > maxLineBytes {
				t.Fatalf("client buffered %d bytes, cap is %d", source.read, maxLineBytes)
			}
		})
	}
}
