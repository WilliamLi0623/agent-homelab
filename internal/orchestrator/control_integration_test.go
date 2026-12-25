package orchestrator

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/controllercustody"
	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/agent-homelab/internal/modelrouter"
	"github.com/WilliamLi0623/agent-homelab/internal/repositorysource"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
	"github.com/WilliamLi0623/agent-homelab/internal/workercontrol"
	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

func controlFixtureGit(t *testing.T, dir, input string, args ...string) string {
	t.Helper()
	cmd := exec.Command("/usr/bin/git", append([]string{"-C", dir}, args...)...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_AUTHOR_NAME=Fixture", "GIT_COMMITTER_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_EMAIL=fixture@example.invalid"}
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("fixture git: %v %s", err, out)
	}
	return strings.TrimSpace(string(out))
}
func privateFixtureDir(t *testing.T) string {
	t.Helper()
	p := t.TempDir()
	if os.Chmod(p, 0700) != nil {
		t.Fatal("mode")
	}
	return p
}

type controlAPI struct {
	mu                                           sync.Mutex
	database                                     *store.Store
	signer                                       *workercontrol.Signer
	task, attempt                                string
	job                                          map[string]any
	podUID                                       string
	ready, dropStart, dropCreate                 bool
	truncateBundles, stops                       int
	stopped                                      map[string]wp.StopReceipt
	starts, seals, bundles, deletes, workerCalls int
	results                                      map[string]wp.TurnReceipt
	sealed                                       *wp.SealedResult
	artifact                                     wp.Artifact
	data                                         []byte
}

func (f *controlAPI) binding(t *testing.T) wp.Binding {
	in, err := f.database.GetExecutionInput(context.Background(), f.task, f.attempt)
	if err != nil {
		t.Fatal(err)
	}
	b := in.Binding
	b.JobUID = "job-uid"
	b.PodUID = f.podUID
	return b
}
func (f *controlAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer synthetic-api-token" {
		w.WriteHeader(401)
		return
	}
	path := r.URL.Path
	if strings.Contains(path, "/proxy/v1/") {
		f.workerCalls++
		in, err := f.database.GetExecutionInput(r.Context(), f.task, f.attempt)
		if err != nil {
			w.WriteHeader(500)
			return
		}
		binding := in.Binding
		binding.JobUID = "job-uid"
		binding.PodUID = f.podUID
		verifier, _ := f.signer.Verifier(workercontrol.Identity{TaskID: f.task, AttemptID: f.attempt, SpecSHA256: binding.SpecSHA256, KeyID: binding.KeyID})
		guard, _ := workercontrol.NewGuard(workercontrol.Identity{TaskID: f.task, AttemptID: f.attempt, SpecSHA256: binding.SpecSHA256, KeyID: binding.KeyID}, verifier)
		// Simulate the official standard API auth filter; this is not a live K3s proof.
		forwarded := r.Clone(r.Context())
		forwarded.Header = r.Header.Clone()
		forwarded.Header.Del("Authorization")
		if guard.Authorize(forwarded) != nil || forwarded.Header.Get("X-Homelab-Pod-UID") != f.podUID || forwarded.Header.Get("X-Homelab-Job-UID") != "job-uid" {
			w.WriteHeader(401)
			return
		}
		endpoint := strings.SplitN(path, "/proxy/v1/", 2)[1]
		write := func(v any) {
			b, _ := json.Marshal(v)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(b)
		}
		switch {
		case endpoint == "healthz":
			if !f.ready {
				w.WriteHeader(503)
				return
			}
			write(wp.Health{Version: 1, Binding: binding, Status: "ok"})
		case endpoint == "start" || endpoint == "messages":
			var req wp.TurnRequest
			b, _ := io.ReadAll(r.Body)
			if wp.DecodeCanonical(b, &req) != nil || req.Validate() != nil {
				w.WriteHeader(400)
				return
			}
			f.starts++
			zero := 0
			result := wp.TurnReceipt{Version: 1, Binding: req.Binding, OperationID: req.OperationID, Revision: req.Revision, State: wp.Succeeded, ThreadID: "thread-1", CommitSHA: f.artifact.Result, ValidationExitCode: &zero}
			f.results[req.OperationID] = result
			if f.dropStart {
				f.dropStart = false
				conn, _, _ := w.(http.Hijacker).Hijack()
				conn.Close()
				return
			}
			write(result)
		case strings.HasPrefix(endpoint, "operations/"):
			result, ok := f.results[strings.TrimPrefix(endpoint, "operations/")]
			if !ok {
				writeKubeNotFound(w, r)
				return
			}
			write(result)
		case endpoint == "seal":
			f.seals++
			var req wp.SealRequest
			b, _ := io.ReadAll(r.Body)
			if wp.DecodeCanonical(b, &req) != nil || req.Validate() != nil {
				w.WriteHeader(400)
				return
			}
			result, ok := f.results[req.TurnID]
			if !ok {
				w.WriteHeader(409)
				return
			}
			f.sealed = &wp.SealedResult{Version: 1, Binding: req.Binding, Revision: req.Revision, TurnID: req.TurnID, SealID: req.OperationID, State: wp.Succeeded, ValidationExitCode: 0, ValidationSHA256: in.Spec.ValidationDigest(), Artifact: f.artifact}
			if result.CommitSHA != f.artifact.Result {
				w.WriteHeader(409)
				return
			}
			write(f.sealed)
		case strings.HasPrefix(endpoint, "seals/"):
			if f.sealed == nil {
				writeKubeNotFound(w, r)
				return
			}
			write(f.sealed)
		case endpoint == "stop":
			var req wp.StopRequest
			b, _ := io.ReadAll(r.Body)
			if wp.DecodeCanonical(b, &req) != nil || req.Validate() != nil {
				w.WriteHeader(400)
				return
			}
			f.stops++
			if f.stopped == nil {
				f.stopped = map[string]wp.StopReceipt{}
			}
			f.stopped[req.OperationID] = wp.StopReceipt{Version: req.Version, Binding: req.Binding, OperationID: req.OperationID, PreviousRevision: req.PreviousRevision, Revision: req.Revision, State: wp.StopQuiescent}
			write(f.stopped[req.OperationID])
		case strings.HasPrefix(endpoint, "cancellations/"):
			receipt, ok := f.stopped[strings.TrimPrefix(endpoint, "cancellations/")]
			if !ok {
				writeKubeNotFound(w, r)
				return
			}
			write(receipt)
		case strings.HasPrefix(endpoint, "bundle/"):
			f.bundles++
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Length", stringInt(len(f.data)))
			if f.truncateBundles > 0 {
				// A download that drops after half the announced bytes.
				f.truncateBundles--
				_, _ = w.Write(f.data[:len(f.data)/2])
				w.(http.Flusher).Flush()
				panic(http.ErrAbortHandler)
			}
			_, _ = w.Write(f.data)
		default:
			writeKubeNotFound(w, r)
		}
		return
	}
	if strings.Contains(path, "/jobs") {
		switch r.Method {
		case http.MethodPost:
			if json.NewDecoder(r.Body).Decode(&f.job) != nil {
				w.WriteHeader(400)
				return
			}
			f.job["metadata"].(map[string]any)["uid"] = "job-uid"
			if f.dropCreate {
				f.dropCreate = false
				conn, _, _ := w.(http.Hijacker).Hijack()
				conn.Close()
				return
			}
			_ = json.NewEncoder(w).Encode(f.job)
		case http.MethodDelete:
			var options struct {
				Preconditions struct {
					UID string `json:"uid"`
				} `json:"preconditions"`
			}
			_ = json.NewDecoder(r.Body).Decode(&options)
			if options.Preconditions.UID != "job-uid" {
				w.WriteHeader(409)
				return
			}
			f.deletes++
			name := f.job["metadata"].(map[string]any)["name"]
			_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Success", "details": map[string]any{"name": name, "uid": "job-uid"}})
		default:
			if f.job == nil {
				writeKubeNotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(f.job)
		}
		return
	}
	if strings.Contains(path, "/pods") && f.job != nil {
		m := f.job["metadata"].(map[string]any)
		pod := map[string]any{"kind": "Pod", "apiVersion": "v1", "metadata": map[string]any{"name": "pod-original", "uid": f.podUID, "labels": m["labels"], "ownerReferences": []any{map[string]string{"kind": "Job", "name": m["name"].(string), "uid": "job-uid"}}}}
		if r.URL.RawQuery != "" {
			_ = json.NewEncoder(w).Encode(map[string]any{"kind": "PodList", "apiVersion": "v1", "items": []any{pod}})
		} else {
			_ = json.NewEncoder(w).Encode(pod)
		}
		return
	}
	writeKubeNotFound(w, r)
}
func stringInt(n int) string { b, _ := json.Marshal(n); return string(b) }

type controlledReleaseFixture struct {
	coordinator *k3s.WorkerCoordinator
	calls       int
	// When set, a successful release also removes the claim, as a completed
	// production release does.
	completes *store.Store
}

func (*controlledReleaseFixture) Create(context.Context, ClaimRequest) (Claim, error) {
	return Claim{}, nil
}
func (f *controlledReleaseFixture) Release(ctx context.Context, c Claim) error {
	if err := f.coordinator.MayRelease(ctx, c.TaskID, c.AttemptID); err != nil {
		return err
	}
	f.calls++
	if f.completes != nil {
		if _, err := f.completes.BeginExecutionRelease(ctx, c.TaskID, c.AttemptID); err != nil {
			return err
		}
		if err := f.completes.DeleteCapacityClaimIfState(ctx, c.TaskID, c.AttemptID, c.VMID, store.CapacityClaimed); err != nil {
			return err
		}
		return f.completes.EndExecutionRelease(ctx, c.TaskID, c.AttemptID)
	}
	return nil
}
func TestR4InitialAdmissionAndColdCustodyAfterWorkerLoss(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"normal-create", "lost-create-ack", "interrupted-bundle-download", "digest-matching-invalid-bundle"} {
		t.Run(mode, func(t *testing.T) { runControlCustodyIntegration(t, mode) })
	}
}
func runControlCustodyIntegration(t *testing.T, mode string) {
	dropCreate := mode == "lost-create-ack"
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
	defer db.Close()
	task := domain.NewTask("task-control", "example/repo", "main", "objective", "idem-control")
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
	if mode == "digest-matching-invalid-bundle" {
		// The worker seals these exact bytes, so they match the sealed digest.
		data = append(data, []byte("trailing")...)
	}
	sum := sha256.Sum256(data)
	signer, err := workercontrol.NewSigner("key-1", bytes.Repeat([]byte{17}, 32))
	if err != nil {
		t.Fatal(err)
	}
	f := &controlAPI{database: db, signer: signer, task: task.ID, attempt: attempt.ID, podUID: "pod-uid", results: map[string]wp.TurnReceipt{}, artifact: wp.Artifact{Base: base, Result: tip, ObjectFormat: "sha1", Ref: branch, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))}, data: data}
	api := httptest.NewServer(f)
	defer api.Close()
	runtime := k3s.NewProductionKubernetesRuntime(k3s.KubernetesConfig{BaseURL: api.URL, Namespace: "test", Token: "synthetic-api-token", WorkerImage: "worker:test", ServiceAccount: "worker", WorkerControlRoot: "/var/lib/control", WorkerPolicyPath: "/etc/worker/policy.json", WorkerPolicySecretName: "worker-policy", WorkerPolicySecretKey: "policy.json", LegacyAgentdUnfreeze: true})
	resolver, err := repositorysource.New(repositorysource.SourcePolicy{GitBinary: "/usr/bin/git", ScratchRoot: privateFixtureDir(t), Repositories: map[string]repositorysource.Source{"example/repo": {Transport: "file", Location: source, AllowFile: true}}})
	if err != nil {
		t.Fatal(err)
	}
	custodyRoot := privateFixtureDir(t)
	objects, err := controllercustody.New(custodyRoot, "/usr/bin/git", uint32(os.Geteuid()))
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
	if request.BaseRef != base {
		t.Fatal("not pinned")
	}
	claim, _, err := db.ClaimCapacity(ctx, store.CapacityClaimRequest{TaskID: task.ID, AttemptID: attempt.ID, Generation: "sha256:" + strings.Repeat("a", 64), Priority: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err = db.UpdateCapacityClaimState(ctx, task.ID, attempt.ID, store.CapacityClaimed); err != nil {
		t.Fatal(err)
	}
	_ = claim
	executor, err := k3s.NewControlled(runtime, db, control)
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.dropCreate = dropCreate
	f.mu.Unlock()
	_, err = executor.CreateJob(ctx, request)
	if dropCreate {
		if !errors.Is(err, k3s.ErrUnknown) {
			t.Fatalf("lost create ack: %v", err)
		}
		freshControl, e := k3s.NewWorkerCoordinator(runtime, db, resolver, objects, signer, "key-1")
		if e != nil {
			t.Fatal(e)
		}
		executor, e = k3s.NewControlled(runtime, db, freshControl)
		if e != nil {
			t.Fatal(e)
		}
		control = freshControl
		f.mu.Lock()
		labels := f.job["metadata"].(map[string]any)["labels"].(map[string]any)
		operation := labels["codex-create-operation"]
		delete(labels, "codex-create-operation")
		f.mu.Unlock()
		if _, e = executor.Reconcile(ctx, attempt.ID); e == nil {
			t.Fatal("missing create operation label adopted")
		}
		f.mu.Lock()
		labels["codex-create-operation"] = "foreign-operation"
		f.mu.Unlock()
		if _, e = executor.Reconcile(ctx, attempt.ID); e == nil {
			t.Fatal("foreign create operation label adopted")
		}
		f.mu.Lock()
		labels["codex-create-operation"] = operation
		f.mu.Unlock()
		if _, err = executor.Reconcile(ctx, attempt.ID); err != nil {
			t.Fatalf("original CREATE could not reconcile: %v", err)
		}
	} else if err != nil {
		t.Fatal(err)
	}
	if _, err = executor.Observe(ctx, attempt.ID); !errors.Is(err, k3s.ErrWorkerNotReady) {
		t.Fatalf("unready endpoint: %v", err)
	}
	in, err := db.GetExecutionInput(ctx, task.ID, attempt.ID)
	if err != nil || in.Revision != 0 || f.starts != 0 {
		t.Fatal("start admitted before health", err)
	}
	f.mu.Lock()
	f.ready = true
	f.dropStart = true
	f.mu.Unlock()
	if _, err = executor.Observe(ctx, attempt.ID); !errors.Is(err, k3s.ErrUnknown) {
		t.Fatalf("lost start ack=%v", err)
	}
	f.mu.Lock()
	f.podUID = "replacement"
	f.mu.Unlock()
	if _, err = executor.Observe(ctx, attempt.ID); err == nil {
		t.Fatal("replacement Pod trusted")
	}
	f.mu.Lock()
	if f.starts != 1 {
		t.Error("start replayed")
	}
	f.podUID = "pod-uid"
	f.mu.Unlock()
	if _, err = executor.Observe(ctx, attempt.ID); err != nil {
		t.Fatal("readback", err)
	}
	release := &controlledReleaseFixture{coordinator: control}
	consumer := NewResultConsumer(db, executor, release)
	switch mode {
	case "interrupted-bundle-download":
		// Audit finding 1: the dropped download leaves no verified bytes; the
		// next pass of the unchanged Collect sequence transfers again into the
		// same custody key instead of failing forever.
		f.mu.Lock()
		f.truncateBundles = 1
		f.mu.Unlock()
		if _, err := consumer.Complete(ctx, CompletionInput{TaskID: task.ID, AttemptID: attempt.ID, Branch: branch, ValidationCommand: []string{"true"}}); err == nil {
			t.Fatal("interrupted download completed")
		}
		f.mu.Lock()
		f.bundles = 0
		f.mu.Unlock()
	case "digest-matching-invalid-bundle":
		// Audit finding 4 and review item 2: the invalid result becomes a
		// terminal attempt failure. The observation loop then stops observing
		// it, the worker and its capacity are released exactly once through
		// the maintenance path, and no download is repeated.
		release.completes = db
		maintenance, err := NewExecutionMaintenance(db, control, release)
		if err != nil {
			t.Fatal(err)
		}
		loop := NewObservationLoop(db, consumer).WithMaintenance(maintenance)
		// A custody read failure (not a verdict) leaves the attempt running.
		if err := os.Chmod(custodyRoot, 0750); err != nil {
			t.Fatal(err)
		}
		report, err := loop.RunOnce(ctx)
		if err != nil || report.Inspected != 1 || report.Failed != 0 || len(report.Errors) != 1 || errors.Is(report.Errors[0], controllercustody.ErrResultInvalid) {
			t.Fatalf("custody read failure: report=%+v err=%v", report, err)
		}
		if _, err := db.GetExecutionMaintenance(ctx, task.ID, attempt.ID); !errors.Is(err, store.ErrExecutionProtocolNotFound) {
			t.Fatalf("read failure queued a terminal outcome: %v", err)
		}
		if a, err := db.GetAttempt(ctx, task.ID, attempt.ID); err != nil || a.State == domain.AttemptExecutionFailed {
			t.Fatalf("read failure failed the attempt: %v %v", a.State, err)
		}
		if err := os.Chmod(custodyRoot, 0700); err != nil {
			t.Fatal(err)
		}
		report, err = loop.RunOnce(ctx)
		if err != nil || report.Inspected != 1 || report.Failed != 1 || len(report.Errors) != 1 || !errors.Is(report.Errors[0], controllercustody.ErrResultInvalid) {
			t.Fatalf("invalid result pass: report=%+v err=%v", report, err)
		}
		for i := 0; i < 3; i++ {
			if report, err = loop.RunOnce(ctx); err != nil || report.Inspected != 0 {
				t.Fatalf("pass %d after the verdict: report=%+v err=%v", i, report, err)
			}
		}
		a, err := db.GetAttempt(ctx, task.ID, attempt.ID)
		if err != nil || a.State != domain.AttemptExecutionFailed {
			t.Fatalf("attempt state %v %v", a.State, err)
		}
		tk, err := db.GetTask(ctx, task.ID)
		if err != nil || tk.State != domain.TaskFailed {
			t.Fatalf("task state %v %v", tk.State, err)
		}
		m, err := db.GetExecutionMaintenance(ctx, task.ID, attempt.ID)
		if err != nil || m.RequestKey != store.ResultInvalidReason+"-"+f.sealed.SealID || m.State != "SETTLED" || m.CleanupState != "DONE" {
			t.Fatalf("terminal record %+v %v", m, err)
		}
		entries, err := os.ReadDir(custodyRoot)
		if err != nil || len(entries) != 1 {
			t.Fatalf("custody keys %d %v", len(entries), err)
		}
		if _, err := os.Stat(filepath.Join(custodyRoot, entries[0].Name(), "invalid.json")); err != nil {
			t.Fatalf("custody reservation not settled: %v", err)
		}
		f.mu.Lock()
		if f.bundles != 1 || f.seals != 1 || f.stops != 1 || release.calls != 1 {
			t.Errorf("effects: bundle=%d seal=%d stop=%d release=%d", f.bundles, f.seals, f.stops, release.calls)
		}
		f.mu.Unlock()
		_, next, err := db.RetryTaskWithRoute(ctx, task.ID, "worker", store.AttemptRouteSnapshot{Mode: string(route.Mode), Generation: 1, Role: string(route.Role), Provider: route.Provider, Model: route.Model, WireAPI: string(route.WireAPI), ReasoningEffort: route.ReasoningEffort, BaseURL: route.BaseURL, SecretName: route.SecretName, SecretKey: route.SecretKey})
		if err != nil || next.ID == attempt.ID {
			t.Fatalf("retry did not create a fresh attempt: %v", err)
		}
		return
	}
	completed, err := consumer.Complete(ctx, CompletionInput{TaskID: task.ID, AttemptID: attempt.ID, Branch: branch, ValidationCommand: []string{"true"}})
	if err != nil {
		t.Fatal("complete", err)
	}
	if completed.CommitSHA != tip || release.calls != 1 {
		t.Fatal("completion lacks release")
	}
	f.mu.Lock()
	if f.starts != 1 || f.seals != 1 || f.bundles != 1 || f.deletes != 1 {
		t.Errorf("effects: start=%d seal=%d bundle=%d delete=%d", f.starts, f.seals, f.bundles, f.deletes)
	}
	f.mu.Unlock()
	api.Close()
	if err = os.Rename(source, source+"-offline"); err != nil {
		t.Fatal(err)
	}
	freshObjects, err := controllercustody.New(custodyRoot, "/usr/bin/git", uint32(os.Geteuid()))
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	freshDB, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer freshDB.Close()
	fresh, err := k3s.NewWorkerCoordinator(runtime, freshDB, resolver, freshObjects, signer, "key-1")
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := fresh.Verify(ctx, task.ID, attempt.ID)
	if err != nil || receipt.Sealed.Artifact.Result != tip {
		t.Fatal("cold custody required worker", err)
	}
	in, _ = freshDB.GetExecutionInput(ctx, task.ID, attempt.ID)
	reader, err := freshObjects.OpenBundle(ctx, in.Spec, in.Binding, in.Revision)
	if err != nil {
		t.Fatal(err)
	}
	retained, err := io.ReadAll(reader)
	reader.Close()
	if err != nil {
		t.Fatal(err)
	}
	target := privateFixtureDir(t)
	controlFixtureGit(t, target, "", "init", "--bare", "--template=")
	if err = os.WriteFile(filepath.Join(target, "input.bundle"), retained, 0600); err != nil {
		t.Fatal(err)
	}
	controlFixtureGit(t, target, "", "bundle", "unbundle", "input.bundle")
	controlFixtureGit(t, target, "", "fsck", "--full", "--strict", base, tip)
	if got := controlFixtureGit(t, target, "", "show", tip+":file.txt"); got != "result" {
		t.Fatal("retained object missing")
	}
}
