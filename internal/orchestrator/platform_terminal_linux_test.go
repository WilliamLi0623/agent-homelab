//go:build linux

package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// Synthetic data only: every platform reply below is produced in memory.

// terminalCluster is a cluster whose worker Job reached its deadline. phase is
// the phase of the pinned Pod, empty when Kubernetes removed it.
type terminalCluster struct {
	*neverStartedCluster
	phase   string
	proxied int
}

func newTerminalCluster(t *testing.T, f *createRecoveryFixture, phase string) *terminalCluster {
	t.Helper()
	f.api.mu.Lock()
	defer f.api.mu.Unlock()
	f.api.job["status"] = map[string]any{"failed": 1, "conditions": []any{map[string]any{"type": "Failed", "status": "True", "reason": "DeadlineExceeded"}}}
	c := &terminalCluster{neverStartedCluster: &neverStartedCluster{t: t, job: f.api.job}, phase: phase}
	c.intercept = c.answer
	return c
}

func (c *terminalCluster) answer(r *http.Request) (*http.Response, error) {
	reply := func(code int, v any) (*http.Response, error) {
		raw, _ := json.Marshal(v)
		return syntheticReply(code, string(raw))
	}
	metadata := c.job["metadata"].(map[string]any)
	pod := map[string]any{"kind": "Pod", "apiVersion": "v1", "metadata": map[string]any{"name": "pod-original", "uid": "pod-uid", "labels": metadata["labels"], "ownerReferences": []any{map[string]any{"kind": "Job", "name": metadata["name"], "uid": "job-uid"}}}, "status": map[string]any{"phase": c.phase}}
	present := c.phase != "" && !c.deleted
	switch path := r.URL.Path; {
	case strings.Contains(path, "/proxy/"):
		c.proxied++
		return reply(503, map[string]any{})
	case strings.HasSuffix(path, "/namespaces/test/pods"):
		items := []any{}
		if present {
			items = append(items, pod)
		}
		return reply(200, map[string]any{"kind": "PodList", "apiVersion": "v1", "items": items})
	case strings.HasSuffix(path, "/pods/pod-original") && r.Method == http.MethodGet:
		if present {
			return reply(200, pod)
		}
		return kubeNotFoundReply(r)
	}
	return nil, nil
}

func (c *terminalCluster) set(change func(*terminalCluster)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	change(c)
}

// terminalLoop assembles the production loop of one capacity mode over the
// cluster and the fixture's current store.
func terminalLoop(t *testing.T, f *createRecoveryFixture, mode string, cluster *terminalCluster) *ObservationLoop {
	t.Helper()
	var workerCalls []string
	adapter, runtime := neverStartedStack(t, f, mode, cluster.neverStartedCluster, &workerCalls)
	control, err := k3s.NewWorkerCoordinator(runtime, f.db, f.resolver, f.objects, f.signer, "key-1")
	if err != nil {
		t.Fatal(err)
	}
	executor, err := k3s.NewControlled(runtime, f.db, control)
	if err != nil {
		t.Fatal(err)
	}
	maintenance, err := NewExecutionMaintenance(f.db, control, adapter)
	if err != nil {
		t.Fatal(err)
	}
	return NewObservationLoop(f.db, NewResultConsumer(f.db, executor, adapter)).WithMaintenance(maintenance)
}

func terminalPass(t *testing.T, loop *ObservationLoop) ObservationReport {
	t.Helper()
	report, err := loop.RunOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return report
}

// terminalFixtureAt dispatches an attempt and leaves it in the named state.
func terminalFixtureAt(t *testing.T, mode, state string) *createRecoveryFixture {
	t.Helper()
	ctx := context.Background()
	f := newCreateRecoveryFixture(t)
	if mode == "pod" {
		usePodBroker(t, f)
	}
	f.dispatch(t, state == "lost-create")
	switch state {
	case "running":
		in, err := f.db.GetExecutionInput(ctx, f.task.ID, f.attempt.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.PinExecutionTarget(ctx, f.task.ID, f.attempt.ID, in.JobID, "job-uid", "pod-original", "pod-uid"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := f.db.BeginInitialTurn(ctx, f.task.ID, f.attempt.ID); err != nil {
			t.Fatal(err)
		}
	case "unsealed-success":
		f.ready()
		if job, err := f.control.Observe(ctx, f.task.ID, f.attempt.ID); err != nil || job.State != k3s.JobRunning {
			t.Fatalf("fixture turn: %+v %v", job, err)
		}
	}
	return f
}

func requireTerminalOutcome(t *testing.T, f *createRecoveryFixture, attempt domain.AttemptState, task domain.TaskState) store.ExecutionMaintenance {
	t.Helper()
	ctx := context.Background()
	a, err := f.db.GetAttempt(ctx, f.task.ID, f.attempt.ID)
	if err != nil || a.State != attempt {
		t.Fatalf("attempt=%s err=%v, want %s", a.State, err, attempt)
	}
	got, err := f.db.GetTask(ctx, f.task.ID)
	if err != nil || got.State != task {
		t.Fatalf("task=%s err=%v, want %s", got.State, err, task)
	}
	m, err := f.db.GetExecutionMaintenance(ctx, f.task.ID, f.attempt.ID)
	if err != nil || m.State != "SETTLED" || m.Outcome != string(attempt) {
		t.Fatalf("maintenance=%+v err=%v", m, err)
	}
	return m
}

func requireCapacityFreed(t *testing.T, f *createRecoveryFixture, cluster *terminalCluster, starts int) {
	t.Helper()
	ctx := context.Background()
	if _, err := f.db.GetCapacityClaim(ctx, f.task.ID, f.attempt.ID); !errors.Is(err, store.ErrCapacityClaimNotFound) {
		progress, _ := f.db.GetReleaseProgress(ctx, f.task.ID, f.attempt.ID)
		t.Fatalf("claim retained: %v progress=%+v calls=%v", err, progress, cluster.calls)
	}
	m, err := f.db.GetExecutionMaintenance(ctx, f.task.ID, f.attempt.ID)
	if err != nil || m.CleanupState != "DONE" {
		t.Fatalf("cleanup=%+v err=%v", m, err)
	}
	if cluster.proxied != 0 || f.starts() != starts || f.posts.Load() != 1 {
		t.Fatalf("work was repeated: worker calls=%d starts=%d creates=%d", cluster.proxied, f.starts(), f.posts.Load())
	}
	events, err := f.db.ListTaskEvents(ctx, f.task.ID)
	if err != nil {
		t.Fatal(err)
	}
	markers := 0
	for _, event := range events {
		if event.Type == "execution.platform_terminal" {
			markers++
		}
		if event.Type == "attempt.completed" || event.Type == "task.retry_requested" {
			t.Fatalf("unexpected event %s", event.Type)
		}
	}
	if markers != 1 {
		t.Fatalf("markers=%d", markers)
	}
}

// A worker Job that failed on the platform ends its attempt and frees its
// capacity, across a Controller restart and a Job deleted by hand between the
// recorded proof and the release.
func TestPlatformTerminalJobFreesCapacity(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"pod", "lxc"} {
		for _, tc := range []struct {
			name, state, phase string
			restart, jobGone   bool
		}{
			{name: "deadline", state: "running"},
			{name: "oom", state: "running", phase: "Failed"},
			{name: "unsealed-success", state: "unsealed-success"},
			{name: "never-started", state: "idle", phase: "Failed"},
			{name: "lost-create", state: "lost-create"},
			{name: "restart", state: "running", phase: "Failed", restart: true},
			{name: "job-deleted-by-hand", state: "running", phase: "Failed", jobGone: true},
		} {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				f := terminalFixtureAt(t, mode, tc.state)
				starts := f.starts()
				cluster := newTerminalCluster(t, f, tc.phase)
				loop := terminalLoop(t, f, mode, cluster)
				if report := terminalPass(t, loop); report.Failed != 1 || report.Completed != 0 {
					t.Fatalf("report=%+v", report)
				}
				requireTerminalOutcome(t, f, domain.AttemptExecutionFailed, domain.TaskFailed)
				if _, err := f.db.GetCapacityClaim(context.Background(), f.task.ID, f.attempt.ID); err != nil {
					t.Fatal("claim released by the pass that recorded the proof", err)
				}
				if tc.restart {
					f.restart(t)
					loop = terminalLoop(t, f, mode, cluster)
				}
				if tc.jobGone {
					cluster.set(func(c *terminalCluster) { c.deleted = true })
				}
				if report := terminalPass(t, loop); len(report.MaintenanceErrors) != 0 || report.Inspected != 0 {
					t.Fatalf("report=%+v", report)
				}
				requireCapacityFreed(t, f, cluster, starts)
				terminalPass(t, loop)
				if want := map[bool]int{false: 1, true: 0}[tc.jobGone]; len(cluster.deletes) != want {
					t.Fatalf("Job deletes=%v, want %d", cluster.deletes, want)
				}
			})
		}
	}
}

func TestPlatformTerminalJobSettlesPendingCancellation(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"pod", "lxc"} {
		for _, state := range []string{"running", "idle"} {
			t.Run(mode+"/"+state, func(t *testing.T) {
				f := terminalFixtureAt(t, mode, state)
				cluster := newTerminalCluster(t, f, "")
				f.cancel(t)
				loop := terminalLoop(t, f, mode, cluster)
				for range 2 {
					terminalPass(t, loop)
				}
				requireTerminalOutcome(t, f, domain.AttemptCancelled, domain.TaskCancelled)
				if _, err := f.db.GetCapacityClaim(context.Background(), f.task.ID, f.attempt.ID); !errors.Is(err, store.ErrCapacityClaimNotFound) || cluster.proxied != 0 {
					t.Fatalf("claim=%v worker calls=%d", err, cluster.proxied)
				}
			})
		}
	}
}

// A Pod that still terminates holds the claim; a later pass proves its end.
func TestTerminatingPodKeepsClaimUntilTerminal(t *testing.T) {
	t.Parallel()
	f := terminalFixtureAt(t, "pod", "unsealed-success")
	starts := f.starts()
	cluster := newTerminalCluster(t, f, "Running")
	loop := terminalLoop(t, f, "pod", cluster)
	for range 2 {
		terminalPass(t, loop)
	}
	if _, err := f.db.GetCapacityClaim(context.Background(), f.task.ID, f.attempt.ID); err != nil || len(cluster.deletes) != 0 {
		t.Fatal("running Pod lost its claim", err, cluster.deletes)
	}
	if _, err := f.db.GetExecutionMaintenance(context.Background(), f.task.ID, f.attempt.ID); !errors.Is(err, store.ErrExecutionProtocolNotFound) {
		t.Fatal("running Pod proven terminal", err)
	}
	cluster.set(func(c *terminalCluster) { c.phase, c.proxied = "Failed", 0 })
	// The unproven passes began a seal whose reply is unknown; it is lost too.
	for range 2 {
		terminalPass(t, loop)
	}
	requireTerminalOutcome(t, f, domain.AttemptExecutionFailed, domain.TaskFailed)
	requireCapacityFreed(t, f, cluster, starts)
}

func TestConcurrentPassesRecordOnePlatformTerminal(t *testing.T) {
	t.Parallel()
	f := terminalFixtureAt(t, "pod", "running")
	cluster := newTerminalCluster(t, f, "Failed")
	loop := terminalLoop(t, f, "pod", cluster)
	for range 3 {
		var wg sync.WaitGroup
		for range 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, err := loop.RunOnce(context.Background()); err != nil {
					t.Error(err)
				}
			}()
		}
		wg.Wait()
	}
	requireTerminalOutcome(t, f, domain.AttemptExecutionFailed, domain.TaskFailed)
	requireCapacityFreed(t, f, cluster, 0)
	if len(cluster.deletes) != 1 {
		t.Fatalf("Job deletes=%v", cluster.deletes)
	}
}

// Sealed bytes that the Controller already holds need no worker: the attempt
// completes, whatever became of its Job.
func TestLocallyRetainedResultCompletesDespitePlatformTerminalJob(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := terminalFixtureAt(t, "pod", "unsealed-success")
	auditfixRaw(t, f.path, `CREATE TRIGGER lost_custody_record BEFORE UPDATE ON execution_inputs WHEN NEW.custody_ref!='' BEGIN SELECT RAISE(ABORT,'synthetic interruption'); END`)
	if _, err := f.control.Collect(ctx, f.task.ID, f.attempt.ID); err == nil {
		t.Fatal("custody record was not interrupted")
	}
	auditfixRaw(t, f.path, `DROP TRIGGER lost_custody_record`)
	in, err := f.db.GetExecutionInput(ctx, f.task.ID, f.attempt.ID)
	if err != nil || in.Sealed == nil || in.CustodyReference != "" {
		t.Fatalf("fixture boundary: %+v %v", in, err)
	}
	cluster := newTerminalCluster(t, f, "")
	loop := terminalLoop(t, f, "pod", cluster)
	for range 2 {
		terminalPass(t, loop)
	}
	task, err := f.db.GetTask(ctx, f.task.ID)
	if err != nil || task.State != domain.TaskSucceeded || cluster.proxied != 0 {
		t.Fatalf("task=%s err=%v worker calls=%d", task.State, err, cluster.proxied)
	}
	if _, err := f.db.GetExecutionMaintenance(ctx, f.task.ID, f.attempt.ID); !errors.Is(err, store.ErrExecutionProtocolNotFound) {
		t.Fatal("retained result recorded as lost", err)
	}
	if _, err := f.db.GetCapacityClaim(ctx, f.task.ID, f.attempt.ID); !errors.Is(err, store.ErrCapacityClaimNotFound) {
		t.Fatal("completed attempt kept its claim", err)
	}
}
