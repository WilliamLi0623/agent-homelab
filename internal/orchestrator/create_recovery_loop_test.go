package orchestrator

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/capacity"
	"github.com/WilliamLi0623/agent-homelab/internal/controllercustody"
	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/agent-homelab/internal/modelrouter"
	"github.com/WilliamLi0623/agent-homelab/internal/repositorysource"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
	"github.com/WilliamLi0623/agent-homelab/internal/workercontrol"
	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

type createRecoveryFixture struct {
	db               *store.Store
	path             string
	task             domain.Task
	attempt          domain.Attempt
	route            modelrouter.ResolvedRoute
	api              *controlAPI
	runtime          *k3s.KubernetesRuntime
	platform         *adapterRuntime
	releaseOps       *adapterReleaseOps
	resolver         k3s.RepositoryResolver
	objects          *controllercustody.Store
	signer           *workercontrol.Signer
	control          *k3s.WorkerCoordinator
	broker           *Broker
	loop             *ObservationLoop
	maintenance      *ExecutionMaintenance
	posts            atomic.Int32
	jobReads         atomic.Int32
	mode             atomic.Value
	cancelOnRead     atomic.Bool
	dropCreate       atomic.Bool
	cancelReadResult chan error
}

func newCreateRecoveryFixture(t *testing.T) *createRecoveryFixture {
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
	f := &createRecoveryFixture{path: filepath.Join(privateFixtureDir(t), "controller.sqlite"), platform: &adapterRuntime{}, releaseOps: &adapterReleaseOps{}, cancelReadResult: make(chan error, 1)}
	f.mode.Store("")
	var err error
	f.db, err = store.Open(f.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.db.Close() })
	f.task = domain.NewTask("task-create-recovery", "example/repo", "main", "objective", "create-recovery")
	if _, _, err = f.db.CreateTask(ctx, f.task); err != nil {
		t.Fatal(err)
	}
	f.route = modelrouter.ResolvedRoute{Mode: modelrouter.Mode("fixed_glm"), Generation: 1, Role: modelrouter.RoleWorker, Provider: "cch", Model: "glm-5.3-flash", WireAPI: modelrouter.WireAPIChatCompletions, ReasoningEffort: "max", BaseURL: "https://cch.example.invalid/v1", SecretName: "model", SecretKey: "api-key"}
	_, f.attempt, err = f.db.StartAttemptWithRoute(ctx, f.task.ID, "worker", store.AttemptRouteSnapshot{Mode: string(f.route.Mode), Generation: 1, Role: string(f.route.Role), Provider: f.route.Provider, Model: f.route.Model, WireAPI: string(f.route.WireAPI), ReasoningEffort: f.route.ReasoningEffort, BaseURL: f.route.BaseURL, SecretName: f.route.SecretName, SecretKey: f.route.SecretKey})
	if err != nil {
		t.Fatal(err)
	}
	branch := wp.ExpectedBranch(f.task.ID, f.attempt.ID)
	controlFixtureGit(t, source, "", "update-ref", branch, tip)
	bundlePath := filepath.Join(source, "result.bundle")
	controlFixtureGit(t, source, "", "bundle", "create", bundlePath, branch)
	data, err := os.ReadFile(bundlePath)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	f.signer, err = workercontrol.NewSigner("key-1", bytes.Repeat([]byte{17}, 32))
	if err != nil {
		t.Fatal(err)
	}
	f.api = &controlAPI{database: f.db, signer: f.signer, task: f.task.ID, attempt: f.attempt.ID, podUID: "pod-uid", results: map[string]wp.TurnReceipt{}, artifact: wp.Artifact{Base: base, Result: tip, ObjectFormat: "sha1", Ref: branch, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))}, data: data}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/jobs") && r.Method == http.MethodPost {
			f.posts.Add(1)
		}
		if strings.Contains(r.URL.Path, "/jobs/") && r.Method == http.MethodGet {
			f.jobReads.Add(1)
			switch f.mode.Load().(string) {
			case "absent":
				writeKubeNotFound(w, r)
				return
			case "malformed":
				_, _ = w.Write([]byte(`{"metadata":`))
				return
			case "forbidden":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(403)
				_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403}`))
				return
			}
			if f.cancelOnRead.CompareAndSwap(true, false) {
				_, err := f.db.RequestTaskCancellation(r.Context(), f.task.ID, store.CancellationRequest{ExpectedAttemptID: f.attempt.ID, IdempotencyKey: "cancel-during-read"})
				f.cancelReadResult <- err
			}
		}
		f.api.ServeHTTP(w, r)
	})
	// Complete the API effect before dropping its reply, without opening sockets.
	client := &http.Client{Transport: syntheticTransport(func(r *http.Request) (*http.Response, error) {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, r)
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/jobs") && f.dropCreate.Swap(false) {
			return nil, io.ErrUnexpectedEOF
		}
		return recorder.Result(), nil
	})}
	f.runtime = k3s.NewProductionKubernetesRuntime(k3s.KubernetesConfig{BaseURL: "https://example.invalid", HTTPClient: client, Namespace: "test", Token: "synthetic-api-token", WorkerImage: "worker:test", ServiceAccount: "worker", WorkerControlRoot: "/var/lib/control", WorkerPolicyPath: "/etc/worker/policy.json", WorkerPolicySecretName: "worker-policy", WorkerPolicySecretKey: "policy.json", LegacyAgentdUnfreeze: true})
	f.resolver, err = repositorysource.New(repositorysource.SourcePolicy{GitBinary: "/usr/bin/git", ScratchRoot: privateFixtureDir(t), Repositories: map[string]repositorysource.Source{"example/repo": {Transport: "file", Location: source, AllowFile: true}}})
	if err != nil {
		t.Fatal(err)
	}
	f.objects, err = controllercustody.New(privateFixtureDir(t), "/usr/bin/git", uint32(os.Geteuid()))
	if err != nil {
		t.Fatal(err)
	}
	f.assemble(t)
	return f
}
func (f *createRecoveryFixture) assemble(t *testing.T) {
	t.Helper()
	var err error
	f.control, err = k3s.NewWorkerCoordinator(f.runtime, f.db, f.resolver, f.objects, f.signer, "key-1")
	if err != nil {
		t.Fatal(err)
	}
	executor, err := k3s.NewControlled(f.runtime, f.db, f.control)
	if err != nil {
		t.Fatal(err)
	}
	adapter, err := NewControlledCapacityAdapter(f.db, capacity.NewManager(f.platform, capacity.VMIDRange{Min: 3000, Max: 3899}), CapacityAdapterConfig{TemplateVMID: 3900, Priority: 1, ReleaseOperations: f.releaseOps}, f.control)
	if err != nil {
		t.Fatal(err)
	}
	f.broker, err = NewPrepared(adapter, executor, f.control)
	if err != nil {
		t.Fatal(err)
	}
	f.maintenance, err = NewExecutionMaintenance(f.db, f.control, adapter)
	if err != nil {
		t.Fatal(err)
	}
	f.loop = NewObservationLoop(f.db, NewResultConsumer(f.db, executor, adapter)).WithMaintenance(f.maintenance)
}
func (f *createRecoveryFixture) dispatch(t *testing.T, drop bool) {
	t.Helper()
	f.dropCreate.Store(drop)
	_, err := f.broker.Dispatch(context.Background(), Request{TaskID: f.task.ID, AttemptID: f.attempt.ID, ModelProfile: f.attempt.ModelProfile, Route: &f.route, Prompt: "initial", Repository: f.task.Repository, BaseRef: f.task.BaseRef, WorkspacePath: "/workspace/" + f.attempt.ID, ValidationCommand: []string{"true"}})
	if drop && !errors.Is(err, k3s.ErrUnknown) {
		t.Fatalf("lost CREATE reply = %v", err)
	}
	if !drop && err != nil {
		t.Fatal(err)
	}
	a, err := f.db.GetAttempt(context.Background(), f.task.ID, f.attempt.ID)
	if err != nil || a.State != domain.AttemptCreated {
		t.Fatalf("failed dispatch changed recovery enumeration state: %s %v", a.State, err)
	}
	specs, err := f.db.ListPendingAttemptExecutionSpecs(context.Background())
	if err != nil || len(specs) != 1 || specs[0].AttemptID != f.attempt.ID {
		t.Fatal("dispatch disappeared from production observation", specs, err)
	}
	phase, err := f.db.CapacityAdmissionPhase(context.Background(), f.task.ID, f.attempt.ID)
	if err != nil || phase != "READY" {
		t.Fatal("fixture bypassed production capacity admission", phase, err)
	}
}
func (f *createRecoveryFixture) restart(t *testing.T) {
	t.Helper()
	if err := f.db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(f.path)
	if err != nil {
		t.Fatal(err)
	}
	f.db = db
	f.api.mu.Lock()
	f.api.database = db
	f.api.mu.Unlock()
	f.assemble(t)
}
func (f *createRecoveryFixture) pass(t *testing.T) {
	t.Helper()
	if _, err := f.loop.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
}
func (f *createRecoveryFixture) starts() int {
	f.api.mu.Lock()
	defer f.api.mu.Unlock()
	return f.api.starts
}
func (f *createRecoveryFixture) ready() { f.api.mu.Lock(); f.api.ready = true; f.api.mu.Unlock() }
func (f *createRecoveryFixture) cancel(t *testing.T) store.ExecutionMaintenance {
	t.Helper()
	m, err := f.db.RequestTaskCancellation(context.Background(), f.task.ID, store.CancellationRequest{ExpectedAttemptID: f.attempt.ID, IdempotencyKey: "cancel-lost-create"})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestProductionObservationRecoversOriginalCreateWithoutResubmission(t *testing.T) {
	t.Parallel()
	for _, drop := range []bool{false, true} {
		t.Run(map[bool]string{false: "normal-control", true: "lost-ack"}[drop], func(t *testing.T) {
			f := newCreateRecoveryFixture(t)
			f.dispatch(t, drop)
			f.restart(t)
			for i := 0; i < 3; i++ {
				f.pass(t)
			}
			in, err := f.db.GetExecutionInput(context.Background(), f.task.ID, f.attempt.ID)
			if err != nil || in.Binding.JobUID != "job-uid" || in.Revision != 0 || f.starts() != 0 {
				t.Fatalf("unready recovery mutated start or lost identity: input=%+v starts=%d err=%v", in, f.starts(), err)
			}
			h, err := f.db.GetExecutionHandle(context.Background(), f.attempt.ID)
			if err != nil || h.Unresolved() {
				t.Fatal("original CREATE not settled by production loop", h, err)
			}
			if f.posts.Load() != 1 || f.platform.createCalls != 1 || f.platform.startCalls != 1 {
				t.Fatal("creation replayed", f.posts.Load(), f.platform.createCalls, f.platform.startCalls)
			}
			f.ready()
			f.pass(t)
			task, err := f.db.GetTask(context.Background(), f.task.ID)
			if err != nil || task.State != domain.TaskSucceeded {
				t.Fatal("recovered worker did not complete", task, err)
			}
			in, err = f.db.GetExecutionInput(context.Background(), f.task.ID, f.attempt.ID)
			if err != nil || in.CustodyReference == "" || f.starts() != 1 || f.posts.Load() != 1 {
				t.Fatal("completion/custody or single-submit failed", err, f.starts(), f.posts.Load())
			}
		})
	}
}
func TestProductionCancellationRecoversCreateWithoutStartingWorker(t *testing.T) {
	t.Parallel()
	f := newCreateRecoveryFixture(t)
	f.dispatch(t, true)
	f.restart(t)
	m := f.cancel(t)
	f.ready()
	for i := 0; i < 3; i++ {
		f.pass(t)
	}
	in, err := f.db.GetExecutionInput(context.Background(), f.task.ID, f.attempt.ID)
	if err != nil || in.Binding.JobUID != "job-uid" {
		t.Fatal("missing original cleanup identity", err)
	}
	got, err := f.db.GetCancellation(context.Background(), m.ID)
	if err != nil || got.State != "SETTLED" || !got.TerminalRecorded || got.CleanupState != "DONE" {
		t.Fatal("cancellation remained stuck", got, err)
	}
	task, err := f.db.GetTask(context.Background(), f.task.ID)
	if err != nil || task.State != domain.TaskCancelled || f.starts() != 0 || f.posts.Load() != 1 {
		t.Fatal("cancellation started or replayed work", task, err, f.starts(), f.posts.Load())
	}
	if _, err = f.db.GetExecutionTurn(context.Background(), f.task.ID, f.attempt.ID, 1); !errors.Is(err, store.ErrExecutionProtocolNotFound) {
		t.Fatal("cancel recovery created an initial-turn intent", err)
	}
}
func TestCancellationDuringCreateReadbackCannotStartWorker(t *testing.T) {
	t.Parallel()
	f := newCreateRecoveryFixture(t)
	f.dispatch(t, true)
	f.restart(t)
	f.ready()
	f.cancelOnRead.Store(true)
	f.pass(t)
	// The synchronous observation GET sends before returning. Missing wiring
	// must fail here rather than waiting for the package timeout.
	select {
	case err := <-f.cancelReadResult:
		if err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatal("observation pass did not perform CREATE readback")
	}
	if f.starts() != 0 {
		t.Fatal("readback crossed cancellation fence")
	}
	f.pass(t)
	m, err := f.db.GetExecutionMaintenance(context.Background(), f.task.ID, f.attempt.ID)
	if err != nil || m.State != "SETTLED" || f.starts() != 0 || f.posts.Load() != 1 {
		t.Fatal("racing cancellation did not finish read-only", m, err)
	}
}
func TestProductionCreateRecoveryRefusesUnattributedEvidence(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"absent", "malformed", "missing-operation", "foreign-operation", "foreign-spec", "foreign-route", "legacy-unknown"} {
		for _, cancelled := range []bool{false, true} {
			t.Run(mode+map[bool]string{false: "/observe", true: "/cancel"}[cancelled], func(t *testing.T) {
				f := newCreateRecoveryFixture(t)
				f.dispatch(t, true)
				if mode == "legacy-unknown" {
					raw, err := sql.Open("sqlite", f.path)
					if err != nil {
						t.Fatal(err)
					}
					_, err = raw.Exec(`UPDATE execution_handles SET op_id='',op_kind='' WHERE attempt_id=?`, f.attempt.ID)
					raw.Close()
					if err != nil {
						t.Fatal(err)
					}
				} else if mode == "absent" || mode == "malformed" {
					f.mode.Store(mode)
				} else {
					f.api.mu.Lock()
					labels := f.api.job["metadata"].(map[string]any)["labels"].(map[string]any)
					switch mode {
					case "missing-operation":
						delete(labels, "codex-create-operation")
					case "foreign-operation":
						labels["codex-create-operation"] = "foreign-create"
					case "foreign-spec":
						labels["codex-execution-spec"] = "foreign-spec"
					case "foreign-route":
						labels["codex-route-fingerprint"] = "foreign-route"
					}
					f.api.mu.Unlock()
				}
				f.restart(t)
				if cancelled {
					f.cancel(t)
				}
				f.ready()
				before, err := f.db.GetExecutionHandle(context.Background(), f.attempt.ID)
				if err != nil {
					t.Fatal(err)
				}
				for i := 0; i < 3; i++ {
					f.pass(t)
				}
				after, err := f.db.GetExecutionHandle(context.Background(), f.attempt.ID)
				if err != nil || after != before {
					t.Fatal("unattributed readback changed original intent", before, after, err)
				}
				in, err := f.db.GetExecutionInput(context.Background(), f.task.ID, f.attempt.ID)
				if err != nil || in.Binding.JobUID != "" || f.posts.Load() != 1 || f.starts() != 0 || len(f.releaseOps.order) != 0 {
					t.Fatal("unattributed creation admitted work/cleanup", err, f.posts.Load(), f.starts(), f.releaseOps.order)
				}
			})
		}
	}
}
