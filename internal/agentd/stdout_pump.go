package agentd

import (
	"io"
	"os"
	"sync"
)

// stdoutPumpLimit bounds how much child output is buffered in memory. Beyond it
// the pump stops reading and the operating system pipe applies backpressure.
const stdoutPumpLimit = 1 << 20

// stdoutPump moves the child's stdout from an owned OS pipe into an in-memory
// buffer that the client reads from. It exists because exec.Cmd.Wait closes a
// StdoutPipe as soon as the child exits (losing a final response that is not
// read yet), while an owned pipe read directly cannot be unblocked when a
// descendant still holds the write end after the child is killed. With the
// pump, a normal exit leaves buffered output readable until EOF, and shutdown
// unblocks a pending read at any time.
type stdoutPump struct {
	file *os.File
	done chan struct{} // closed when the pump goroutine has exited

	mu      sync.Mutex
	cond    *sync.Cond
	buf     []byte
	eof     bool // no more data will be added
	closed  bool // shutdown requested
	reading bool // pump goroutine is blocked in file.Read
	once    sync.Once
}

func newStdoutPump(file *os.File) *stdoutPump {
	p := &stdoutPump{file: file, done: make(chan struct{})}
	p.cond = sync.NewCond(&p.mu)
	go p.run()
	return p
}

func (p *stdoutPump) run() {
	defer close(p.done)
	defer func() {
		p.mu.Lock()
		p.eof = true
		p.cond.Broadcast()
		p.mu.Unlock()
	}()
	chunk := make([]byte, 32*1024)
	for {
		p.mu.Lock()
		for len(p.buf) >= stdoutPumpLimit && !p.closed {
			p.cond.Wait()
		}
		if p.closed {
			p.mu.Unlock()
			return
		}
		p.reading = true
		p.mu.Unlock()

		n, err := p.file.Read(chunk)

		p.mu.Lock()
		p.reading = false
		p.buf = append(p.buf, chunk[:n]...)
		p.cond.Broadcast()
		p.mu.Unlock()
		if err != nil {
			return
		}
	}
}

// Read returns buffered output first, then io.EOF once the child's stdout has
// ended or os.ErrClosed after shutdown. It blocks only while no output is
// buffered and neither has happened.
func (p *stdoutPump) Read(out []byte) (int, error) {
	if len(out) == 0 {
		return 0, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for len(p.buf) == 0 && !p.eof && !p.closed {
		p.cond.Wait()
	}
	if len(p.buf) > 0 {
		n := copy(out, p.buf)
		p.buf = p.buf[n:]
		if len(p.buf) == 0 {
			p.buf = nil
		}
		p.cond.Broadcast()
		return n, nil
	}
	if p.closed {
		return 0, os.ErrClosed
	}
	return 0, io.EOF
}

// Close shuts the pump down: pending and later reads stop waiting and the pipe
// is released. It is idempotent and safe to call concurrently with Read.
func (p *stdoutPump) Close() error {
	p.once.Do(func() {
		p.mu.Lock()
		p.closed = true
		p.cond.Broadcast()
		p.mu.Unlock()
		_ = p.file.Close()
	})
	return nil
}

// idle reports whether the pump is waiting for the child to write more, as
// opposed to holding unread data back because the buffer is full.
func (p *stdoutPump) idle() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.reading
}
