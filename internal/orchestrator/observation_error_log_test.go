package orchestrator

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

type observationLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *observationLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *observationLog) lines(needle string) (out []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, line := range strings.Split(l.buf.String(), "\n") {
		if strings.Contains(line, needle) {
			out = append(out, line)
		}
	}
	return out
}

func captureObservationLog(t *testing.T) *observationLog {
	t.Helper()
	logs, previous := &observationLog{}, log.Writer()
	log.SetOutput(logs)
	t.Cleanup(func() { log.SetOutput(previous) })
	return logs
}

type countingObserver struct {
	observingResults
	observe func() (k3s.Job, error)
	passes  chan struct{}
}

func (o countingObserver) Observe(context.Context, string) (k3s.Job, error) {
	o.passes <- struct{}{}
	return o.observe()
}

// runPasses runs the loop until the observer or worker was called n times,
// then stops it. The signal of call n proves that n-1 passes were complete.
func runPasses(t *testing.T, loop *ObservationLoop, passes chan struct{}, n int) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- loop.Run(ctx, time.Millisecond) }()
	for i := 0; i < n; i++ {
		select {
		case <-passes:
		case err := <-done:
			t.Fatalf("Run() stopped early: %v", err)
		case <-time.After(60 * time.Second):
			t.Fatal("observation loop stalled")
		}
	}
	cancel()
	for {
		select {
		case <-passes:
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("Run() = %v", err)
			}
			return
		}
	}
}

// Not parallel: it captures the process-wide log output.
func TestObservationRunLogsAttemptErrorsOnce(t *testing.T) {
	logs := captureObservationLog(t)
	database, task, attempt := resultConsumerFixture(t)
	if _, _, err := database.EnsureAttemptExecutionSpec(context.Background(), store.AttemptExecutionSpec{TaskID: task.ID, AttemptID: attempt.ID, Branch: "refs/heads/codex/task/attempt", ValidationCommand: []string{"go", "test"}}); err != nil {
		t.Fatal(err)
	}
	passes := make(chan struct{})
	observer := countingObserver{passes: passes, observe: func() (k3s.Job, error) { return k3s.Job{}, k3s.ErrUnknownUnresolved }}
	runPasses(t, NewObservationLoop(database, NewLegacyResultConsumer(database, observer, &releaseCapacity{})), passes, 5)
	if got := logs.lines(attempt.ID); len(got) != 1 || !strings.Contains(got[0], k3s.ErrUnknownUnresolved.Error()) {
		t.Fatalf("log lines naming the stuck attempt = %q, want exactly one with the reason", got)
	}
}

type failingMaintenanceWorker struct {
	passes chan struct{}
	seen   store.ExecutionMaintenance
}

func (w *failingMaintenanceWorker) ReconcileMaintenance(_ context.Context, m store.ExecutionMaintenance) error {
	w.seen = m
	w.passes <- struct{}{}
	return k3s.ErrUnknown
}

// Not parallel: it captures the process-wide log output.
func TestObservationRunLogsMaintenanceErrorsOnce(t *testing.T) {
	logs := captureObservationLog(t)
	db, _, _, taskID, attemptID := setupPodAdapterUnitFixture(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
	})
	// An unresolved execution keeps the cancellation out of local settlement.
	if _, _, err := db.RecordExecutionHandle(context.Background(), taskID, attemptID, "k3s", "job-1", string(k3s.HandleUnknown)); err != nil {
		t.Fatal(err)
	}
	m, err := db.RequestTaskCancellation(context.Background(), taskID, store.CancellationRequest{ExpectedAttemptID: attemptID, IdempotencyKey: "cancel-logged"})
	if err != nil {
		t.Fatal(err)
	}
	worker := &failingMaintenanceWorker{passes: make(chan struct{})}
	maintenance, err := NewExecutionMaintenance(db, worker, &releaseCapacity{})
	if err != nil {
		t.Fatal(err)
	}
	loop := NewObservationLoop(db, NewLegacyResultConsumer(db, observingResults{}, &releaseCapacity{})).WithMaintenance(maintenance)
	runPasses(t, loop, worker.passes, 5)
	if worker.seen.ID != m.ID {
		t.Fatalf("maintenance = %+v", worker.seen)
	}
	got := logs.lines("maintenance")
	if len(got) != 1 || !strings.Contains(got[0], taskID) || !strings.Contains(got[0], attemptID) || !strings.Contains(got[0], k3s.ErrUnknown.Error()) {
		t.Fatalf("maintenance log lines = %q, want exactly one naming task, attempt and reason", got)
	}
}

// The logged reason of a real platform failure carries neither the upstream
// reply body nor the request credential. Not parallel: captures the log.
func TestObservationRunLogsNoUpstreamReplyOrCredential(t *testing.T) {
	const body, token = "synthetic-private-upstream-body", "synthetic-private-token"
	logs := captureObservationLog(t)
	database, task, attempt := resultConsumerFixture(t)
	if _, _, err := database.EnsureAttemptExecutionSpec(context.Background(), store.AttemptExecutionSpec{TaskID: task.ID, AttemptID: attempt.ID, Branch: "refs/heads/codex/task/attempt", ValidationCommand: []string{"go", "test"}}); err != nil {
		t.Fatal(err)
	}
	for _, code := range []int{200, 403, 500} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(code)
			fmt.Fprintf(w, `{"status":{"active":%q},"message":%q}`, body, body)
		}))
		runtime := k3s.NewKubernetesRuntime(k3s.KubernetesConfig{BaseURL: server.URL, Namespace: "test", Token: token, WorkerImage: "worker:test", ServiceAccount: "worker"})
		passes := make(chan struct{})
		observer := countingObserver{passes: passes, observe: func() (k3s.Job, error) {
			return runtime.Observe(context.Background(), runtime.JobName(task.ID, attempt.ID), task.ID, attempt.ID)
		}}
		runPasses(t, NewObservationLoop(database, NewLegacyResultConsumer(database, observer, &releaseCapacity{})), passes, 2)
		server.Close()
	}
	if len(logs.lines(attempt.ID)) == 0 {
		t.Fatal("no failure was logged")
	}
	if leaked := append(logs.lines(body), logs.lines(token)...); len(leaked) != 0 {
		t.Fatalf("%d log lines carry private upstream data", len(leaked))
	}
}

func TestErrorJournalRepeatsAMessageOnlyAfterTheInterval(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	journal := errorJournal{}
	a, b := errors.New("attempt a: failed\nforged line"), errors.New("attempt b: failed")
	for _, step := range []struct {
		after time.Duration
		errs  []error
		want  int
	}{
		{0, []error{a, a}, 1},
		{5 * time.Second, []error{a, b}, 1},
		{10 * time.Second, []error{b}, 0},
		{15 * time.Second, []error{a}, 0},
		{errorRepeatInterval, []error{a, b}, 1},
		{errorRepeatInterval + 5*time.Second, []error{a, b}, 1},
	} {
		got := journal.fresh(start.Add(step.after), step.errs)
		if len(got) != step.want {
			t.Fatalf("after %s: logged %q, want %d", step.after, got, step.want)
		}
		for _, line := range got {
			if strings.ContainsAny(line, "\r\n") {
				t.Fatalf("multi-line entry %q", line)
			}
		}
	}
	journal.fresh(start.Add(3*errorRepeatInterval), nil)
	if len(journal) != 0 {
		t.Fatalf("expired entries kept: %d", len(journal))
	}
	long := journal.fresh(start, []error{errors.New(strings.Repeat("x", 10*maxLoggedError))})
	if len(long) != 1 || len(long[0]) > maxLoggedError {
		t.Fatal("an unbounded message was logged")
	}
}
