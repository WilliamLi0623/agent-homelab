package opsmcp

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
)

// AdmissionError is a bounded refusal before backend access. It also retains the
// existing exit-78/no-replay contract; callers must not try a fresh key or card.
type AdmissionError struct{ Reason string }

func (e *AdmissionError) Error() string {
	switch e.Reason {
	case "active", "maintenance", "recovery", "captured", "client_generation", "audit_sink",
		"initialization_requires_empty_directory", "lock_evidence", "journal_evidence",
		"missing_journal", "journal_format", "unknown_operation", "transition_contract",
		"incomplete_transition", "witness_capacity",
		"generation_evidence", "transition_evidence", "snapshot_evidence", "journal_witness_disagreement":
		return "admission_refused: " + e.Reason
	default:
		return "admission_refused: journal_evidence"
	}
}
func (e *AdmissionError) Unwrap() error { return ErrOutcomeUncertain }

func admissionRefused(reason string) error { return &AdmissionError{Reason: reason} }

const (
	AdmissionActive      = "active"
	AdmissionMaintenance = "maintenance"
	AdmissionRecovery    = "recovery"
	AdmissionCaptured    = "captured"
)

// AdmissionTransition is an operator request, not an MCP tool or owner approval.
// A caller must independently verify the owner receipt and full recovery boundary.
// Capture records a freeze boundary; it neither copies files nor stops workers.
type AdmissionTransition struct {
	ID                 string
	Action             string // maintenance, recovery, capture, resume
	ExpectedGeneration uint64
	SnapshotID         string
	ManifestSHA256     string
	Authorization      string
	JournalVersion     int
}

type admissionEvent struct {
	Request    AdmissionTransition
	Generation uint64
	Gate       string
}

type AdmissionState struct {
	Generation uint64
	Gate       string
}

// The journal is the generation authority. This append-only evidence witnesses
// its exact bytes, not a second counter that can advance or repair the journal.
// Device/inode bind the evidence to the stable flock inode, even after restart.
type journalWitness struct {
	Sequence   uint64
	Generation uint64
	SHA256     string
	Device     uint64
	Inode      uint64
}

const maxWitnessBytes = 16 << 20

func digestJournal(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func decodeJournalJSON(data []byte, dst any) error {
	// Require exact field names and no duplicate object members, including
	// nested operation receipts. encoding/json alone accepts both ambiguities.
	if err := uniqueJSON(bytes.NewReader(data)); err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(dst); err != nil {
		return err
	}
	// A canonical round trip additionally refuses case-insensitive field aliases.
	canonical, err := json.Marshal(dst)
	if err != nil {
		return err
	}
	var got, want any
	a, b := json.NewDecoder(bytes.NewReader(data)), json.NewDecoder(bytes.NewReader(canonical))
	a.UseNumber()
	b.UseNumber()
	if a.Decode(&got) != nil || b.Decode(&want) != nil {
		return ErrOutcomeUncertain
	}
	return exactJSONFields(got, want)
}

func exactJSONFields(got, want any) error {
	switch g := got.(type) {
	case map[string]any:
		w, ok := want.(map[string]any)
		if !ok {
			return ErrOutcomeUncertain
		}
		for key, v := range g {
			canonical, ok := w[key]
			if !ok || exactJSONFields(v, canonical) != nil {
				return ErrOutcomeUncertain
			}
		}
	case []any:
		w, ok := want.([]any)
		if !ok || len(g) != len(w) {
			return ErrOutcomeUncertain
		}
		for i := range g {
			if err := exactJSONFields(g[i], w[i]); err != nil {
				return err
			}
		}
	}
	return nil
}

func uniqueJSON(r io.Reader) error {
	d := json.NewDecoder(r)
	var value func() error
	value = func() error {
		t, err := d.Token()
		if err != nil {
			return err
		}
		switch t {
		case json.Delim('{'):
			seen := map[string]bool{}
			for d.More() {
				k, err := d.Token()
				key, ok := k.(string)
				if err != nil || !ok || seen[key] {
					return ErrOutcomeUncertain
				}
				seen[key] = true
				if err := value(); err != nil {
					return err
				}
			}
			_, err = d.Token()
		case json.Delim('['):
			for d.More() {
				if err := value(); err != nil {
					return err
				}
			}
			_, err = d.Token()
		}
		return err
	}
	if err := value(); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return ErrOutcomeUncertain
	}
	return nil
}

// InitializeJournal is an explicit fresh-install primitive, never called by
// NewServer, LoadConfig or stdio startup. Use a new private directory: any
// existing member (including an orphan pin/intent/audit/lock) refuses bootstrap.
// Partial initialization is retained and refuses further initialization.
func InitializeJournal(path string) error {
	if !literalTrustPath(path) {
		return ErrInvalidArguments
	}
	dir, pinnedPath, err := openInitializationDirectory(path)
	if err != nil {
		return admissionRefused("initialization_requires_empty_directory")
	}
	defer dir.Close()
	// All bootstrap IO uses the pinned directory descriptor, including the
	// stable lock and save's witness/rename/fsync, never a re-resolved ancestor.
	path = pinnedPath
	entries, err := dir.ReadDir(-1)
	if err != nil || len(entries) != 0 {
		return admissionRefused("initialization_requires_empty_directory")
	}
	f, err := createLocked(path + ".lock")
	if err != nil {
		return admissionRefused("lock_evidence")
	}
	defer f.Close()
	if err := syncJournalDir(path); err != nil {
		return err
	}
	// O_EXCL reserves the name; failed installation remains visibly incomplete.
	j, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return admissionRefused("journal_evidence")
	}
	if err = j.Close(); err != nil {
		return err
	}
	s := NewServer(nil, nil, Config{StatePath: path}, NullAudit())
	s.lockFile = f
	s.journal = journal{Version: journalVersion, Generation: 1, Gate: AdmissionActive,
		Operations: s.operations, Transitions: []admissionEvent{}}
	return s.save()
}

// CheckAdmission is also used before stdio opens its audit sink or reads stdin.
func (s *Server) CheckAdmission() error {
	unlock, err := s.lock()
	if err == nil {
		unlock()
	}
	return err
}

// OpenAuditSink includes creation of the stdio audit file in the admission
// boundary, so a racing maintenance transition cannot capture ahead of it.
func (s *Server) OpenAuditSink() (*os.File, error) {
	unlock, err := s.lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	f, err := os.OpenFile(s.config.AuditPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return nil, admissionRefused("audit_sink")
	}
	s.audit = NewAuditLogger(f)
	return f, nil
}

func (s *Server) checkAdmission() error {
	if s.journal.Gate != AdmissionActive {
		return admissionRefused(s.journal.Gate)
	}
	if s.config.ClientGeneration == 0 || s.config.ClientGeneration != s.journal.Generation {
		return admissionRefused("client_generation")
	}
	return nil
}

// TransitionAdmission serializes with all calls, drains in-flight ops calls by
// acquiring their flock, and persists a closed gate before returning. It cannot
// quiesce independent worker processes or authenticate operator authorization.
// It is deliberately absent from ToolTable and the stdio protocol.
func TransitionAdmission(path string, req AdmissionTransition) (AdmissionState, error) {
	s := NewServer(nil, nil, Config{StatePath: path}, NullAudit())
	unlock, err := s.lockJournal()
	if err != nil {
		return AdmissionState{}, err
	}
	defer unlock()
	for _, event := range s.journal.Transitions {
		if event.Request.ID == req.ID {
			if event.Request != req {
				return AdmissionState{}, ErrIdempotencyConflict
			}
			// Historical acknowledgment only; never reapply an earlier action.
			return AdmissionState{event.Generation, event.Gate}, nil
		}
	}
	gate, err := nextAdmissionGate(s.journal.Gate, req)
	if err != nil {
		return AdmissionState{}, err
	}
	if req.ExpectedGeneration != s.journal.Generation || s.journal.Generation == ^uint64(0) {
		return AdmissionState{}, admissionRefused("client_generation")
	}
	if req.Action == "resume" {
		for _, op := range s.operations {
			if op.Unknown {
				return AdmissionState{}, admissionRefused("unknown_operation")
			}
		}
	}
	s.journal.Generation++
	s.journal.Gate = gate
	s.journal.Transitions = append(s.journal.Transitions, admissionEvent{req, s.journal.Generation, gate})
	if err := s.save(); err != nil {
		return AdmissionState{}, err
	}
	return AdmissionState{s.journal.Generation, gate}, nil
}

func nextAdmissionGate(gate string, req AdmissionTransition) (string, error) {
	if !identifier.MatchString(req.ID) || !identifier.MatchString(req.Authorization) ||
		req.ExpectedGeneration == 0 || req.JournalVersion != journalVersion {
		return "", admissionRefused("transition_contract")
	}
	switch req.Action {
	case AdmissionMaintenance, AdmissionRecovery:
		if gate == AdmissionActive && req.SnapshotID == "" && req.ManifestSHA256 == "" {
			return req.Action, nil
		}
	case "capture":
		if (gate == AdmissionMaintenance || gate == AdmissionRecovery) &&
			identifier.MatchString(req.SnapshotID) && req.ManifestSHA256 == "" {
			return AdmissionCaptured, nil
		}
	case "resume":
		decoded, err := hex.DecodeString(req.ManifestSHA256)
		if gate == AdmissionCaptured && identifier.MatchString(req.SnapshotID) && err == nil &&
			len(decoded) == sha256.Size && hex.EncodeToString(decoded) == req.ManifestSHA256 {
			return AdmissionActive, nil
		}
	}
	return "", admissionRefused("transition_contract")
}

func validateAdmission(j journal) error {
	if j.Generation == 0 || j.Transitions == nil {
		return admissionRefused("generation_evidence")
	}
	generation, gate := uint64(1), AdmissionActive
	seen := map[string]bool{}
	snapshot := ""
	for _, event := range j.Transitions {
		r := event.Request
		next, err := nextAdmissionGate(gate, r)
		if err != nil || seen[r.ID] || r.ExpectedGeneration != generation ||
			generation == ^uint64(0) || event.Generation != generation+1 || event.Gate != next {
			return admissionRefused("transition_evidence")
		}
		if r.Action == "capture" {
			snapshot = r.SnapshotID
		}
		if r.Action == "resume" && r.SnapshotID != snapshot {
			return admissionRefused("snapshot_evidence")
		}
		seen[r.ID] = true
		generation, gate = event.Generation, next
	}
	if generation != j.Generation || gate != j.Gate {
		return admissionRefused("generation_evidence")
	}
	return nil
}

func (s *Server) readWitness(data []byte) error {
	if sameLockPath(s.lockFile) != nil {
		return admissionRefused("lock_evidence")
	}
	device, inode, err := lockIdentity(s.lockFile)
	if err != nil {
		return admissionRefused("lock_evidence")
	}
	if _, err = s.lockFile.Seek(0, io.SeekStart); err != nil {
		return admissionRefused("lock_evidence")
	}
	raw, err := io.ReadAll(io.LimitReader(s.lockFile, maxWitnessBytes+1))
	if err != nil || len(raw) == 0 || len(raw) > maxWitnessBytes || raw[len(raw)-1] != '\n' {
		return admissionRefused("lock_evidence")
	}
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	var prev journalWitness
	for scanner.Scan() {
		var w journalWitness
		if decodeJournalJSON(scanner.Bytes(), &w) != nil || w.Sequence != prev.Sequence+1 ||
			w.Generation == 0 || w.Generation < prev.Generation ||
			w.Device != device || w.Inode != inode || len(w.SHA256) != 64 {
			return admissionRefused("lock_evidence")
		}
		prev = w
	}
	if scanner.Err() != nil || prev.Generation != s.journal.Generation || prev.SHA256 != digestJournal(data) {
		return admissionRefused("journal_witness_disagreement")
	}
	s.witness = prev
	return nil
}

func syncJournalDir(path string) error {
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// prepareWitness checks the exact prospective size before any write. The
// caller holds the flock until appendWitness completes; no retention or inode
// replacement is supported when the append-only witness reaches its limit.
func (s *Server) prepareWitness(data []byte) (journalWitness, []byte, error) {
	device, inode, err := lockIdentity(s.lockFile)
	if err != nil || s.witness.Sequence == ^uint64(0) {
		return journalWitness{}, nil, admissionRefused("lock_evidence")
	}
	w := journalWitness{s.witness.Sequence + 1, s.journal.Generation, digestJournal(data), device, inode}
	line, err := json.Marshal(w)
	if err != nil {
		return journalWitness{}, nil, err
	}
	line = append(line, '\n')
	info, err := s.lockFile.Stat()
	if err != nil || info.Size() < 0 || info.Size() > maxWitnessBytes {
		return journalWitness{}, nil, admissionRefused("lock_evidence")
	}
	if int64(len(line)) > maxWitnessBytes-info.Size() {
		return journalWitness{}, nil, admissionRefused("witness_capacity")
	}
	return w, line, nil
}

func (s *Server) appendWitness(w journalWitness, line []byte) error {
	if _, err := s.lockFile.Seek(0, io.SeekEnd); err != nil {
		return err
	}
	if _, err := s.lockFile.Write(line); err != nil {
		return err
	}
	if err := s.lockFile.Sync(); err != nil {
		return err
	}
	s.witness = w
	return nil
}

func admissionError(err error) error {
	var e *AdmissionError
	if errors.As(err, &e) {
		return e
	}
	return admissionRefused("journal_evidence")
}
