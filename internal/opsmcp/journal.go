package opsmcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// operation is a write-ahead record, never a license to retry. UNKNOWN includes
// the crash window between persisting intent and observing a definitive result.
type operation struct {
	Attempt     int
	Kind        string
	Card        string
	Key         string
	Params      json.RawMessage
	Unknown     bool
	VMID        int
	Profile     Profile
	RunID       string
	Start       *StartRunRequest
	Receipt     string
	Released    bool
	Wire        []wireSubmission
	Terminal    *RunRecord
	Custody     *CustodyReceipt
	Worker      *WorkerView
	Completed   *completionReceipt
	Creation    *workerCreation
	Destruction *workerDestruction
}

// wireSubmission records intent for each distinct HTTP mutation before transport.
type wireSubmission struct{ Method, Path string }
type wireJournalContext struct{}
type auditFenceContext struct{}
type auditTargetContext struct{}

// Only our concrete wrapper can indicate nested use of an already-held lock.
// A public context.Context implementation cannot forge it through Value.
type journalContext struct {
	context.Context
	server *Server
	lock   *os.File
}

func (s *Server) lockFor(ctx context.Context) (func(), error) {
	if held, ok := ctx.(journalContext); ok && held.server == s && held.lock != nil && held.lock == s.lockFile {
		return func() {}, nil
	}
	return s.lock()
}

func auditTarget(ctx context.Context, o *operation) {
	if set, ok := ctx.Value(auditTargetContext{}).(func(*operation)); ok {
		set(o)
	}
}

func (s *Server) settle(ctx context.Context, o *operation, v any) error {
	// A completed operation can only be answered, never settled again.
	if o.Completed != nil {
		return ErrOutcomeUncertain
	}
	if o.Kind == "create_worker" {
		worker, ok := v.(WorkerView)
		if !ok {
			return ErrOutcomeUncertain
		}
		o.Worker = &worker
	}
	o.Unknown = true
	s.operations[o.Key] = o
	if s.save() != nil {
		return ErrOutcomeUncertain
	}
	if audit, ok := ctx.Value(auditFenceContext{}).(func(any) error); ok {
		if audit(v) != nil {
			return ErrOutcomeUncertain
		}
	}
	result, err := json.Marshal(v)
	if err != nil || len(result) > 1<<19 || s.hasToken(string(result)) {
		return ErrOutcomeUncertain
	}
	o.Completed = &completionReceipt{RequestDigest: completionRequestDigest(o), Result: result}
	if _, err := completionReply(o, s.operations); err != nil {
		o.Completed = nil
		return err
	}
	o.Unknown = false
	if s.save() != nil {
		o.Unknown = true
		o.Completed = nil
		return ErrOutcomeUncertain
	}
	return nil
}

type journal struct {
	Version     int
	Generation  uint64
	Gate        string
	Transitions []admissionEvent
	Operations  map[string]*operation
}

func (s *Server) lock() (func(), error) {
	unlock, err := s.lockJournal()
	if err != nil {
		return nil, err
	}
	if err := s.checkAdmission(); err != nil {
		unlock()
		return nil, err
	}
	return unlock, nil
}

func (s *Server) lockJournal() (func(), error) {
	s.operationMu.Lock()
	if s.config.StatePath == "" {
		s.operationMu.Unlock()
		return nil, ErrInvalidArguments
	}
	f, err := openLocked(s.config.StatePath + ".lock")
	if err != nil {
		s.operationMu.Unlock()
		return nil, admissionRefused("lock_evidence")
	}
	s.lockFile = f
	s.writeFailed = false
	unlock := func() { s.lockFile = nil; _ = f.Close(); s.operationMu.Unlock() }
	if err = s.load(); err != nil {
		unlock()
		return nil, admissionError(err)
	}
	return unlock, nil
}
func (s *Server) load() error {
	// The caller holds the stable journal flock. A retained intent is an
	// incomplete write even when the published journal and witness still match.
	// Never infer its outcome, replay it, or remove any of the evidence.
	entries, err := os.ReadDir(filepath.Dir(s.config.StatePath))
	if err != nil {
		return admissionRefused("journal_evidence")
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".ops-intent-") {
			return admissionRefused("incomplete_transition")
		}
	}
	f, err := openJournal(s.config.StatePath)
	if errors.Is(err, os.ErrNotExist) {
		return admissionRefused("missing_journal")
	}
	if err != nil {
		return err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 4<<20+1))
	if err != nil || len(data) > 4<<20 {
		return ErrOutcomeUncertain
	}
	var j journal
	if err = decodeJournalJSON(data, &j); err != nil || j.Version != journalVersion || j.Operations == nil {
		return admissionRefused("journal_format")
	}
	if err = validateAdmission(j); err != nil {
		return err
	}
	s.journal = j
	if err = s.readWitness(data); err != nil {
		return err
	}
	for key, o := range j.Operations {
		if o == nil || key != o.Key || !identifier.MatchString(o.Card) || len(o.Params) == 0 || !json.Valid(o.Params) {
			return ErrOutcomeUncertain
		}

		step := operationStep(o.Kind)
		attempt, err := parseStepKey(o.Card, key, step)
		if step == "" || err != nil || attempt != o.Attempt {
			return ErrOutcomeUncertain
		}
		if o.Kind == "start_run" {
			var req StartRunRequest
			if o.Start == nil || json.Unmarshal(o.Params, &req) != nil || req.Budget.Validate() != nil || req != *o.Start || req.CardID != o.Card || req.IdempotencyKey != key || (o.RunID != "" && o.RunID != runIdentity(req)) {
				return ErrOutcomeUncertain
			}
		}
		if o.Terminal != nil && (o.Kind != "start_run" || o.Start == nil || o.RunID == "" || validateRun(*o.Terminal, o.RunID, o.Start) != nil || !terminal(o.Terminal.Status)) {
			return ErrOutcomeUncertain
		}
		if o.Custody != nil && (o.Terminal == nil || !validCustody(*o.Custody, *o.Start, *o.Terminal) || s.hasToken(o.Custody.Reference)) {
			return ErrOutcomeUncertain
		}
		if o.Kind == "start_run" && o.Released && !persistedSettlement(o) {
			return ErrOutcomeUncertain
		}
		if o.Worker != nil {
			var req CreateWorkerRequest
			w := o.Worker
			if o.Kind != "create_worker" || json.Unmarshal(o.Params, &req) != nil || req.CardID != o.Card || req.IdempotencyKey != key || req.Profile != o.Profile || w.Profile != o.Profile || w.CardID != o.Card || w.VMID != o.VMID || validateVMID(w.VMID) != nil || (w.Profile != ProfileStandard && w.Profile != ProfileLarge) {
				return ErrOutcomeUncertain
			}
			if w.Status != WorkerStatusRunning {
				return ErrOutcomeUncertain
			}
			if (w.Kind != "" || w.Node != "" || w.Host != "" || w.HostKey != "") && o.Creation == nil {
				return ErrOutcomeUncertain
			}
		}
		if o.Creation != nil {
			var req CreateWorkerRequest
			if o.Kind != "create_worker" || json.Unmarshal(o.Params, &req) != nil || o.Creation.Request != req ||
				req.CardID != o.Card || req.IdempotencyKey != o.Key || o.Creation.VMID != o.VMID ||
				o.Creation.Request.Profile != o.Profile || validateCreation(o.Creation) != nil {
				return ErrOutcomeUncertain
			}
			if o.Worker != nil && (!o.Creation.Boot.Observed || o.Worker.Host != o.Creation.Binding.Host ||
				o.Worker.HostKey != o.Creation.Binding.HostKey || o.Worker.Kind != o.Creation.Binding.Kind || o.Worker.Node != o.Creation.Binding.Node) {
				return ErrOutcomeUncertain
			}
		}
		if o.Destruction != nil && !validDestruction(o, j.Operations[o.Destruction.CreateKey]) {
			return ErrOutcomeUncertain
		}
		if o.Completed != nil {
			if o.Unknown {
				return ErrOutcomeUncertain
			}
			if _, err := completionReply(o, j.Operations); err != nil {
				return err
			}
		}
	}
	s.operations = j.Operations
	return nil
}
func (s *Server) save() (err error) {
	if s.writeFailed || s.lockFile == nil || sameLockPath(s.lockFile) != nil {
		return ErrOutcomeUncertain
	}
	defer func() {
		if err != nil {
			// A later error path must not overwrite a partially durable write.
			s.writeFailed = true
		}
	}()
	s.journal.Operations = s.operations
	if err = validateAdmission(s.journal); err != nil {
		return err
	}
	data, err := json.Marshal(s.journal)
	if err != nil || len(data) > 4<<20 {
		return ErrOutcomeUncertain
	}
	// Capacity refusal must precede intent creation: an abandoned intent would
	// itself close admission. Hold the same flock through witness publication.
	witness, line, err := s.prepareWitness(data)
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.config.StatePath)
	f, err := os.CreateTemp(dir, ".ops-intent-")
	if err != nil {
		return err
	}
	name := f.Name()
	// Retain a failed intent file as evidence. Successful rename consumes it.
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	// File fsync alone does not persist the newly created intent name. Make
	// the directory entry durable before the crash cut or witness append, so
	// restart cannot admit the previous journal/witness after losing the name.
	if err = s.syncJournalDir(); err != nil {
		return err
	}
	if s.journalFault != nil {
		if err = s.journalFault("intent_synced"); err != nil {
			return err
		}
	}
	if err = s.appendWitness(witness, line); err != nil {
		return err
	}
	if s.journalFault != nil {
		if err = s.journalFault("witness_synced"); err != nil {
			return err
		}
	}
	if err = os.Rename(name, s.config.StatePath); err != nil {
		return err
	}
	if s.journalFault != nil {
		if err = s.journalFault("journal_renamed"); err != nil {
			return err
		}
	}
	return s.syncJournalDir()
}

func (s *Server) syncJournalDir() error {
	if s.journalDirSync != nil {
		return s.journalDirSync(s.config.StatePath)
	}
	return syncJournalDir(s.config.StatePath)
}
func (s *Server) submit(o *operation) error {
	o.Unknown = true
	s.operations[o.Key] = o
	if err := s.save(); err != nil {
		return ErrOutcomeUncertain
	}
	return nil
}
func (s *Server) mutate(ctx context.Context, kind, card, key, step string, params any, call func(context.Context, *operation) (any, error)) (any, error) {
	if err := checkIdempotencyKey(card, key, step); err != nil {
		return nil, err
	}
	data, err := json.Marshal(params)
	if err != nil || s.hasToken(string(data)) {
		return nil, ErrInvalidArguments
	}
	unlock, err := s.lockFor(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if old, ok := s.operations[key]; ok {
		auditTarget(ctx, old)
		if old.Kind != kind || old.Card != card || string(old.Params) != string(data) {
			if req, ok := params.(StartRunRequest); ok && old.Start != nil && old.Start.Harness != req.Harness {
				return nil, errors.Join(ErrV1Unsupported, ErrIdempotencyConflict)
			}
			return nil, ErrIdempotencyConflict
		}
		if old.Unknown {
			return nil, ErrOutcomeUncertain
		}
		if v, ok := s.completedReply(old); ok {
			if old.Kind == "collect_run" && !s.verifiedSettlement(ctx, s.operations[stepKey(old.Card, old.Attempt, "start")]) {
				return nil, ErrOutcomeUncertain
			}
			return s.replyCompleted(ctx, v)
		}
		// A legacy completed record without evidence cannot be reconstructed
		// from today's inventory. Refuse without reopening its history.
		return nil, ErrOutcomeUncertain
	}
	// VM101 snapshot/rollback are fresh mutations too. Conservatively use the
	// same journal-wide UNKNOWN fence as create/start: neither a new card, key,
	// label nor a different VM101 mutation kind can establish a settled target.
	// Keep this after original-key readback and outside cancellation/custody
	// paths; only reconciliation of the original intent may clear UNKNOWN.
	if kind == "snapshot_vm101" || kind == "rollback_vm101" {
		for _, prior := range s.operations {
			if prior.Unknown {
				return nil, ErrOutcomeUncertain
			}
		}
	}
	attempt, _ := parseStepKey(card, key, step)
	if kind == "create_worker" || kind == "start_run" {
		if err := s.admitAttempt(ctx, kind, card, attempt); err != nil {
			return nil, err
		}
	}
	o := &operation{Attempt: attempt, Kind: kind, Card: card, Key: key, Params: data}
	auditTarget(ctx, o)
	wireCtx := context.WithValue(ctx, wireJournalContext{}, func(method, path string) error {
		if s.operations[key] != o || !o.Unknown {
			return ErrOutcomeUncertain
		}
		o.Wire = append(o.Wire, wireSubmission{method, path})
		return s.save()
	})
	v, err := call(wireCtx, o)
	if err != nil {
		if _, submitted := s.operations[key]; submitted {
			o.Unknown = true
			_ = s.save()
			return nil, ErrOutcomeUncertain
		}
		return nil, err
	}
	if err = s.settle(ctx, o, v); err != nil {
		return nil, err
	}
	s.setLastReply(v)
	return v, nil
}

// validatePinnedRun is called while the journal lock is held. A terminal
// status for a changed host/harness/card cannot release the original slot.
func (s *Server) validatePinnedRun(r RunRecord) error {
	for _, o := range s.operations {
		if o.Kind == "start_run" && o.Start != nil && (o.RunID == r.RunID || runIdentity(*o.Start) == r.RunID) {
			return validateRun(r, r.RunID, o.Start)
		}
	}
	return ErrOutcomeUncertain
}
func (s *Server) releaseRun(ctx context.Context, id string) {
	for _, o := range s.operations {
		if o.Kind == "start_run" && o.RunID == id && s.verifiedSettlement(ctx, o) {
			o.Released = true
		}
	}
}
func (s *Server) observe(ctx context.Context, o *operation) (any, error) {
	switch o.Kind {
	case "create_worker":
		if o.Released {
			return nil, ErrOutcomeUncertain
		}
		if o.Creation != nil {
			return s.advanceCreation(ctx, o)
		}
		if _, staged := s.proxmox.(workerLifecycle); staged {
			// Old records without per-step receipts cannot be upgraded from
			// present-day inventory.
			return nil, ErrOutcomeUncertain
		}
		var req CreateWorkerRequest
		if json.Unmarshal(o.Params, &req) != nil {
			return nil, ErrOutcomeUncertain
		}
		// Reconciliation searches by card when no response identity was returned.
		g, found, err := s.proxmox.FindByCard(ctx, o.Card)
		if err != nil || !found {
			return nil, ErrOutcomeUncertain
		}
		if err = validateGuest(g, 0, o.Card, req.Profile); err != nil {
			return nil, ErrOutcomeUncertain
		}
		if g.IdempotencyKey != o.Key || (o.VMID != 0 && g.VMID != o.VMID) || g.Status != WorkerStatusRunning {
			return nil, ErrOutcomeUncertain
		}
		o.VMID = g.VMID
		return workerView(g), nil
	case "destroy_worker":
		observer, ok := s.proxmox.(destroyObserver)
		start := s.operations[stepKey(o.Card, o.Attempt, "start")]
		if !ok || o.Receipt == "" || !s.verifiedSettlement(ctx, start) {
			return nil, ErrOutcomeUncertain
		}
		if bound, ok := s.proxmox.(destructionObserver); ok {
			if !validDestruction(o, s.operations[stepKey(o.Card, o.Attempt, "create")]) {
				return nil, ErrOutcomeUncertain
			}
			ctx, cancel := s.destructionContext(ctx, o)
			defer cancel()
			if done, err := bound.observeDestruction(ctx, o.Destruction, o.Receipt); err != nil || !done {
				return nil, ErrOutcomeUncertain
			}
		} else {
			done, err := observer.ObserveDestroy(ctx, o.VMID, o.Receipt)
			if err != nil || !done {
				return nil, ErrOutcomeUncertain
			}
			_, err = s.proxmox.GetGuest(ctx, o.VMID)
			if !errors.Is(err, ErrNotFound) {
				return nil, ErrOutcomeUncertain
			}
		}
		for _, prior := range s.operations {
			if prior.Kind == "create_worker" && prior.VMID == o.VMID && prior.Card == o.Card && prior.Attempt == o.Attempt {
				prior.Released = true
			}
		}
		return map[string]any{"vmid": o.VMID, "destroyed": true}, nil
	case "snapshot_vm101", "rollback_vm101":
		if o.Receipt == "" {
			return nil, ErrOutcomeUncertain
		}
		done, err := s.proxmox.ObserveVM101(ctx, o.Receipt, o.Kind)
		if err != nil || !done {
			return nil, ErrOutcomeUncertain
		}
		return map[string]any{"settled": true, "vmid": 101}, nil
	case "start_run":
		if o.Start == nil {
			return nil, ErrOutcomeUncertain
		}
		var r RunRecord
		var err error
		if o.RunID == "" {
			r, err = s.observations().FindRun(ctx, *o.Start)
		} else {
			r, err = s.observations().GetRun(ctx, o.RunID)
		}
		if err != nil || validateRun(r, o.RunID, o.Start) != nil {
			return nil, ErrOutcomeUncertain
		}
		o.RunID = r.RunID
		if terminal(r.Status) {
			if err := s.recordTerminal(ctx, o, r); err != nil {
				return nil, err
			}
		}
		return r, nil
	case "cancel_run", "collect_run":
		var r RunRecord
		var err error
		startOp := s.operations[stepKey(o.Card, o.Attempt, "start")]
		if o.Kind == "collect_run" && startOp != nil && startOp.Terminal != nil {
			r = *startOp.Terminal
		} else {
			r, err = s.observations().GetRun(ctx, o.RunID)
		}
		if err != nil || validateRun(r, o.RunID, nil) != nil || r.CardID != o.Card || s.validateRunStep(r, o.Card, o.Key, operationStep(o.Kind)) != nil || !terminal(r.Status) {
			return nil, ErrOutcomeUncertain
		}
		if o.Kind == "cancel_run" && r.Status != RunStatusCanceled {
			return nil, ErrOutcomeUncertain
		}
		if o.Kind == "cancel_run" {
			if err := s.observeCancellation(ctx, o); err != nil {
				return nil, err
			}
		}
		s.releaseRun(ctx, r.RunID)
		start := s.operations[stepKey(o.Card, o.Attempt, "start")]
		if !start.Unknown {
			if err := s.recordTerminal(ctx, start, r); err != nil {
				return nil, err
			}
		}
		if o.Kind == "collect_run" {
			return s.observeCollection(ctx, o, r)
		}
		return map[string]any{"run_id": r.RunID, "canceled": true}, nil
	}
	return nil, ErrOutcomeUncertain
}

func (s *Server) reconcile(ctx context.Context, card, key string) (any, error) {
	if !identifier.MatchString(card) {
		return nil, ErrInvalidArguments
	}
	unlock, err := s.lockFor(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	o, ok := s.operations[key]
	if !ok || o.Card != card {
		return nil, ErrNotFound
	}
	auditTarget(ctx, o)
	if v, ok := s.completedReply(o); ok {
		if o.Kind == "collect_run" && !s.verifiedSettlement(ctx, s.operations[stepKey(o.Card, o.Attempt, "start")]) {
			return nil, ErrOutcomeUncertain
		}
		return s.replyCompleted(ctx, v)
	}
	if !o.Unknown {
		return nil, ErrOutcomeUncertain
	}
	v, err := s.observe(ctx, o)
	if err != nil {
		return nil, ErrOutcomeUncertain
	}
	if err = s.settle(ctx, o, v); err != nil {
		return nil, err
	}
	return v, nil
}

// These are immutable historical results, not current inventory/status. A
// completed receipt never reopens UNKNOWN on an unrelated observation or audit
// failure. UNKNOWN records still require authoritative platform reconciliation.
func (s *Server) completedReply(o *operation) (any, bool) {
	if o.Unknown {
		return nil, false
	}
	if o.Completed != nil {
		v, err := completionReply(o, s.operations)
		return v, err == nil
	}
	// Retain the prior v2 evidence paths without inventing receipts for old
	// operations whose original responses were never saved.
	if o.Kind == "create_worker" && o.Worker != nil {
		return *o.Worker, true
	}
	if persistedSettlement(o) {
		return *o.Terminal, true
	}
	return nil, false
}

func (s *Server) replyCompleted(ctx context.Context, v any) (any, error) {
	if audit, ok := ctx.Value(auditFenceContext{}).(func(any) error); ok {
		if audit(v) != nil {
			return nil, ErrOutcomeUncertain
		}
	}
	s.setLastReply(v)
	return v, nil
}
