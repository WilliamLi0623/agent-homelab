package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/workerartifact"
	"github.com/WilliamLi0623/agent-homelab/internal/workercontrol"
	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

const headerPodUID = "X-Homelab-Pod-UID"
const headerJobUID = "X-Homelab-Job-UID"

var errControl = errors.New("worker control unavailable")

type controlBackend interface {
	Run(context.Context, string) (string, string, error)
	Close() error
}
type backendFactory func(context.Context, wp.TurnRequest) (controlBackend, error)
type controlConfig struct {
	identity                                     workercontrol.Identity
	verifier, podUID, root, workspace, gitBinary string
	factory                                      backendFactory
	export                                       func(context.Context, wp.Artifact) (wp.Artifact, error)
	quiesce                                      func(context.Context, <-chan struct{}) error
	stopTimeout                                  time.Duration
	// toolCheck runs once before the control server accepts a turn. A
	// failure keeps the server up and refuses every turn as setup_failed with
	// its enumerated detail, so the Controller records it durably.
	toolCheck   func(context.Context) error
	diagnostics io.Writer
}
type turnIntent struct {
	Version     int        `json:"version"`
	Binding     wp.Binding `json:"binding"`
	Spec        wp.Spec    `json:"spec"`
	OperationID string     `json:"operation_id"`
	Revision    int64      `json:"revision"`
	Hash        string     `json:"hash"`
	Verifier    string     `json:"verifier"`
}

func makeTurnIntent(r wp.TurnRequest, hash, verifier string) turnIntent {
	return turnIntent{Version: r.Version, Binding: r.Binding, Spec: r.Spec, OperationID: r.OperationID, Revision: r.Revision, Hash: hash, Verifier: verifier}
}
func (i turnIntent) valid() bool {
	return i.Version == wp.Version && i.Binding.MatchesSpec(i.Spec) && wp.ValidID(i.OperationID) && i.Revision > 0 && i.Revision <= 4096 && wp.ValidDigest(i.Hash) && wp.ValidDigest(i.Verifier)
}

type controlTurn struct {
	intent  turnIntent
	receipt wp.TurnReceipt
}
type controlServer struct {
	ctx         context.Context
	workCtx     context.Context
	cancelWork  context.CancelFunc
	active      sync.WaitGroup
	stopRequest *wp.StopRequest
	stopReceipt wp.StopReceipt
	cfg         controlConfig
	guard       *workercontrol.Guard
	store       *workerartifact.Storage
	mu          sync.Mutex
	turns       map[string]*controlTurn
	latest      *controlTurn
	binding     wp.Binding
	backend     controlBackend
	recovered   bool
	sealRequest *wp.SealRequest
	sealed      *wp.SealedResult
	toolFailure string
}

func newControlServer(ctx context.Context, cfg controlConfig) (*controlServer, error) {
	guard, e := workercontrol.NewGuard(cfg.identity, cfg.verifier)
	if e != nil || !wp.ValidID(cfg.podUID) || cfg.factory == nil {
		return nil, errControl
	}
	store, e := workerartifact.Open(cfg.root, cfg.workspace)
	if e != nil {
		return nil, errControl
	}
	workCtx, cancelWork := context.WithCancel(ctx)
	c := &controlServer{ctx: ctx, workCtx: workCtx, cancelWork: cancelWork, cfg: cfg, guard: guard, store: store, turns: map[string]*controlTurn{}}
	if c.recover() != nil {
		cancelWork()
		store.Close()
		return nil, errControl
	}
	if cfg.toolCheck != nil {
		if e := cfg.toolCheck(ctx); e != nil {
			c.toolFailure = setupDetailFor(e)
			c.diagnostic("agentd: tool preflight failed detail=%s\n", c.toolFailure)
		}
	}
	return c, nil
}

// diagnostic writes one fixed-format line; arguments are enumerated tokens
// and integers only, never paths, URLs, Git output or credentials.
func (c *controlServer) diagnostic(format string, args ...any) {
	w := c.cfg.diagnostics
	if w == nil {
		w = os.Stderr
	}
	_, _ = fmt.Fprintf(w, format, args...)
}

// detailPeer reports whether the caller declared that it decodes
// TurnReceipt.ErrorDetail. Absent or unrecognized means an older Controller.
func detailPeer(h http.Header) bool {
	found := false
	for key, values := range h {
		if strings.EqualFold(key, wp.HeaderReceiptDetail) {
			if found || len(values) != 1 || values[0] != wp.ReceiptDetailVersion {
				return false
			}
			found = true
		}
	}
	return found
}
func (c *controlServer) Close() error {
	c.cancelWork()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.backend != nil {
		_ = c.backend.Close()
	}
	return c.store.Close()
}
func turnName(revision int64, suffix string) string {
	return fmt.Sprintf("turn-%010d.%s", revision, suffix)
}
func encodeControl(value any) []byte { b, _ := json.Marshal(value); return b }
func (c *controlServer) bindingOK(b wp.Binding) bool {
	return b.TaskID == c.cfg.identity.TaskID && b.AttemptID == c.cfg.identity.AttemptID && b.SpecSHA256 == c.cfg.identity.SpecSHA256 && b.KeyID == c.cfg.identity.KeyID && b.PodUID == c.cfg.podUID && b.Validate() == nil
}
func (c *controlServer) recover() error {
	names, e := c.store.Names()
	if e != nil {
		return errControl
	}
	sort.Strings(names)
	for _, name := range names {
		if strings.HasPrefix(name, "turn-") && strings.HasSuffix(name, ".intent") {
			raw, e := c.store.Read(name, wp.MaxControlBody)
			var intent turnIntent
			if e != nil || wp.DecodeCanonical(raw, &intent) != nil || !intent.valid() || !c.bindingOK(intent.Binding) || intent.Verifier != c.cfg.verifier {
				return errControl
			}
			revision := int64(len(c.turns) + 1)
			if intent.Revision != revision || name != turnName(revision, "intent") || c.turns[intent.OperationID] != nil || (revision > 1 && intent.Binding != c.binding) {
				return errControl
			}
			if c.latest != nil && c.latest.receipt.State != wp.Succeeded && c.latest.receipt.State != wp.Failed {
				return errControl
			}
			receipt := wp.TurnReceipt{Version: wp.Version, Binding: intent.Binding, OperationID: intent.OperationID, Revision: revision, State: wp.Unknown, ErrorCode: "outcome_unknown"}
			data, readErr := c.store.Read(turnName(revision, "receipt"), wp.MaxMetadata)
			if readErr == nil {
				receipt = wp.TurnReceipt{}
				if wp.DecodeCanonical(data, &receipt) != nil || receipt.ValidateFor(intent.Binding, revision, intent.OperationID) != nil || (receipt.State != wp.Succeeded && receipt.State != wp.Failed && receipt.State != wp.Cancelled && receipt.State != wp.Unknown) {
					return errControl
				}
			} else if !errors.Is(readErr, workerartifact.ErrMissing) {
				return errControl
			}
			turn := &controlTurn{intent: intent, receipt: receipt}
			c.turns[intent.OperationID] = turn
			c.latest = turn
			c.binding = intent.Binding
			c.recovered = true
		} else if strings.HasSuffix(name, ".intent.pending") {
			return errControl
		} else if name == "cancel.intent" || name == "cancel.receipt" || name == "cancel.receipt.pending" {
			continue
		} else if name == "seal.intent" || name == "seal.receipt" || name == "seal.receipt.pending" || name == "bundle.pending" || name == "export.pending" || strings.HasPrefix(name, "bundle-") || strings.HasPrefix(name, "turn-") && (strings.HasSuffix(name, ".receipt") || strings.HasSuffix(name, ".receipt.pending")) {
			continue
		} else {
			return errControl
		}
	}
	raw, e := c.store.Read("seal.intent", wp.MaxMetadata)
	if e == nil {
		var request wp.SealRequest
		if wp.DecodeCanonical(raw, &request) != nil || request.Validate() != nil || c.latest == nil || request.Binding != c.binding || request.Revision != c.latest.receipt.Revision || request.TurnID != c.latest.receipt.OperationID || c.latest.receipt.State != wp.Succeeded {
			return errControl
		}
		c.sealRequest = &request
		raw, e = c.store.Read("seal.receipt", wp.MaxMetadata)
		if e == nil {
			var result wp.SealedResult
			if wp.DecodeCanonical(raw, &result) != nil || result.SealID != request.OperationID || result.TurnID != request.TurnID || result.ValidateFor(c.latest.intent.Spec, request) != nil {
				return errControl
			}
			f, e := c.store.Bundle(result.Artifact.SHA256, result.Artifact.Size)
			if e != nil {
				return errControl
			}
			f.Close()
			c.sealed = &result
		} else if !errors.Is(e, workerartifact.ErrMissing) {
			return errControl
		}
	} else if !errors.Is(e, workerartifact.ErrMissing) {
		return errControl
	}
	validTurnFiles := make(map[string]bool, len(c.turns)*3)
	for _, turn := range c.turns {
		revision := turn.receipt.Revision
		validTurnFiles[turnName(revision, "intent")] = true
		validTurnFiles[turnName(revision, "receipt")] = true
		if turn.receipt.State == wp.Unknown {
			validTurnFiles[turnName(revision, "receipt")+".pending"] = true
		}
	}
	for _, name := range names {
		if strings.HasPrefix(name, "turn-") {
			if !validTurnFiles[name] {
				return errControl
			}
		} else if strings.HasPrefix(name, "cancel.") {
			continue
		} else if c.sealRequest == nil {
			return errControl
		}
	}
	return c.recoverStop()
}

func exactControlHeader(h http.Header, name string) (string, bool) {
	seen := false
	value := ""
	for key, values := range h {
		if strings.EqualFold(key, name) {
			if seen || len(values) != 1 || !wp.ValidID(values[0]) {
				return "", false
			}
			seen = true
			value = values[0]
		}
	}
	return value, seen
}
func (c *controlServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if c == nil || c.guard.Authorize(r) != nil {
		writeHTTPError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	pod, pok := exactControlHeader(r.Header, headerPodUID)
	job, jok := exactControlHeader(r.Header, headerJobUID)
	c.mu.Lock()
	pinned := c.binding.JobUID
	c.mu.Unlock()
	if !pok || !jok || pod != c.cfg.podUID || (pinned != "" && pinned != job) {
		writeHTTPError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	path := r.URL.Path
	switch {
	case path == "/v1/stop" && r.Method == http.MethodPost:
		var req wp.StopRequest
		if !decodeControlBody(w, r, &req) || req.Validate() != nil || !c.bindingOK(req.Binding) || req.Binding.JobUID != job {
			writeHTTPError(w, 400, "invalid stop request")
			return
		}
		c.stop(w, req)
	case strings.HasPrefix(path, "/v1/cancellations/") && r.Method == http.MethodGet:
		id := strings.TrimPrefix(path, "/v1/cancellations/")
		c.mu.Lock()
		defer c.mu.Unlock()
		if !wp.ValidID(id) || c.stopRequest == nil || c.stopRequest.OperationID != id {
			writeHTTPError(w, 404, "stop not found")
			return
		}
		c.writeStop(w)
	case path == "/v1/healthz" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, wp.Health{Version: wp.Version, Binding: wp.Binding{TaskID: c.cfg.identity.TaskID, AttemptID: c.cfg.identity.AttemptID, SpecSHA256: c.cfg.identity.SpecSHA256, KeyID: c.cfg.identity.KeyID, JobUID: job, PodUID: c.cfg.podUID}, Status: "ok"})
	case (path == "/v1/start" || path == "/v1/messages") && r.Method == http.MethodPost:
		var req wp.TurnRequest
		if !decodeControlBody(w, r, &req) || req.Validate() != nil || !c.bindingOK(req.Binding) || req.Binding.JobUID != job || ((path == "/v1/start") != (req.Revision == 1)) {
			writeHTTPError(w, http.StatusBadRequest, "invalid request")
			return
		}
		c.turn(w, req, detailPeer(r.Header))
	case path == "/v1/result" && r.Method == http.MethodGet:
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.stopRequest != nil {
			writeHTTPError(w, 409, "worker stopped")
			return
		}
		if c.latest == nil {
			writeHTTPError(w, http.StatusNotFound, "result not found")
			return
		}
		writeJSON(w, http.StatusOK, c.latest.receipt.ForPeer(detailPeer(r.Header)))
	case strings.HasPrefix(path, "/v1/operations/") && r.Method == http.MethodGet:
		op := strings.TrimPrefix(path, "/v1/operations/")
		c.mu.Lock()
		defer c.mu.Unlock()
		turn := c.turns[op]
		if !wp.ValidID(op) || turn == nil {
			writeHTTPError(w, http.StatusNotFound, "operation not found")
			return
		}
		writeJSON(w, http.StatusOK, turn.receipt.ForPeer(detailPeer(r.Header)))
	case path == "/v1/seal" && r.Method == http.MethodPost:
		var req wp.SealRequest
		if !decodeControlBody(w, r, &req) || req.Validate() != nil || !c.bindingOK(req.Binding) || req.Binding.JobUID != job {
			writeHTTPError(w, http.StatusBadRequest, "invalid request")
			return
		}
		c.seal(w, req)
	case strings.HasPrefix(path, "/v1/seals/") && r.Method == http.MethodGet:
		op := strings.TrimPrefix(path, "/v1/seals/")
		c.mu.Lock()
		defer c.mu.Unlock()
		if !wp.ValidID(op) || c.sealRequest == nil || c.sealRequest.OperationID != op {
			writeHTTPError(w, http.StatusNotFound, "seal not found")
			return
		}
		c.writeSeal(w)
	case strings.HasPrefix(path, "/v1/bundle/") && r.Method == http.MethodGet:
		c.bundle(w, r, strings.TrimPrefix(path, "/v1/bundle/"))
	default:
		writeHTTPError(w, http.StatusNotFound, "route not found")
	}
}
func decodeControlBody(w http.ResponseWriter, r *http.Request, out any) bool {
	if r.Body == nil {
		return false
	}
	defer r.Body.Close()
	raw, e := io.ReadAll(http.MaxBytesReader(w, r.Body, wp.MaxControlBody))
	return e == nil && wp.DecodeCanonical(raw, out) == nil
}
func (c *controlServer) turn(w http.ResponseWriter, req wp.TurnRequest, peerDetail bool) {
	hash, e := req.Digest()
	if e != nil {
		writeHTTPError(w, 400, "invalid request")
		return
	}
	c.mu.Lock()
	if c.stopRequest != nil {
		c.mu.Unlock()
		writeHTTPError(w, 409, "worker stopped")
		return
	}
	if existing := c.turns[req.OperationID]; existing != nil {
		if existing.intent.Hash != hash {
			c.mu.Unlock()
			writeHTTPError(w, 409, "operation conflict")
			return
		}
		receipt := existing.receipt
		c.mu.Unlock()
		writeJSON(w, 200, receipt.ForPeer(peerDetail))
		return
	}
	revision := int64(len(c.turns) + 1)
	if c.sealRequest != nil || c.recovered || req.Revision != revision || (c.latest != nil && (c.latest.receipt.State != wp.Succeeded && c.latest.receipt.State != wp.Failed)) || (c.binding.JobUID != "" && req.Binding != c.binding) || len(c.turns) >= 4096 {
		c.mu.Unlock()
		writeHTTPError(w, 409, "turn conflict")
		return
	}
	intent := makeTurnIntent(req, hash, c.cfg.verifier)
	if c.store.Create(turnName(req.Revision, "intent"), encodeControl(intent)) != nil {
		c.recovered = true
		c.mu.Unlock()
		writeHTTPError(w, 503, "journal unavailable")
		return
	}
	receipt := wp.TurnReceipt{Version: wp.Version, Binding: req.Binding, OperationID: req.OperationID, Revision: req.Revision, State: wp.Running}
	turn := &controlTurn{intent: intent, receipt: receipt}
	c.turns[req.OperationID] = turn
	c.latest = turn
	c.binding = req.Binding
	backend := c.backend
	c.active.Add(1)
	defer c.active.Done()
	c.mu.Unlock()
	code, detail := "", ""
	if c.toolFailure != "" {
		code, detail = "setup_failed", c.toolFailure
	} else if backend == nil {
		backend, e = c.cfg.factory(c.workCtx, req)
		if e != nil || backend == nil {
			code, detail = "setup_failed", setupDetailFor(e)
		} else {
			c.mu.Lock()
			c.backend = backend
			c.mu.Unlock()
		}
	}
	if code == "" {
		receipt.ThreadID, receipt.CommitSHA, e = backend.Run(c.workCtx, req.Prompt)
		if e != nil || !wp.ValidObjectID(receipt.CommitSHA, req.Spec.ObjectFormat) {
			code = "outcome_unknown"
			if errors.Is(e, errExecutionFailed) {
				code = "execution_failed"
			}
			if errors.Is(e, errValidation) {
				code = "validation_failed"
			}
		}
	}
	if code != "" {
		receipt.State = wp.Failed
		if code == "outcome_unknown" {
			receipt.State = wp.Unknown
		}
		receipt.ErrorCode = code
		receipt.CommitSHA = ""
		receipt.ThreadID = ""
		if code == "setup_failed" {
			receipt.ErrorDetail = detail
			c.diagnostic("agentd: setup failed revision=%d detail=%s\n", req.Revision, detail)
		}
	} else {
		receipt.State = wp.Succeeded
		zero := 0
		receipt.ValidationExitCode = &zero
	}
	if receipt.ValidateFor(req.Binding, req.Revision, req.OperationID) != nil {
		receipt = wp.TurnReceipt{Version: wp.Version, Binding: req.Binding, OperationID: req.OperationID, Revision: req.Revision, State: wp.Unknown, ErrorCode: "outcome_unknown"}
	}
	c.mu.Lock()
	if c.stopRequest != nil {
		receipt = wp.TurnReceipt{Version: wp.Version, Binding: req.Binding, OperationID: req.OperationID, Revision: req.Revision, State: wp.Cancelled, ErrorCode: "cancelled"}
	}
	if receipt.State == wp.Unknown || code == "setup_failed" {
		c.recovered = true
	}
	if c.store.Create(turnName(req.Revision, "receipt"), encodeControl(receipt)) != nil {
		receipt.State = wp.Unknown
		receipt.ErrorCode = "outcome_unknown"
		receipt.ErrorDetail = ""
		receipt.CommitSHA = ""
		receipt.ValidationExitCode = nil
		c.recovered = true
	}
	turn.receipt = receipt
	c.mu.Unlock()
	writeJSON(w, 200, receipt.ForPeer(peerDetail))
}
func (c *controlServer) seal(w http.ResponseWriter, req wp.SealRequest) {
	c.mu.Lock()
	if c.stopRequest != nil {
		c.mu.Unlock()
		writeHTTPError(w, 409, "worker stopped")
		return
	}
	if c.sealRequest != nil {
		if *c.sealRequest != req {
			c.mu.Unlock()
			writeHTTPError(w, 409, "seal conflict")
			return
		}
		c.writeSeal(w)
		c.mu.Unlock()
		return
	}
	if c.latest == nil || c.binding != req.Binding || c.latest.receipt.State != wp.Succeeded || c.latest.receipt.Revision != req.Revision || c.latest.receipt.OperationID != req.TurnID {
		c.mu.Unlock()
		writeHTTPError(w, 409, "seal conflict")
		return
	}
	if c.store.Create("seal.intent", encodeControl(req)) != nil {
		c.recovered = true
		c.mu.Unlock()
		writeHTTPError(w, 503, "journal unavailable")
		return
	}
	c.sealRequest = &req
	spec := c.latest.intent.Spec
	commit := c.latest.receipt.CommitSHA
	c.active.Add(1)
	defer c.active.Done()
	c.mu.Unlock()
	export := c.cfg.export
	if export == nil {
		export = func(ctx context.Context, a wp.Artifact) (wp.Artifact, error) {
			return c.store.Export(ctx, c.cfg.gitBinary, c.cfg.workspace, a)
		}
	}
	artifact, e := export(c.workCtx, wp.Artifact{Base: spec.BaseCommit, Result: commit, ObjectFormat: spec.ObjectFormat, Ref: spec.Branch})
	c.mu.Lock()
	defer c.mu.Unlock()
	if e != nil || c.stopRequest != nil {
		c.writeSeal(w)
		return
	}
	result := wp.SealedResult{Version: wp.Version, Binding: req.Binding, Revision: req.Revision, TurnID: req.TurnID, SealID: req.OperationID, State: wp.Succeeded, ValidationExitCode: 0, ValidationSHA256: spec.ValidationDigest(), Artifact: artifact}
	if result.ValidateFor(spec, req) == nil && c.store.Create("seal.receipt", encodeControl(result)) == nil {
		c.sealed = &result
	}
	c.writeSeal(w)
}
func (c *controlServer) writeSeal(w http.ResponseWriter) {
	if c.stopRequest != nil {
		writeHTTPError(w, 409, "worker stopped")
		return
	}
	if c.sealed != nil {
		writeJSON(w, 200, *c.sealed)
		return
	}
	r := c.sealRequest
	writeJSON(w, 200, wp.SealedResult{Version: wp.Version, Binding: r.Binding, Revision: r.Revision, TurnID: r.TurnID, SealID: r.OperationID, State: wp.Unknown})
}
func (c *controlServer) bundle(w http.ResponseWriter, r *http.Request, digest string) {
	for name := range r.Header {
		if strings.EqualFold(name, "Range") {
			writeHTTPError(w, 416, "range not supported")
			return
		}
	}
	c.mu.Lock()
	if c.stopRequest != nil || c.sealed == nil || c.sealed.Artifact.SHA256 != digest || !wp.ValidDigest(digest) {
		c.mu.Unlock()
		writeHTTPError(w, 404, "bundle not found")
		return
	}
	artifact := c.sealed.Artifact
	c.active.Add(1)
	defer c.active.Done()
	c.mu.Unlock()
	f, e := c.store.Bundle(digest, artifact.Size)
	if e != nil {
		writeHTTPError(w, 503, "bundle unavailable")
		return
	}
	defer f.Close()
	responseControl := http.NewResponseController(w)
	if e := responseControl.SetWriteDeadline(time.Now().Add(30 * time.Second)); e != nil && !errors.Is(e, http.ErrNotSupported) {
		writeHTTPError(w, 503, "bundle unavailable")
		return
	}
	streamDone := make(chan struct{})
	watcherDone := make(chan struct{})
	defer func() {
		close(streamDone)
		<-watcherDone
		_ = responseControl.SetWriteDeadline(time.Time{})
	}()
	go func() {
		defer close(watcherDone)
		select {
		case <-c.workCtx.Done():
			_ = responseControl.SetWriteDeadline(time.Now())
		case <-streamDone:
		}
	}()

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(artifact.Size, 10))
	w.WriteHeader(200)
	_, _ = io.CopyN(w, f, artifact.Size)
}

func serveControl(ctx context.Context, address, codex string, environment []string) error {
	cfg, e := loadControlConfig(codex, environment)
	if e != nil {
		return errControl
	}
	control, e := newControlServer(ctx, cfg)
	if e != nil {
		return errControl
	}
	defer control.Close()
	listener, e := net.Listen("tcp", address)
	if e != nil {
		return errControl
	}
	server := &http.Server{Handler: control, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	select {
	case <-ctx.Done():
		stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(stop)
		_ = server.Close()
		return nil
	case <-done:
		return errControl
	}
}
