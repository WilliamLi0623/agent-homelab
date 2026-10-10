package agentd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

var ErrMissingCodexHome = errors.New("agentd requires an explicit attempt-specific CODEX_HOME")

// Process owns one App Server stdio child. It deliberately starts the official
// `codex app-server --listen stdio://` command supplied by its caller; agentd
// does not implement a replacement coding runtime.
type Process struct {
	Client *Client
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *stdoutPump
	done   chan struct{}
	mu     sync.Mutex
	wait   error
}

func StartProcess(ctx context.Context, executable string, arguments, environment []string) (*Process, error) {
	cmd := exec.CommandContext(ctx, executable, arguments...)
	cmd.Env = append(os.Environ(), environment...)
	return startProcessCommand(ctx, cmd, environment)
}

// StartIsolatedProcess launches a child with exactly the supplied environment
// instead of implicitly inheriting potentially sensitive parent variables.
func StartIsolatedProcess(ctx context.Context, executable string, arguments, environment []string) (*Process, error) {
	cmd := exec.CommandContext(ctx, executable, arguments...)
	cmd.Env = append([]string(nil), environment...)
	return startProcessCommand(ctx, cmd, environment)
}

func startProcessCommand(ctx context.Context, cmd *exec.Cmd, environment []string) (*Process, error) {
	if workspace := environmentValue(environment, "CODEX_WORKSPACE"); workspace != "" {
		cmd.Dir = workspace
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("open App Server stdin: %w", err)
	}
	// Use our own pipe instead of cmd.StdoutPipe: Wait closes a StdoutPipe read
	// end as soon as the child exits, which would discard a final response that
	// the child wrote just before exiting but the client has not read yet.
	stdoutReader, stdoutWriter, err := os.Pipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("open App Server stdout: %w", err)
	}
	cmd.Stdout = stdoutWriter
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdoutReader.Close()
		_ = stdoutWriter.Close()
		return nil, fmt.Errorf("start App Server: %w", err)
	}
	_ = stdoutWriter.Close()
	stdout := newStdoutPump(stdoutReader)
	process := &Process{Client: NewClient(stdout, stdin), cmd: cmd, stdin: stdin, stdout: stdout, done: make(chan struct{})}
	go func() {
		err := cmd.Wait()
		process.mu.Lock()
		process.wait = err
		process.mu.Unlock()
		close(process.done)
	}()
	go process.releaseStdout(ctx, stdout)
	return process, nil
}

func StartCodexAppServer(ctx context.Context, executable string, environment []string) (*Process, error) {
	if !hasEnvironmentVariable(environment, "CODEX_HOME") {
		return nil, ErrMissingCodexHome
	}
	return StartProcess(ctx, executable, []string{"app-server", "--listen", "stdio://"}, environment)
}

// StartIsolatedCodexAppServer requires explicit CODEX_HOME and does not pass
// unrelated parent environment variables to the App Server child.
func StartIsolatedCodexAppServer(ctx context.Context, executable string, environment []string) (*Process, error) {
	if !hasEnvironmentVariable(environment, "CODEX_HOME") {
		return nil, ErrMissingCodexHome
	}
	return StartIsolatedProcess(ctx, executable, []string{"app-server", "--listen", "stdio://"}, environment)
}

func hasEnvironmentVariable(environment []string, name string) bool {
	prefix := name + "="
	for _, entry := range environment {
		if len(entry) > len(prefix) && entry[:len(prefix)] == prefix {
			return true
		}
	}
	return false
}

func environmentValue(environment []string, name string) string {
	prefix := name + "="
	for _, entry := range environment {
		if strings.HasPrefix(entry, prefix) {
			return strings.TrimPrefix(entry, prefix)
		}
	}
	return ""
}

// stdoutDrainGrace bounds how long output may stay open after the child has
// exited. Normally EOF follows immediately; the bound only matters when a
// descendant inherited stdout and keeps the pipe open.
var stdoutDrainGrace = 2 * time.Second

// releaseStdout unblocks a pending read once the process can no longer answer.
// Cancellation releases it immediately. After a normal exit, buffered output
// stays readable until EOF; if a descendant keeps the pipe open, the read side
// is released once the pump has been idle for a grace period.
func (p *Process) releaseStdout(ctx context.Context, stdout *stdoutPump) {
	select {
	case <-ctx.Done():
		_ = stdout.Close()
		return
	case <-p.done:
	}
	for {
		select {
		case <-stdout.done:
			return
		case <-ctx.Done():
			_ = stdout.Close()
			return
		case <-time.After(stdoutDrainGrace):
			if stdout.idle() {
				_ = stdout.Close()
				return
			}
		}
	}
}

func (p *Process) Done() <-chan struct{} {
	return p.done
}

// AppServerStdio exposes the process-owned JSONL transport for clients that
// need the full App Server protocol. A caller must use exactly one reader for
// the returned stream and must not use Process.Client concurrently.
func (p *Process) AppServerStdio() (io.ReadCloser, io.Writer) {
	return p.stdout, p.stdin
}

func (p *Process) Close() error {
	_ = p.stdin.Close()
	if p.cmd.Process != nil {
		if err := p.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			return fmt.Errorf("stop App Server: %w", err)
		}
	}
	<-p.done
	_ = p.stdout.Close()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.wait != nil {
		if _, ok := p.wait.(*exec.ExitError); ok {
			return nil
		}
		return p.wait
	}
	return nil
}
