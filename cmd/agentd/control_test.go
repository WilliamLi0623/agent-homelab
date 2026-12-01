//go:build linux

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/agentd"
	"github.com/WilliamLi0623/agent-homelab/internal/workercontrol"
	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

type fakeControlBackend struct {
	calls            atomic.Int32
	fail             atomic.Bool
	unknown          atomic.Bool
	entered, release chan struct{}
	commit           string
}

func (b *fakeControlBackend) Run(context.Context, string) (string, string, error) {
	b.calls.Add(1)
	if b.entered != nil {
		close(b.entered)
		<-b.release
	}
	if b.unknown.Load() {
		return "", "", errors.New("synthetic-provider-secret")
	}
	if b.fail.Load() {
		return "", "", errExecutionFailed
	}
	return "thread-one", b.commit, nil
}

func TestControlUnknownModelOutcomeFencesLaterTurns(t *testing.T) {
	f := newControlFixture(t)
	f.backend.unknown.Store(true)
	r := receipt(t, f.call(t, "POST", "/v1/start", f.request, nil))
	if r.State != wp.Unknown || r.ErrorCode != "outcome_unknown" {
		t.Fatal("transport loss was reported as a known failure")
	}
	next := f.request
	next.Revision = 2
	next.OperationID = "next"
	next.Prompt = "followup"
	if w := f.call(t, "POST", "/v1/messages", next, nil); w.Code != 409 {
		t.Fatal("unknown outcome allowed a subsequent model effect")
	}
	if f.backend.calls.Load() != 1 {
		t.Fatal("unknown outcome repeated model work")
	}
	_ = f.server.Close()
	reopened, e := newControlServer(context.Background(), f.cfg)
	if e != nil {
		t.Fatal(e)
	}
	defer reopened.Close()
	f.server = reopened
	if r = receipt(t, f.call(t, "GET", "/v1/operations/start-one", nil, nil)); r.State != wp.Unknown {
		t.Fatal("restart lost UNKNOWN fence")
	}
}
func (b *fakeControlBackend) Close() error { return nil }

type controlFixture struct {
	server  *controlServer
	cfg     controlConfig
	request wp.TurnRequest
	signer  *workercontrol.Signer
	backend *fakeControlBackend
	setups  *atomic.Int32
}

func privateControlDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if e := os.Chmod(dir, 0700); e != nil {
		t.Fatal(e)
	}
	return dir
}

func newControlFixture(t *testing.T) *controlFixture {
	t.Helper()
	spec := wp.Spec{Version: 1, TaskID: "task-one", AttemptID: "attempt-one", Repository: "example/project", RepositoryIdentity: "sha256:" + strings.Repeat("a", 64), RequestedRef: "main", CanonicalRef: "refs/heads/main", BaseCommit: strings.Repeat("b", 40), ObjectFormat: "sha1", Branch: wp.ExpectedBranch("task-one", "attempt-one"), ValidationCommand: []string{"true"}, InitialPromptSHA256: wp.Hash([]byte("initial")), RouteSHA256: strings.Repeat("c", 64)}
	digest, e := spec.Digest()
	if e != nil {
		t.Fatal(e)
	}
	id := workercontrol.Identity{TaskID: spec.TaskID, AttemptID: spec.AttemptID, SpecSHA256: digest, KeyID: "key-one"}
	key := make([]byte, 32)
	if _, e = rand.Read(key); e != nil {
		t.Fatal(e)
	}
	signer, e := workercontrol.NewSigner(id.KeyID, key)
	if e != nil {
		t.Fatal(e)
	}
	verifier, _ := signer.Verifier(id)
	backend := &fakeControlBackend{commit: strings.Repeat("d", 40)}
	setups := &atomic.Int32{}
	cfg := controlConfig{identity: id, verifier: verifier, podUID: "pod-one", root: privateControlDir(t), workspace: filepath.Join(t.TempDir(), "attempt-one"), factory: func(context.Context, wp.TurnRequest) (controlBackend, error) { setups.Add(1); return backend, nil }}
	server, e := newControlServer(context.Background(), cfg)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = server.Close() })
	return &controlFixture{server: server, cfg: cfg, signer: signer, backend: backend, setups: setups, request: wp.TurnRequest{Version: 1, Spec: spec, Binding: wp.Binding{TaskID: id.TaskID, AttemptID: id.AttemptID, SpecSHA256: id.SpecSHA256, KeyID: id.KeyID, JobUID: "job-one", PodUID: "pod-one"}, OperationID: "start-one", Revision: 1, Prompt: "initial"}}
}
func (f *controlFixture) call(t *testing.T, method, path string, value any, mutate func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	var body io.Reader
	if value != nil {
		body = strings.NewReader(string(encodeControl(value)))
	}
	r := httptest.NewRequest(method, path, body)
	if e := f.signer.AuthorizeRequest(r, f.cfg.identity); e != nil {
		t.Fatal(e)
	}
	r.Header.Set(headerPodUID, f.cfg.podUID)
	r.Header.Set(headerJobUID, f.request.Binding.JobUID)
	if mutate != nil {
		mutate(r)
	}
	w := httptest.NewRecorder()
	f.server.ServeHTTP(w, r)
	return w
}
func receipt(t *testing.T, w *httptest.ResponseRecorder) wp.TurnReceipt {
	t.Helper()
	var r wp.TurnReceipt
	if w.Code != 200 || wp.DecodeCanonical(w.Body.Bytes(), &r) != nil {
		t.Fatalf("invalid turn response status=%d", w.Code)
	}
	return r
}

type unreadableBody struct{}

func (unreadableBody) Read([]byte) (int, error) { panic("unauthorized body was read") }
func (unreadableBody) Close() error             { return nil }

func TestControlIdleAndEveryRouteAuthenticatesBeforeBodyAndEffects(t *testing.T) {
	t.Setenv("CODEX_AGENTD_REQUEST", `{"prompt":"must not execute"}`)
	f := newControlFixture(t)
	for _, path := range []string{"/v1/healthz", "/v1/start", "/v1/messages", "/v1/result", "/v1/operations/start-one", "/v1/seal", "/v1/seals/seal-one", "/v1/bundle/" + strings.Repeat("a", 64), "/unknown"} {
		for _, mutate := range []func(*http.Request){func(r *http.Request) { r.Header.Del(workercontrol.HeaderAuthorization) }, func(r *http.Request) { r.Header.Set(headerPodUID, "pod-two") }, func(r *http.Request) { r.Header.Add(headerPodUID, "pod-one") }, func(r *http.Request) { r.Header[strings.ToLower(headerJobUID)] = []string{"job-one"} }, func(r *http.Request) { r.Header.Set(headerJobUID, "job-one,job-one") }, func(r *http.Request) { r.Header.Set("Upgrade", "websocket") }} {
			w := f.call(t, http.MethodPost, path, nil, func(r *http.Request) { mutate(r); r.Body = unreadableBody{} })
			if w.Code != 401 {
				t.Fatalf("authorization status=%d path=%s", w.Code, path)
			}
		}
	}
	if f.setups.Load() != 0 || f.backend.calls.Load() != 0 {
		t.Fatal("idle or refused requests performed effects")
	}
	if w := f.call(t, http.MethodGet, "/v1/healthz", nil, nil); w.Code != 200 {
		t.Fatal("authenticated health refused")
	}
	if w := f.call(t, http.MethodGet, "/v1/result", nil, nil); w.Code != 404 {
		t.Fatal("idle worker invented a result")
	}
}

func TestControlDuplicateIntentNeverExecutesTwice(t *testing.T) {
	f := newControlFixture(t)
	f.backend.entered = make(chan struct{})
	f.backend.release = make(chan struct{})
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- f.call(t, http.MethodPost, "/v1/start", f.request, nil) }()
	<-f.backend.entered
	if r := receipt(t, f.call(t, http.MethodPost, "/v1/start", f.request, nil)); r.State != wp.Running {
		t.Fatal("in-flight duplicate did not read existing state")
	}
	changed := f.request
	changed.OperationID = "start-two"
	if w := f.call(t, http.MethodPost, "/v1/start", changed, nil); w.Code != 409 {
		t.Fatal("concurrent distinct initial operation accepted")
	}
	close(f.backend.release)
	first := receipt(t, <-done)
	if first.State != wp.Succeeded || first.ValidateFor(f.request.Binding, 1, f.request.OperationID) != nil {
		t.Fatal("successful turn receipt invalid")
	}
	if r := receipt(t, f.call(t, http.MethodPost, "/v1/start", f.request, nil)); string(encodeControl(r)) != string(encodeControl(first)) {
		t.Fatal("duplicate changed terminal receipt")
	}
	if f.setups.Load() != 1 || f.backend.calls.Load() != 1 {
		t.Fatal("duplicate repeated execution")
	}
	if w := f.call(t, http.MethodGet, "/v1/result", nil, func(r *http.Request) { r.Header.Set(headerJobUID, "job-other") }); w.Code != 401 {
		t.Fatal("job pin was not enforced")
	}
}

func TestControlFailedContinuationDoesNotExposeOldSuccess(t *testing.T) {
	f := newControlFixture(t)
	first := receipt(t, f.call(t, "POST", "/v1/start", f.request, nil))
	if first.State != wp.Succeeded {
		t.Fatal("initial turn failed")
	}
	f.backend.fail.Store(true)
	next := f.request
	next.OperationID = "message-two"
	next.Revision = 2
	next.Prompt = "follow-up"
	failed := receipt(t, f.call(t, "POST", "/v1/messages", next, nil))
	if failed.State != wp.Failed || failed.CommitSHA != "" || failed.ErrorCode != "execution_failed" {
		t.Fatal("continuation failure retained success")
	}
	current := receipt(t, f.call(t, "GET", "/v1/result", nil, nil))
	if current.State != wp.Failed || current.Revision != 2 || current.CommitSHA != "" {
		t.Fatal("latest result returned older success")
	}
	next.Prompt = "changed"
	if w := f.call(t, "POST", "/v1/messages", next, nil); w.Code != 409 || strings.Contains(w.Body.String(), "synthetic-provider-secret") {
		t.Fatal("same operation changed its request or leaked diagnostics")
	}
	if f.backend.calls.Load() != 2 {
		t.Fatal("request conflict caused execution")
	}
}

func TestControlRestartReadsOriginalReceiptAndNeverReplays(t *testing.T) {
	f := newControlFixture(t)
	original := receipt(t, f.call(t, "POST", "/v1/start", f.request, nil))
	if e := f.server.Close(); e != nil {
		t.Fatal(e)
	}
	reopened, e := newControlServer(context.Background(), f.cfg)
	if e != nil {
		t.Fatal(e)
	}
	defer reopened.Close()
	f.server = reopened
	got := receipt(t, f.call(t, "GET", "/v1/operations/start-one", nil, nil))
	if string(encodeControl(got)) != string(encodeControl(original)) {
		t.Fatal("restart changed original receipt")
	}
	if r := receipt(t, f.call(t, "POST", "/v1/start", f.request, nil)); r.State != wp.Succeeded {
		t.Fatal("restart duplicate lost receipt")
	}
	next := f.request
	next.Revision = 2
	next.OperationID = "next"
	next.Prompt = "followup"
	if w := f.call(t, "POST", "/v1/messages", next, nil); w.Code != 409 {
		t.Fatal("restart resumed execution without backend recovery")
	}
	if f.setups.Load() != 1 || f.backend.calls.Load() != 1 {
		t.Fatal("cold restart replayed execution")
	}
}

func TestControlInterruptedIntentStaysUnknown(t *testing.T) {
	f := newControlFixture(t)
	hash, _ := f.request.Digest()
	if e := f.server.store.Create(turnName(1, "intent"), encodeControl(makeTurnIntent(f.request, hash, f.cfg.verifier))); e != nil {
		t.Fatal(e)
	}
	_ = f.server.Close()
	reopened, e := newControlServer(context.Background(), f.cfg)
	if e != nil {
		t.Fatal(e)
	}
	defer reopened.Close()
	f.server = reopened
	if r := receipt(t, f.call(t, "POST", "/v1/start", f.request, nil)); r.State != wp.Unknown || r.ErrorCode != "outcome_unknown" {
		t.Fatal("interrupted intent was not UNKNOWN")
	}
	if f.setups.Load() != 0 || f.backend.calls.Load() != 0 {
		t.Fatal("interrupted intent replayed")
	}
}

func TestControlSealIntentFencesMessagesEvenWhenExportIsUnknown(t *testing.T) {
	f := newControlFixture(t)
	_ = receipt(t, f.call(t, "POST", "/v1/start", f.request, nil))
	entered, release := make(chan struct{}), make(chan struct{})
	f.server.cfg.export = func(context.Context, wp.Artifact) (wp.Artifact, error) {
		close(entered)
		<-release
		return wp.Artifact{}, errControl
	}
	seal := wp.SealRequest{Version: 1, Binding: f.request.Binding, OperationID: "seal-one", Revision: 1, TurnID: f.request.OperationID}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- f.call(t, "POST", "/v1/seal", seal, nil) }()
	<-entered
	next := f.request
	next.Revision = 2
	next.OperationID = "next"
	next.Prompt = "followup"
	if w := f.call(t, "POST", "/v1/messages", next, nil); w.Code != 409 {
		t.Fatal("message crossed durable seal fence")
	}
	close(release)
	w := <-done
	var result wp.SealedResult
	if w.Code != 200 || wp.DecodeCanonical(w.Body.Bytes(), &result) != nil || result.State != wp.Unknown {
		t.Fatal("export failure invented sealed success")
	}
	if w := f.call(t, "POST", "/v1/seal", seal, nil); w.Code != 200 {
		t.Fatal("duplicate seal did not read existing intent")
	}
	if f.backend.calls.Load() != 1 {
		t.Fatal("seal race started another model turn")
	}
}

func TestControlRejectsNonCanonicalAndMismatchedBodies(t *testing.T) {
	f := newControlFixture(t)
	for _, raw := range []string{string(encodeControl(f.request)) + "\n", `{"version":1,"version":1}`, strings.Repeat("x", wp.MaxControlBody+1)} {
		w := f.call(t, "POST", "/v1/start", nil, func(r *http.Request) { r.Body = io.NopCloser(strings.NewReader(raw)) })
		if w.Code != 400 {
			t.Fatal("malformed body accepted")
		}
	}
	changed := f.request
	changed.Binding.PodUID = "pod-two"
	if w := f.call(t, "POST", "/v1/start", changed, nil); w.Code != 400 {
		t.Fatal("body overrode pinned pod identity")
	}
	if f.setups.Load() != 0 {
		t.Fatal("invalid input reached setup")
	}
}

func TestProductionBackendRequiresExplicitSuccessfulTerminalBeforeCommit(t *testing.T) {
	for _, event := range []agentd.Event{{Method: "turn/completed"}, {Method: "turn/completed", Params: json.RawMessage(`{"turn":{"status":"failed"}}`)}, {Method: "turn/completed", Params: json.RawMessage(`{"turn":{"status":"completed","error":{"message":"hidden"}}}`)}, {Method: "turn/started"}} {
		calls := 0
		b := &productionBackend{runner: &terminalRunner{events: []agentd.Event{event}}, commit: func(context.Context) (string, error) { calls++; return strings.Repeat("a", 40), nil }}
		if _, _, e := b.Run(context.Background(), "synthetic"); e == nil || calls != 0 {
			t.Fatal("unsuccessful terminal reached validation/commit")
		}
	}
	calls := 0
	b := &productionBackend{runner: &terminalRunner{events: []agentd.Event{{Method: "turn/completed", Params: json.RawMessage(`{"threadId":"thread","turn":{"id":"turn-one","status":"completed"}}`)}}}, commit: func(context.Context) (string, error) { calls++; return strings.Repeat("a", 40), nil }}
	if _, _, e := b.Run(context.Background(), "synthetic"); e != nil || calls != 1 {
		t.Fatal("explicit successful terminal rejected")
	}
}

type terminalRunner struct{ events []agentd.Event }

func (r *terminalRunner) expectedTurnID() string { return "turn-one" }

func (r *terminalRunner) StartNewTurn(context.Context, string) (string, []agentd.Event, error) {
	return "thread", r.events, nil
}
func (r *terminalRunner) ResumeThread(context.Context, string) error { return nil }
func (r *terminalRunner) StartTurn(context.Context, string, string) (string, error) {
	return "turn", nil
}
func (r *terminalRunner) CollectTurnEvents(context.Context) ([]agentd.Event, error) {
	return r.events, nil
}

func TestProductionBackendRejectsForeignOrStaleTerminal(t *testing.T) {
	for _, raw := range []string{`{"threadId":"other-thread","turn":{"id":"turn-one","status":"completed"}}`, `{"threadId":"thread","turn":{"id":"older-turn","status":"completed"}}`} {
		calls := 0
		b := &productionBackend{runner: &terminalRunner{events: []agentd.Event{{Method: "turn/completed", Params: json.RawMessage(raw)}}}, commit: func(context.Context) (string, error) { calls++; return strings.Repeat("a", 40), nil }}
		if _, _, e := b.Run(context.Background(), "synthetic"); e == nil || calls != 0 {
			t.Fatal("foreign or stale terminal allowed current result")
		}
	}
}

func TestNativeRunnerBindsTerminalToReturnedTurnID(t *testing.T) {
	input := strings.NewReader("{\"id\":1,\"result\":{}}\n{\"id\":2,\"result\":{\"thread\":{\"id\":\"native-thread\"}}}\n{\"id\":3,\"result\":{\"turn\":{\"id\":\"native-turn\"}}}\n{\"method\":\"turn/completed\",\"params\":{\"threadId\":\"native-thread\",\"turn\":{\"id\":\"native-turn\",\"status\":\"completed\"}}}\n")
	var output bytes.Buffer
	calls := 0
	b := &productionBackend{runner: &boundClientRunner{client: agentd.NewClient(input, &output)}, commit: func(context.Context) (string, error) { calls++; return strings.Repeat("a", 40), nil }}
	if thread, _, e := b.Run(context.Background(), "synthetic"); e != nil || thread != "native-thread" || calls != 1 {
		t.Fatal("native current-turn terminal was not accepted")
	}
}

func TestToolLoopContinuationTracksCurrentResponse(t *testing.T) {
	calls := 0
	b := &productionBackend{runner: &cyclingToolRunner{}, toolLoop: true, commit: func(context.Context) (string, error) { calls++; return strings.Repeat("a", 40), nil }}
	for i := 0; i < 3; i++ {
		if _, _, e := b.Run(context.Background(), "synthetic"); e != nil {
			t.Fatal("tool-loop continuation resumed an old response")
		}
	}
	if calls != 3 {
		t.Fatal("tool-loop failed to validate each successful turn")
	}
}

type cyclingToolRunner struct {
	id     string
	number int
}

func (r *cyclingToolRunner) next() { r.number++; r.id = fmt.Sprintf("response-%d", r.number) }
func (r *cyclingToolRunner) events() []agentd.Event {
	b, _ := json.Marshal(map[string]string{"id": r.id})
	return []agentd.Event{{Method: "muse.tool_call"}, {Method: "muse.completed", Params: b}}
}
func (r *cyclingToolRunner) StartNewTurn(context.Context, string) (string, []agentd.Event, error) {
	r.next()
	return r.id, r.events(), nil
}
func (r *cyclingToolRunner) ResumeThread(_ context.Context, id string) error {
	if id != r.id {
		return errControl
	}
	return nil
}
func (r *cyclingToolRunner) StartTurn(context.Context, string, string) (string, error) {
	r.next()
	return r.id, nil
}
func (r *cyclingToolRunner) CollectTurnEvents(context.Context) ([]agentd.Event, error) {
	return r.events(), nil
}

func TestControlPartialIntentRefusesStartup(t *testing.T) {
	f := newControlFixture(t)
	_ = f.server.Close()
	if e := os.WriteFile(filepath.Join(f.cfg.root, turnName(1, "intent")+".pending"), []byte("partial"), 0600); e != nil {
		t.Fatal(e)
	}
	if c, e := newControlServer(context.Background(), f.cfg); e == nil {
		c.Close()
		t.Fatal("partial journal intent permitted clean startup")
	}
	if f.setups.Load() != 0 {
		t.Fatal("partial intent performed setup")
	}
}

func TestControlIntentPersistenceFailurePreventsSetup(t *testing.T) {
	f := newControlFixture(t)
	if e := os.WriteFile(filepath.Join(f.cfg.root, turnName(1, "intent")+".pending"), []byte("retained failure"), 0600); e != nil {
		t.Fatal(e)
	}
	if w := f.call(t, "POST", "/v1/start", f.request, nil); w.Code != 503 {
		t.Fatal("failed journal publication was accepted")
	}
	if f.setups.Load() != 0 || f.backend.calls.Load() != 0 {
		t.Fatal("execution preceded durable intent")
	}
}

func TestControlJournalRetainsHashWithoutPrompt(t *testing.T) {
	f := newControlFixture(t)
	f.request.Prompt = "synthetic-private-prompt-marker"
	f.request.Spec.InitialPromptSHA256 = wp.Hash([]byte(f.request.Prompt))
	f.rebind(t)
	if r := receipt(t, f.call(t, "POST", "/v1/start", f.request, nil)); r.State != wp.Succeeded {
		t.Fatal("fixture failed")
	}
	raw, e := os.ReadFile(filepath.Join(f.cfg.root, turnName(1, "intent")))
	if e != nil || strings.Contains(string(raw), f.request.Prompt) {
		t.Fatal("journal retained raw prompt")
	}
	var intent turnIntent
	if wp.DecodeCanonical(raw, &intent) != nil {
		t.Fatal("journal not canonical")
	}
	hash, _ := f.request.Digest()
	if intent.Hash != hash || intent.Binding != f.request.Binding || intent.Verifier != f.cfg.verifier {
		t.Fatal("journal lost bound request identity")
	}
}

func TestControlRestartRejectsVerifierRotationUnderSameKeyID(t *testing.T) {
	f := newControlFixture(t)
	_ = receipt(t, f.call(t, "POST", "/v1/start", f.request, nil))
	_ = f.server.Close()
	changed := f.cfg
	changed.verifier = strings.Repeat("f", 64)
	if c, e := newControlServer(context.Background(), changed); e == nil {
		c.Close()
		t.Fatal("restart accepted a different verifier for the same key ID")
	}
}

func TestControlOrphanReceiptRefusesStartup(t *testing.T) {
	f := newControlFixture(t)
	_ = f.server.Close()
	if e := os.WriteFile(filepath.Join(f.cfg.root, turnName(1, "receipt")), []byte("orphan"), 0600); e != nil {
		t.Fatal(e)
	}
	if c, e := newControlServer(context.Background(), f.cfg); e == nil {
		c.Close()
		t.Fatal("orphan outcome was treated as a clean journal")
	}
}
