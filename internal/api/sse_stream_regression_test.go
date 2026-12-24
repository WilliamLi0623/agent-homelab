package api

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// sseTestTimeout only bounds a broken stream; no test waits for it to pass.
const sseTestTimeout = 30 * time.Second

func newSSETestStore(t *testing.T) (*store.Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sse.sqlite")
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db, path
}

// newRetriedTask leaves a task whose first attempt failed and whose second
// attempt is active. It returns the task and both attempt identifiers.
func newRetriedTask(t *testing.T, db *store.Store, path string) (taskID, failedID, activeID string) {
	t.Helper()
	ctx := context.Background()
	task, _, err := db.CreateTask(ctx, domain.NewTask("task-sse-retry", "owner/repo", "main", "SSE retry", "idem-sse-retry"))
	if err != nil {
		t.Fatal(err)
	}
	_, first, err := db.StartAttempt(ctx, task.ID, "worker")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{"UPDATE task_attempts SET state = 'EXECUTION_FAILED' WHERE id = ?", []any{first.ID}},
		{"INSERT INTO task_events(id, task_id, attempt_id, event_type, payload_json, created_at) VALUES ('ev-attempt-failed', ?, ?, 'attempt.EXECUTION_FAILED', '{}', ?)", []any{task.ID, first.ID, now}},
		{"UPDATE tasks SET state = 'FAILED' WHERE id = ?", []any{task.ID}},
		{"INSERT INTO task_events(id, task_id, attempt_id, event_type, payload_json, created_at) VALUES ('ev-task-failed', ?, ?, 'task.FAILED', '{}', ?)", []any{task.ID, first.ID, now}},
	} {
		if _, err := raw.Exec(statement.query, statement.args...); err != nil {
			t.Fatalf("%s: %v", statement.query, err)
		}
	}
	_, second, err := db.RetryTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	return task.ID, first.ID, second.ID
}

func openTaskStream(t *testing.T, db *store.Store, path string) *bufio.Reader {
	t.Helper()
	server := httptest.NewServer(NewServer(db))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(context.Background(), sseTestTimeout)
	t.Cleanup(cancel)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatalf("open stream: %v", err)
	}
	t.Cleanup(func() { _ = response.Body.Close() })
	if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("stream = %d %q, want 200 text/event-stream", response.StatusCode, response.Header.Get("Content-Type"))
	}
	return bufio.NewReader(response.Body)
}

// readEventTypes returns the event types up to and including
// until; an empty until reads to a clean end of the stream.
func readEventTypes(t *testing.T, reader *bufio.Reader, until string) []string {
	t.Helper()
	var types []string
	for {
		line, err := reader.ReadString('\n')
		if errors.Is(err, io.EOF) && until == "" {
			return types
		}
		if err != nil {
			t.Fatalf("stream stopped (%v) after %v, want %q", err, types, until)
		}
		if name, ok := strings.CutPrefix(line, "event: "); ok {
			name = strings.TrimSpace(name)
			types = append(types, name)
			if name == until {
				return types
			}
		}
	}
}

func TestEventStreamContinuesPastHistoricalTerminalEvent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, path := newSSETestStore(t)
	taskID, _, activeID := newRetriedTask(t, db, path)
	stream := openTaskStream(t, db, "/v1/tasks/"+taskID+"/events/stream")

	replayed := readEventTypes(t, stream, "task.retry_requested")
	if !slices.Contains(replayed, "attempt.EXECUTION_FAILED") || !slices.Contains(replayed, "task.FAILED") {
		t.Fatalf("replayed events = %v, want the failed attempt's history", replayed)
	}
	readEventTypes(t, stream, "attempt.created")

	// Live events of the new attempt arrive in the same connection.
	if err := db.AppendAttemptEvent(ctx, activeID, "codex.event", "turn/started"); err != nil {
		t.Fatal(err)
	}
	if got := readEventTypes(t, stream, "codex.event"); len(got) != 1 {
		t.Fatalf("live events = %v, want only codex.event", got)
	}

	// The current terminal event still ends the stream.
	if _, err := db.CancelTask(ctx, taskID); err != nil {
		t.Fatal(err)
	}
	if got := readEventTypes(t, stream, ""); !slices.Equal(got, []string{"task.cancelled"}) {
		t.Fatalf("final events = %v, want only task.cancelled", got)
	}
}

// A late settlement of the superseded attempt can append a terminal event as
// the newest row while the retried task is still active.
func TestEventStreamStaysOpenWhenLastEventIsTerminalButTaskIsActive(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, path := newSSETestStore(t)
	taskID, failedID, activeID := newRetriedTask(t, db, path)
	if err := db.AppendAttemptEvent(ctx, failedID, "task.failed", "late settlement"); err != nil {
		t.Fatal(err)
	}
	stream := openTaskStream(t, db, "/v1/tasks/"+taskID+"/events/stream")
	readEventTypes(t, stream, "task.failed")
	if err := db.AppendAttemptEvent(ctx, activeID, "codex.event", "turn/started"); err != nil {
		t.Fatal(err)
	}
	readEventTypes(t, stream, "codex.event")
}

func TestEventStreamEndsAfterWholeHistoryOfTerminalTask(t *testing.T) {
	t.Parallel()
	db, path := newSSETestStore(t)
	taskID, _, _ := newRetriedTask(t, db, path)
	if _, err := db.CancelTask(context.Background(), taskID); err != nil {
		t.Fatal(err)
	}
	events, err := db.ListTaskEvents(context.Background(), taskID)
	if err != nil {
		t.Fatal(err)
	}
	want := make([]string, 0, len(events))
	for _, event := range events {
		want = append(want, event.Type)
	}
	stream := openTaskStream(t, db, "/v1/tasks/"+taskID+"/events/stream")
	if got := readEventTypes(t, stream, ""); !slices.Equal(got, want) {
		t.Fatalf("streamed events = %v, want %v", got, want)
	}
}

// streamAfter is openTaskStream resuming after the given event.
func streamAfter(t *testing.T, db *store.Store, taskID, after string) *bufio.Reader {
	t.Helper()
	return openTaskStream(t, db, "/v1/tasks/"+taskID+"/events/stream?after="+after)
}

// A release, a reconciliation or a user message can append events after the
// task ended. The stream delivers them and ends, wherever the client resumes.
func TestEventStreamEndsWhenTerminalTaskHasLaterEvents(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, path := newSSETestStore(t)
	taskID, _, activeID := newRetriedTask(t, db, path)
	if _, err := db.CancelTask(ctx, taskID); err != nil {
		t.Fatal(err)
	}
	if err := db.AppendAttemptEvent(ctx, activeID, "release.reconciled", "late release"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AppendUserMessage(ctx, taskID, "late message"); err != nil {
		t.Fatal(err)
	}
	events, err := db.ListTaskEvents(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	types := make([]string, 0, len(events))
	for _, event := range events {
		types = append(types, event.Type)
	}
	terminal := slices.Index(types, "task.cancelled")
	if terminal != len(types)-3 {
		t.Fatalf("events = %v, want task.cancelled followed by two events", types)
	}
	for _, test := range []struct {
		name string
		next int // index of the first event the client has not seen
	}{
		{"whole history", 0},
		{"terminal event unseen", terminal},
		{"terminal event seen", terminal + 1},
		{"every event seen", len(types)},
	} {
		t.Run(test.name, func(t *testing.T) {
			after := ""
			if test.next > 0 {
				after = events[test.next-1].ID
			}
			if got := readEventTypes(t, streamAfter(t, db, taskID, after), ""); !slices.Equal(got, types[test.next:]) {
				t.Fatalf("streamed events = %v, want %v", got, types[test.next:])
			}
		})
	}
}

// A retried task is active: a client that resumes on either side of the old
// terminal event keeps its stream until the new attempt ends the task.
func TestEventStreamOfRetriedTaskStaysOpenFromAnyCursor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, last := range []string{"attempt.EXECUTION_FAILED", "task.FAILED", "attempt.created"} {
		t.Run(last, func(t *testing.T) {
			t.Parallel()
			db, path := newSSETestStore(t)
			taskID, _, activeID := newRetriedTask(t, db, path)
			events, err := db.ListTaskEvents(ctx, taskID)
			if err != nil {
				t.Fatal(err)
			}
			after := ""
			for _, event := range events {
				if event.Type == last {
					after = event.ID
				}
			}
			stream := streamAfter(t, db, taskID, after)
			for range 2 {
				if err := db.AppendAttemptEvent(ctx, activeID, "codex.event", "turn/started"); err != nil {
					t.Fatal(err)
				}
				readEventTypes(t, stream, "codex.event")
			}
			if _, err := db.CancelTask(ctx, taskID); err != nil {
				t.Fatal(err)
			}
			if got := readEventTypes(t, stream, ""); !slices.Equal(got, []string{"task.cancelled"}) {
				t.Fatalf("final events = %v, want only task.cancelled", got)
			}
		})
	}
}

// One commit can end the task and append further events, so a live stream can
// receive the terminal event in the middle of a batch. task.legacy_closed is
// the only event of a task that a legacy settlement cancels.
func TestLiveEventStreamEndsWhenBatchHoldsTerminalEvent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, batch := range [][]string{
		{"task.cancelled", "release.reconciled", "task.message_received"},
		{"task.legacy_closed"},
	} {
		t.Run(batch[0], func(t *testing.T) {
			t.Parallel()
			db, path := newSSETestStore(t)
			taskID, _, _ := newRetriedTask(t, db, path)
			stream := openTaskStream(t, db, "/v1/tasks/"+taskID+"/events/stream")
			readEventTypes(t, stream, "task.retry_requested")
			readEventTypes(t, stream, "attempt.created")

			raw, err := sql.Open("sqlite", path+"?_pragma=busy_timeout%3d5000&_txlock=immediate")
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			tx, err := raw.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback() }()
			if _, err := tx.Exec("UPDATE tasks SET state = 'CANCELLED' WHERE id = ?", taskID); err != nil {
				t.Fatal(err)
			}
			for _, eventType := range batch {
				if _, err := tx.Exec("INSERT INTO task_events(id, task_id, event_type, payload_json, created_at) VALUES (?, ?, ?, '{}', ?)", "ev-"+eventType, taskID, eventType, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
					t.Fatal(err)
				}
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			if got := readEventTypes(t, stream, ""); !slices.Equal(got, batch) {
				t.Fatalf("final events = %v, want %v", got, batch)
			}
		})
	}
}

// firstFlushRecorder notes how much body had been written at the first flush.
type firstFlushRecorder struct {
	*httptest.ResponseRecorder
	flushed   bool
	bodyBytes int
}

func (r *firstFlushRecorder) Flush() {
	if !r.flushed {
		r.flushed = true
		r.bodyBytes = r.Body.Len()
	}
	r.ResponseRecorder.Flush()
}

func TestEventStreamFlushesHeadersBeforeAnyEvent(t *testing.T) {
	t.Parallel()
	server := newTestServer(t)
	taskID := createTestTask(t, server)
	if _, err := server.store.CancelTask(context.Background(), taskID); err != nil {
		t.Fatal(err)
	}
	recorder := &firstFlushRecorder{ResponseRecorder: httptest.NewRecorder()}
	server.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/tasks/"+taskID+"/events/stream", nil))
	if !recorder.flushed || recorder.bodyBytes != 0 {
		t.Fatalf("first flush: flushed=%t after %d body bytes, want the bare headers first", recorder.flushed, recorder.bodyBytes)
	}
	if recorder.Code != http.StatusOK || recorder.Header().Get("Content-Type") != "text/event-stream" {
		t.Fatalf("stream = %d %q", recorder.Code, recorder.Header().Get("Content-Type"))
	}
}

// A reconnect at the newest event has nothing to replay; the client must not
// wait for the heartbeat (here longer than the test bound) to see headers.
func TestEventStreamFlushesHeadersOnIdleReconnect(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, _ := newSSETestStore(t)
	task, _, err := db.CreateTask(ctx, domain.NewTask("task-sse-idle", "owner/repo", "main", "SSE idle", "idem-sse-idle"))
	if err != nil {
		t.Fatal(err)
	}
	events, err := db.ListTaskEvents(ctx, task.ID)
	if err != nil || len(events) == 0 {
		t.Fatalf("events = %v, %v", events, err)
	}
	handler := NewServer(db)
	handler.sseHeartbeat = time.Hour
	server := httptest.NewServer(handler)
	defer server.Close()
	streamCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(streamCtx, http.MethodGet, server.URL+"/v1/tasks/"+task.ID+"/events/stream?after="+events[len(events)-1].ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatalf("headers did not arrive on an idle stream: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("stream = %d %q", response.StatusCode, response.Header.Get("Content-Type"))
	}
}

// hookRecorder calls the test from inside the handler, so that a commit falls
// at an exact point of the stream loop instead of racing with it.
type hookRecorder struct {
	*httptest.ResponseRecorder
	onFlush func()
	onWrite func(body string)
}

func (r *hookRecorder) Flush() {
	r.ResponseRecorder.Flush()
	if r.onFlush != nil {
		r.onFlush()
	}
}

func (r *hookRecorder) Write(data []byte) (int, error) {
	n, err := r.ResponseRecorder.Write(data)
	if r.onWrite != nil {
		r.onWrite(r.Body.String())
	}
	return n, err
}

// serveTaskStream runs the handler until it ends the stream by itself or ctx is
// done, and returns the body. Its short heartbeat makes an idle poll visible.
func serveTaskStream(ctx context.Context, server *Server, taskID, after string, recorder *hookRecorder) string {
	server.sseHeartbeat = 10 * time.Millisecond
	recorder.ResponseRecorder = httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/v1/tasks/"+taskID+"/events/stream?after="+after, nil)
	server.ServeHTTP(recorder, request.WithContext(ctx))
	return recorder.Body.String()
}

func newestEventID(t *testing.T, db *store.Store, taskID string) string {
	t.Helper()
	events, err := db.ListTaskEvents(context.Background(), taskID)
	if err != nil || len(events) == 0 {
		t.Fatalf("events = %v, %v", events, err)
	}
	return events[len(events)-1].ID
}

// Two heartbeats prove that the stream outlived empty listings before the next
// event was appended.
func TestEventStreamOfActiveTaskStaysOpenWhileIdle(t *testing.T) {
	t.Parallel()
	db, path := newSSETestStore(t)
	taskID, _, activeID := newRetriedTask(t, db, path)
	ctx, cancel := context.WithTimeout(context.Background(), sseTestTimeout)
	defer cancel()
	appended, cancelled := false, false
	body := serveTaskStream(ctx, NewServer(db), taskID, newestEventID(t, db, taskID), &hookRecorder{onWrite: func(body string) {
		if !appended && strings.Count(body, ": ping\n") == 2 {
			appended = true
			if err := db.AppendAttemptEvent(ctx, activeID, "codex.event", "turn/started"); err != nil {
				t.Error(err)
			}
		}
		if !cancelled && strings.Contains(body, "event: codex.event\n") {
			cancelled = true
			if _, err := db.CancelTask(ctx, taskID); err != nil {
				t.Error(err)
			}
		}
	}})
	if ctx.Err() != nil || !cancelled || !strings.Contains(body, "event: task.cancelled\n") {
		t.Fatalf("stream (context error %v) = %q, want two heartbeats, codex.event, task.cancelled and the end", ctx.Err(), body)
	}
}

// The retry commits after the handler read the task as terminal and before its
// first listing, which then holds no terminal event.
func TestEventStreamStaysOpenWhenTaskIsRetriedAfterTerminalRead(t *testing.T) {
	t.Parallel()
	server := newTestServer(t)
	taskID := createTestTask(t, server)
	if _, err := server.store.CancelTask(context.Background(), taskID); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), sseTestTimeout)
	defer cancel()
	retried, idle := false, false
	body := serveTaskStream(ctx, server, taskID, newestEventID(t, server.store, taskID), &hookRecorder{
		onFlush: func() {
			if retried {
				return
			}
			retried = true
			if _, _, err := server.store.RetryTask(ctx, taskID); err != nil {
				t.Error(err)
			}
		},
		onWrite: func(body string) {
			if strings.Count(body, ": ping\n") == 2 {
				idle = true
				cancel() // the client leaves; the server must not have ended first
			}
		},
	})
	if !idle || !strings.Contains(body, "event: attempt.created\n") {
		t.Fatalf("stream = %q, want the retry's events and an open idle stream", body)
	}
}

// An event committed while the replay of a terminal task is being written is
// not in the current listing, so the stream lists again before it ends.
func TestEventStreamOfTerminalTaskDeliversEventCommittedDuringReplay(t *testing.T) {
	t.Parallel()
	server := newTestServer(t)
	taskID := createTestTask(t, server)
	if _, err := server.store.CancelTask(context.Background(), taskID); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), sseTestTimeout)
	defer cancel()
	appended := false
	body := serveTaskStream(ctx, server, taskID, "", &hookRecorder{onWrite: func(string) {
		if appended {
			return
		}
		appended = true
		if _, err := server.store.AppendUserMessage(ctx, taskID, "late message"); err != nil {
			t.Error(err)
		}
	}})
	if ctx.Err() != nil || strings.Count(body, "event: task.message_received\n") != 1 {
		t.Fatalf("stream (context error %v) = %q, want the late message once and the end", ctx.Err(), body)
	}
}
