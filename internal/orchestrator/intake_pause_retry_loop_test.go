package orchestrator

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/controllercustody"
	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/agent-homelab/internal/modelrouter"
	"github.com/WilliamLi0623/agent-homelab/internal/repositorysource"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
	"github.com/WilliamLi0623/agent-homelab/internal/workercontrol"
	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

// lockedLog collects the standard logger's output for one test.
type lockedLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lockedLog) failedPasses() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Count(l.buf.String(), "observation pass failed")
}

// pauseCountingExecutor counts observations the coordinator withheld because
// intake is paused; every other method is the real Executor's.
type pauseCountingExecutor struct {
	*k3s.Executor
	mu     sync.Mutex
	paused int
}

func (e *pauseCountingExecutor) Observe(ctx context.Context, attempt string) (k3s.Job, error) {
	job, err := e.Executor.Observe(ctx, attempt)
	if errors.Is(err, k3s.ErrIntakePaused) {
		e.mu.Lock()
		e.paused++
		e.mu.Unlock()
	}
	return job, err
}

func (e *pauseCountingExecutor) pausedCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.paused
}

// lockedRelease counts the capacity releases the coordinator admitted, for
// reading while the loop runs.
type lockedRelease struct {
	inner *controlledReleaseFixture
	mu    sync.Mutex
	ok    int
	errs  []error
}

func (r *lockedRelease) Create(ctx context.Context, req ClaimRequest) (Claim, error) {
	return r.inner.Create(ctx, req)
}

func (r *lockedRelease) Release(ctx context.Context, c Claim) error {
	err := r.inner.Release(ctx, c)
	r.mu.Lock()
	defer r.mu.Unlock()
	if err == nil {
		r.ok++
	} else {
		r.errs = append(r.errs, err)
	}
	return err
}

func (r *lockedRelease) counts() (int, []error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ok, append([]error(nil), r.errs...)
}

// pauseRetryFixture is a dispatched attempt whose Job exists and whose worker
// is healthy but has not received its initial turn (revision 0).
type pauseRetryFixture struct {
	db       *store.Store
	dbPath   string
	api      *controlAPI
	runtime  *k3s.KubernetesRuntime
	resolver *repositorysource.Resolver
	objects  *controllercustody.Store
	signer   *workercontrol.Signer
	task     domain.Task
	attempt  domain.Attempt
	branch   string
	tip      string
}

func newPauseRetryFixture(t *testing.T) *pauseRetryFixture {
	t.Helper()
	ctx := context.Background()
	source := privateFixtureDir(t)
	controlFixtureGit(t, source, "", "init", "--bare", "--template=", "-b", "main")
	blob := controlFixtureGit(t, source, "base\n", "hash-object", "-w", "--stdin")
	tree := controlFixtureGit(t, source, "100644 blob "+blob+"\tfile.txt\n", "mktree")
	base := controlFixtureGit(t, source, "base", "commit-tree", tree)
	controlFixtureGit(t, source, "", "update-ref", "refs/heads/main", base)
	blob = controlFixtureGit(t, source, "result\n", "hash-object", "-w", "--stdin")
	tree = controlFixtureGit(t, source, "100644 blob "+blob+"\tfile.txt\n", "mktree")
	tip := controlFixtureGit(t, source, "result", "commit-tree", tree, "-p", base)
	dbPath := filepath.Join(privateFixtureDir(t), "controller.sqlite")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	task := domain.NewTask("task-pause-retry", "example/repo", "main", "objective", "idem-pause-retry")
	if _, _, err = db.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	route := modelrouter.ResolvedRoute{Mode: modelrouter.Mode("fixed_glm"), Generation: 1, Role: modelrouter.RoleWorker, Provider: "cch", Model: "glm-5.3-flash", WireAPI: modelrouter.WireAPIChatCompletions, ReasoningEffort: "max", BaseURL: "https://cch.example.invalid/v1", SecretName: "model", SecretKey: "api-key"}
	_, attempt, err := db.StartAttemptWithRoute(ctx, task.ID, "worker", store.AttemptRouteSnapshot{Mode: string(route.Mode), Generation: 1, Role: string(route.Role), Provider: route.Provider, Model: route.Model, WireAPI: string(route.WireAPI), ReasoningEffort: route.ReasoningEffort, BaseURL: route.BaseURL, SecretName: route.SecretName, SecretKey: route.SecretKey})
	if err != nil {
		t.Fatal(err)
	}
	branch := wp.ExpectedBranch(task.ID, attempt.ID)
	controlFixtureGit(t, source, "", "update-ref", branch, tip)
	bundlePath := filepath.Join(source, "result.bundle")
	controlFixtureGit(t, source, "", "bundle", "create", bundlePath, branch)
	data, err := os.ReadFile(bundlePath)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	signer, err := workercontrol.NewSigner("key-1", bytes.Repeat([]byte{17}, 32))
	if err != nil {
		t.Fatal(err)
	}
	f := &controlAPI{database: db, signer: signer, task: task.ID, attempt: attempt.ID, podUID: "pod-uid", ready: true, results: map[string]wp.TurnReceipt{}, artifact: wp.Artifact{Base: base, Result: tip, ObjectFormat: "sha1", Ref: branch, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))}, data: data}
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	runtime := k3s.NewProductionKubernetesRuntime(k3s.KubernetesConfig{BaseURL: server.URL, Namespace: "test", Token: "synthetic-api-token", WorkerImage: "worker:test", ServiceAccount: "worker", WorkerControlRoot: "/var/lib/control", WorkerPolicyPath: "/etc/worker/policy.json", WorkerPolicySecretName: "worker-policy", WorkerPolicySecretKey: "policy.json", LegacyAgentdUnfreeze: true})
	resolver, err := repositorysource.New(repositorysource.SourcePolicy{GitBinary: "/usr/bin/git", ScratchRoot: privateFixtureDir(t), Repositories: map[string]repositorysource.Source{"example/repo": {Transport: "file", Location: source, AllowFile: true}}})
	if err != nil {
		t.Fatal(err)
	}
	objects, err := controllercustody.New(privateFixtureDir(t), "/usr/bin/git", uint32(os.Geteuid()))
	if err != nil {
		t.Fatal(err)
	}
	control, err := k3s.NewWorkerCoordinator(runtime, db, resolver, objects, signer, "key-1")
	if err != nil {
		t.Fatal(err)
	}
	request, err := control.PrepareJob(ctx, k3s.JobRequest{TaskID: task.ID, AttemptID: attempt.ID, Repository: task.Repository, BaseRef: "main", Prompt: "initial", ValidationCommand: []string{"true"}, WorkspacePath: "/workspace/" + attempt.ID, Route: &route})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = db.ClaimCapacity(ctx, store.CapacityClaimRequest{TaskID: task.ID, AttemptID: attempt.ID, Generation: "sha256:" + strings.Repeat("a", 64), Priority: 1}); err != nil {
		t.Fatal(err)
	}
	if err = db.UpdateCapacityClaimState(ctx, task.ID, attempt.ID, store.CapacityClaimed); err != nil {
		t.Fatal(err)
	}
	executor, err := k3s.NewControlled(runtime, db, control)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = executor.CreateJob(ctx, request); err != nil {
		t.Fatal(err)
	}
	if _, _, err = db.EnsureAttemptExecutionSpec(ctx, store.AttemptExecutionSpec{TaskID: task.ID, AttemptID: attempt.ID, Branch: branch, ValidationCommand: []string{"true"}}); err != nil {
		t.Fatal(err)
	}
	return &pauseRetryFixture{db: db, dbPath: dbPath, api: f, runtime: runtime, resolver: resolver, objects: objects, signer: signer, task: task, attempt: attempt, branch: branch, tip: tip}
}

// coordinatorLoop builds what the Controller assembles at start: a
// coordinator (paused when intake is paused by configuration), its executor,
// the custody-requiring consumer and the observation loop with maintenance.
func (p *pauseRetryFixture) coordinatorLoop(t *testing.T, paused bool) (*ObservationLoop, *pauseCountingExecutor, *lockedRelease) {
	t.Helper()
	control, err := k3s.NewWorkerCoordinator(p.runtime, p.db, p.resolver, p.objects, p.signer, "key-1")
	if err != nil {
		t.Fatal(err)
	}
	if paused {
		control.PauseIntake()
	}
	executor, err := k3s.NewControlled(p.runtime, p.db, control)
	if err != nil {
		t.Fatal(err)
	}
	counting := &pauseCountingExecutor{Executor: executor}
	release := &lockedRelease{inner: &controlledReleaseFixture{coordinator: control}}
	maintenance, err := NewExecutionMaintenance(p.db, control, release)
	if err != nil {
		t.Fatal(err)
	}
	return NewObservationLoop(p.db, NewResultConsumer(p.db, counting, release)).WithMaintenance(maintenance), counting, release
}

// holdWriteLock keeps an independent write transaction open, so the loop's
// maintenance write waits out its busy timeout and the whole pass fails.
func (p *pauseRetryFixture) holdWriteLock(t *testing.T) func() {
	t.Helper()
	raw, err := sql.Open("sqlite", p.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := raw.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = conn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	return func() {
		if _, err := conn.ExecContext(context.Background(), "ROLLBACK"); err != nil {
			t.Error(err)
		}
		conn.Close()
		raw.Close()
	}
}

// waitFor polls cond while the loop runs; the loop ending first is a failure.
func waitFor(t *testing.T, what string, timeout time.Duration, running <-chan error, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		select {
		case err := <-running:
			t.Fatalf("observation loop ended while waiting for %s: %v", what, err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (f *controlAPI) counters() (starts, seals, bundles, deletes, workerCalls int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.starts, f.seals, f.bundles, f.deletes, f.workerCalls
}

// Integration of the intake pause with the retrying observation loop (AUDIT
// F5): while intake is paused, a failed pass is logged and retried, and the
// retried passes still withhold the initial turn with no worker contact and
// nothing recorded. Reopening intake (a Controller restart without the pause)
// sends the initial turn exactly once, even across another failed pass, and
// the attempt completes from the state the paused passes left untouched.
func TestPausedIntakeSurvivesFailedObservationPassAndStartsOnceAfterUnpause(t *testing.T) {
	ctx := context.Background()
	p := newPauseRetryFixture(t)
	logs := &lockedLog{}
	previous := log.Writer()
	log.SetOutput(logs)
	t.Cleanup(func() { log.SetOutput(previous) })
	before, err := p.db.GetExecutionInput(ctx, p.task.ID, p.attempt.ID)
	if err != nil || before.JobID == "" || before.Revision != 0 {
		t.Fatalf("fixture input = %+v %v", before, err)
	}

	// Paused: one pass fails on a busy database, then retried passes withhold.
	pausedLoop, pausedExecutor, _ := p.coordinatorLoop(t, true)
	release := p.holdWriteLock(t)
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- pausedLoop.Run(runCtx, 5*time.Millisecond) }()
	waitFor(t, "a failed paused pass", 120*time.Second, done, func() bool { return logs.failedPasses() >= 1 })
	if n := pausedExecutor.pausedCount(); n != 0 {
		t.Fatalf("a failed pass observed attempts: paused=%d", n)
	}
	release()
	waitFor(t, "retried paused passes", 120*time.Second, done, func() bool { return pausedExecutor.pausedCount() >= 2 })
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("paused Run() after cancellation = %v", err)
	}
	if starts, _, _, _, workerCalls := p.api.counters(); starts != 0 || workerCalls != 0 {
		t.Fatalf("paused loop contacted the worker: starts=%d workerCalls=%d", starts, workerCalls)
	}
	in, err := p.db.GetExecutionInput(ctx, p.task.ID, p.attempt.ID)
	if err != nil || in.Revision != 0 || in.PodName != "" || in.Binding.PodUID != "" || in.JobID != before.JobID || in.CancelRequested {
		t.Fatalf("paused loop recorded state: %+v %v", in, err)
	}
	if _, err := p.db.GetExecutionTurn(ctx, p.task.ID, p.attempt.ID, 1); err == nil {
		t.Fatal("paused loop recorded an initial turn intent")
	}
	if got, err := p.db.GetAttempt(ctx, p.task.ID, p.attempt.ID); err != nil || got.State != p.attempt.State {
		t.Fatalf("paused loop changed the attempt: %+v %v", got, err)
	}
	if _, err := p.db.GetCapacityClaim(ctx, p.task.ID, p.attempt.ID); err != nil {
		t.Fatalf("paused loop lost the capacity claim: %v", err)
	}

	// Reopened: the first pass fails again, the retry sends one initial turn
	// and the attempt completes; later passes repeat nothing.
	failedBefore := logs.failedPasses()
	openLoop, openExecutor, openRelease := p.coordinatorLoop(t, false)
	release = p.holdWriteLock(t)
	runCtx, cancel = context.WithCancel(ctx)
	defer cancel()
	done = make(chan error, 1)
	go func() { done <- openLoop.Run(runCtx, 5*time.Millisecond) }()
	waitFor(t, "a failed reopened pass", 120*time.Second, done, func() bool { return logs.failedPasses() > failedBefore })
	if starts, _, _, _, workerCalls := p.api.counters(); starts != 0 || workerCalls != 0 {
		t.Fatalf("a failed pass contacted the worker: starts=%d workerCalls=%d", starts, workerCalls)
	}
	release()
	t.Cleanup(func() {
		if t.Failed() {
			ok, errs := openRelease.counts()
			starts, seals, bundles, deletes, calls := p.api.counters()
			got, _ := p.db.GetAttempt(ctx, p.task.ID, p.attempt.ID)
			logs.mu.Lock()
			t.Logf("state at failure: releases=%d errs=%v start=%d seal=%d bundle=%d delete=%d calls=%d state=%s\n%s", ok, errs, starts, seals, bundles, deletes, calls, got.State, logs.buf.String())
			logs.mu.Unlock()
		}
	})
	waitFor(t, "completion and release after reopening", 120*time.Second, done, func() bool {
		ok, _ := openRelease.counts()
		return ok >= 1
	})
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("reopened Run() after cancellation = %v", err)
	}
	if starts, seals, bundles, deletes, _ := p.api.counters(); starts != 1 || seals != 1 || bundles != 1 || deletes != 1 {
		t.Fatalf("effects after reopening: start=%d seal=%d bundle=%d delete=%d", starts, seals, bundles, deletes)
	}
	// One more bounded pass after the loop stopped repeats no worker effect.
	if report, err := openLoop.RunOnce(ctx); err != nil || report.Paused != 0 || len(report.Errors) != 0 {
		t.Fatalf("pass after completion = (%+v, %v)", report, err)
	}
	if starts, seals, bundles, deletes, _ := p.api.counters(); starts != 1 || seals != 1 || bundles != 1 || deletes != 1 {
		t.Fatalf("a later pass repeated a worker effect: start=%d seal=%d bundle=%d delete=%d", starts, seals, bundles, deletes)
	}
	if openExecutor.pausedCount() != 0 {
		t.Fatalf("reopened loop withheld a turn: paused=%d", openExecutor.pausedCount())
	}
	in, err = p.db.GetExecutionInput(ctx, p.task.ID, p.attempt.ID)
	if err != nil || in.Revision != 1 || in.JobID != before.JobID {
		t.Fatalf("reopened input = %+v %v", in, err)
	}
	if _, err := p.db.GetExecutionTurn(ctx, p.task.ID, p.attempt.ID, 1); err != nil {
		t.Fatalf("initial turn intent missing: %v", err)
	}
	if _, err := p.db.GetExecutionTurn(ctx, p.task.ID, p.attempt.ID, 2); err == nil {
		t.Fatal("a second turn was recorded")
	}
	if got, err := p.db.GetAttempt(ctx, p.task.ID, p.attempt.ID); err != nil || got.State != domain.AttemptCompleted {
		t.Fatalf("attempt after reopening = %+v %v", got, err)
	}
}
