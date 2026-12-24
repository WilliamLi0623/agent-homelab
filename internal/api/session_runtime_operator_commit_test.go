package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// commitBoundaryContext ends with cause between the last statement of
// store.CreateSession and its commit. The store's connection wrapper asks a
// context for Err after each statement returned from the driver; on the second
// (and last) statement of CreateSession this context ends itself and holds the
// caller until database/sql has marked the transaction as rolled back.
type commitBoundaryContext struct {
	context.Context
	cause error
	done  chan struct{}

	mu         sync.Mutex
	err        error
	statements int
	timedOut   bool
}

func newCommitBoundaryContext(cause error) *commitBoundaryContext {
	return &commitBoundaryContext{Context: context.Background(), cause: cause, done: make(chan struct{})}
}

func (c *commitBoundaryContext) Done() <-chan struct{} { return c.done }

func (c *commitBoundaryContext) Err() error {
	c.mu.Lock()
	if c.err != nil || !insideCreateSessionStatement() {
		defer c.mu.Unlock()
		return c.err
	}
	c.statements++
	if c.statements != 2 {
		c.mu.Unlock()
		return nil
	}
	c.err = c.cause
	close(c.done)
	c.mu.Unlock()
	if !awaitRollbackAfterContextEnd() {
		c.mu.Lock()
		c.timedOut = true
		c.mu.Unlock()
	}
	return c.cause
}

// insideCreateSessionStatement reports whether the caller is the connection
// wrapper's check after a statement of store.CreateSession.
func insideCreateSessionStatement() bool {
	pcs := make([]uintptr, 32)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(3, pcs)])
	var observed, executed, created bool
	for {
		frame, more := frames.Next()
		observed = observed || strings.HasSuffix(frame.Function, "store.(*poolConn).observe")
		executed = executed || strings.HasSuffix(frame.Function, "store.(*poolConn).ExecContext")
		created = created || strings.HasSuffix(frame.Function, "store.(*Store).CreateSession")
		if !more {
			return observed && executed && created
		}
	}
}

// awaitRollbackAfterContextEnd waits until the goroutine that database/sql runs
// per transaction (Tx.awaitDone) is inside Tx.rollback and locking Tx.closemu.
// The transaction is marked done before that lock, and the lock cannot be taken
// while the statement is still running, so the goroutine stays there until the
// caller returns. The goroutine dump is the only outside view of that state. It
// matches any Lock method because the type of closemu depends on the Go version
// (sync.RWMutex or closingMutex); rollback takes no lock before that one.
func awaitRollbackAfterContextEnd() bool {
	stacks := make([]byte, 4<<20)
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		for _, stack := range strings.Split(string(stacks[:runtime.Stack(stacks, true)]), "\n\n") {
			if strings.Contains(stack, "sql.(*Tx).awaitDone") && strings.Contains(stack, "sql.(*Tx).rollback") && strings.Contains(stack, ").Lock(") {
				return true
			}
		}
	}
	return false
}

// The test is not parallel: the goroutine dump must show only its transaction.
func TestSessionRuntimeOperatorContextEndAtSessionCommitIsRetryable(t *testing.T) {
	for _, cause := range []error{context.DeadlineExceeded, context.Canceled} {
		t.Run(cause.Error(), func(t *testing.T) {
			fake := &operatorFakeRuntime{}
			server, database := newSessionOperatorServer(t, fake)
			ctx := newCommitBoundaryContext(cause)
			// The same two calls as createSessionRuntime, whose own context
			// cannot be ended at a chosen point.
			opErr := server.ensureOperatorSessionEpoch(ctx, sessionRuntimeCreateRequest{SessionID: "session-a", EpochID: "epoch-a", BindingID: "binding-a", Generation: "gen-1", Title: "Operator acceptance", Backend: "codex-a", IdentityID: "identity-a"})
			if ctx.timedOut {
				t.Fatal("database/sql was not seen rolling the transaction back")
			}
			if opErr == nil || !strings.HasPrefix(opErr.Error(), "commit session creation: ") {
				t.Fatalf("Session creation error = %v, want one from its commit", opErr)
			}
			recorder := httptest.NewRecorder()
			server.writeSessionRuntimeResult(ctx, recorder, "session-a", "epoch-a", "create", opErr)
			requireOperatorError(t, recorder, http.StatusServiceUnavailable, "retryable")

			if _, err := database.GetSession(context.Background(), "session-a"); !errors.Is(err, store.ErrSessionNotFound) {
				t.Fatalf("GetSession() error = %v, want ErrSessionNotFound", err)
			}
			if _, err := database.GetSessionRuntimeBinding(context.Background(), "session-a", "epoch-a"); !errors.Is(err, store.ErrSessionRuntimeBindingNotFound) {
				t.Fatalf("GetSessionRuntimeBinding() error = %v, want ErrSessionRuntimeBindingNotFound", err)
			}
			if fake.count("clone") != 0 {
				t.Fatalf("clone calls = %d, want 0", fake.count("clone"))
			}
		})
	}
}

func TestSessionRuntimeOperatorTxDoneWithLiveContextIsInternalError(t *testing.T) {
	server, _ := newSessionOperatorServer(t, &operatorFakeRuntime{})
	recorder := httptest.NewRecorder()
	server.writeSessionRuntimeResult(context.Background(), recorder, "session-a", "epoch-a", "create", fmt.Errorf("commit session creation: %w", sql.ErrTxDone))
	requireOperatorError(t, recorder, http.StatusInternalServerError, "internal_error")
}

func requireOperatorError(t *testing.T, recorder *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if recorder.Code != status || body["error"] != code || body["runtime"] != nil {
		t.Fatalf("response = %d %v, want %d %s without a runtime", recorder.Code, body, status, code)
	}
}
