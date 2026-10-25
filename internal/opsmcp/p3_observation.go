package opsmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"regexp"
	"time"

	"github.com/WilliamLi0623/codex-homelab/internal/resultcustody"
	"github.com/WilliamLi0623/codex-homelab/internal/runcontract"
)

// Versioned native observations attest the request hash, not independent result
// custody. Never use them to settle an operation or release a worker.
const p3MaxReply = 512 << 10

type P3RunObservation struct {
	ProtocolVersion  int    `json:"protocol_version"`
	RequestHash      string `json:"request_hash"`
	Attempt          int64  `json:"attempt"`
	RunID            string `json:"run_id"`
	State            string `json:"state"`
	Created          string `json:"created"`
	Harness          string `json:"harness"`
	Base             string `json:"base"`
	ResultCommit     string `json:"result_commit,omitempty"`
	ExitCode         *int   `json:"exit_code,omitempty"`
	Quiescent        bool   `json:"quiescent"`
	LiveProcesses    int    `json:"live_processes"`
	CancelRequested  bool   `json:"cancel_requested"`
	CancelReceipt    string `json:"cancel_receipt,omitempty"`
	Bytes            uint64 `json:"bytes"`
	Lines            uint64 `json:"lines"`
	Truncated        bool   `json:"truncated"`
	OutcomeUncertain bool   `json:"outcome_uncertain"`
}

// P3EventObservation preserves the runner's sequence; it is not an attempt ID.
// No harness output, free-form diagnostic or locally invented identity is added.
type P3EventObservation struct {
	Quiescent        bool   `json:"quiescent"`
	LiveProcesses    int    `json:"live_processes"`
	ProtocolVersion  int    `json:"protocol_version"`
	RequestHash      string `json:"request_hash"`
	Attempt          int64  `json:"attempt"`
	Sequence         uint64 `json:"sequence"`
	Time             string `json:"time"`
	Kind             string `json:"kind"`
	RunID            string `json:"run_id"`
	State            string `json:"state"`
	ExitCode         *int   `json:"exit_code,omitempty"`
	Bytes            uint64 `json:"bytes"`
	Lines            uint64 `json:"lines"`
	Truncated        bool   `json:"truncated"`
	OutcomeUncertain bool   `json:"outcome_uncertain"`
}

var p3Digest = regexp.MustCompile(`^[0-9a-f]{64}$`)

var p3Commit = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// Exact keys, a single object, no duplicates/nulls/unknown fields. In particular,
// Version on the private disk record is a write counter, not a wire version.
// Only the explicitly supported protocol version is accepted.
func decodeP3Object(b []byte, required, optional map[string]any) error {
	return decodeP3ObjectLimit(b, required, optional, 4096)
}

func decodeP3ObjectLimit(b []byte, required, optional map[string]any, limit int) error {
	if len(b) > limit {
		return ErrOutcomeUncertain
	}
	d := json.NewDecoder(bytes.NewReader(b))
	token, err := d.Token()
	if err != nil || token != json.Delim('{') {
		return ErrOutcomeUncertain
	}
	seen := map[string]bool{}
	for d.More() {
		token, err = d.Token()
		key, ok := token.(string)
		if err != nil || !ok || seen[key] {
			return ErrOutcomeUncertain
		}
		seen[key] = true
		dest, ok := required[key]
		if !ok {
			dest, ok = optional[key]
		}
		var raw json.RawMessage
		if !ok || d.Decode(&raw) != nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || json.Unmarshal(raw, dest) != nil {
			return ErrOutcomeUncertain
		}
	}
	if token, err = d.Token(); err != nil || token != json.Delim('}') || d.Decode(new(any)) != io.EOF {
		return ErrOutcomeUncertain
	}
	for key := range required {
		if !seen[key] {
			return ErrOutcomeUncertain
		}
	}
	return nil
}

func p3Time(value string) bool {
	t, err := time.Parse(time.RFC3339Nano, value)
	return err == nil && t.UTC().Format(time.RFC3339Nano) == value
}

func p3State(value string) bool {
	switch value {
	case "starting", "running", "finished", "failed", "cancelled", "outcome_uncertain":
		return true
	}
	return false
}

func p3Exit(code *int) bool { return code == nil || (*code >= -1 && *code <= 255) }

func decodeP3Run(b []byte, r StartRunRequest) (P3RunObservation, error) {
	var p P3RunObservation
	// An absent commit is allowed, but every present value must be a hash.
	var resultCommit *string
	required := map[string]any{
		"protocol_version": &p.ProtocolVersion, "request_hash": &p.RequestHash, "attempt": &p.Attempt,
		"run_id": &p.RunID, "state": &p.State, "created": &p.Created,
		"harness": &p.Harness, "base": &p.Base, "quiescent": &p.Quiescent,
		"live_processes": &p.LiveProcesses, "cancel_requested": &p.CancelRequested,
		"bytes": &p.Bytes, "lines": &p.Lines, "truncated": &p.Truncated,
		"outcome_uncertain": &p.OutcomeUncertain,
	}
	optional := map[string]any{"exit_code": &p.ExitCode, "result_commit": &resultCommit, "cancel_receipt": &p.CancelReceipt}
	request := nativeRequest(r)
	if request.Validate() != nil || decodeP3Object(b, required, optional) != nil || p.ProtocolVersion != runcontract.Version || p.RequestHash != request.Hash() || p.Attempt != request.Attempt || p.RunID != runIdentity(r) ||
		p.Harness != string(r.Harness) || !validHarness(Harness(p.Harness), []string{"codex", "claude-code", "opencode"}) ||
		!p3State(p.State) || !p3Time(p.Created) || !p3Commit.MatchString(p.Base) ||
		(p.Base != r.BaseRef) ||
		(resultCommit != nil && !p3Commit.MatchString(*resultCommit)) ||
		!p3Exit(p.ExitCode) || p.LiveProcesses < 0 || p.Lines > p.Bytes || p.Bytes > math.MaxInt64 ||
		(p.State == "outcome_uncertain" && !p.OutcomeUncertain) {
		return P3RunObservation{}, ErrOutcomeUncertain
	}
	if (p.CancelRequested && p.CancelReceipt != request.CancellationReceipt()) ||
		(!p.CancelRequested && p.CancelReceipt != "") || (p.State == "cancelled" && !p.CancelRequested) {
		return P3RunObservation{}, ErrOutcomeUncertain
	}
	if resultCommit != nil {
		p.ResultCommit = *resultCommit
	}
	// Quiescence is required even for a terminal observation. A stale live count
	// in a cancel reply cannot prove it; read status/reconcile, never retry cancel.
	if (p.State == "finished" || p.State == "failed" || p.State == "cancelled") &&
		(!p.Quiescent || p.LiveProcesses != 0 || p.OutcomeUncertain) {
		return P3RunObservation{}, ErrOutcomeUncertain
	}
	if p.State == "finished" && (p.ExitCode == nil || p.ResultCommit == "") {
		return P3RunObservation{}, ErrOutcomeUncertain
	}
	return p, nil
}

func decodeP3Events(b []byte, id string) ([]P3EventObservation, error) {
	events := []P3EventObservation{}
	if len(b) == 0 {
		return nil, ErrOutcomeUncertain // No version or identity evidence.
	}
	if len(b) > p3MaxReply || b[len(b)-1] != '\n' {
		return nil, ErrOutcomeUncertain
	}
	for _, line := range bytes.Split(b[:len(b)-1], []byte{'\n'}) {
		var e P3EventObservation
		required := map[string]any{
			"protocol_version": &e.ProtocolVersion, "request_hash": &e.RequestHash, "attempt": &e.Attempt, "quiescent": &e.Quiescent, "live_processes": &e.LiveProcesses,
			"sequence": &e.Sequence, "time": &e.Time, "kind": &e.Kind,
			"run_id": &e.RunID, "state": &e.State, "bytes": &e.Bytes, "lines": &e.Lines,
			"truncated": &e.Truncated, "outcome_uncertain": &e.OutcomeUncertain,
		}
		if decodeP3Object(line, required, map[string]any{"exit_code": &e.ExitCode}) != nil ||
			e.ProtocolVersion != runcontract.Version || !p3Digest.MatchString(e.RequestHash) || e.Attempt < 1 || e.Attempt > 2147483647 || e.LiveProcesses < 0 || e.Bytes > math.MaxInt64 || e.RunID != id || e.Sequence != uint64(len(events)+1) || !p3Time(e.Time) ||
			!p3State(e.State) || !p3Exit(e.ExitCode) || e.Lines > e.Bytes ||
			(e.State == "outcome_uncertain" && !e.OutcomeUncertain) {
			return nil, ErrOutcomeUncertain
		}
		if (e.State == "finished" || e.State == "failed" || e.State == "cancelled") && (!e.Quiescent || e.LiveProcesses != 0 || e.OutcomeUncertain) {
			return nil, ErrOutcomeUncertain
		}
		if e.State == "finished" && e.ExitCode == nil {
			return nil, ErrOutcomeUncertain
		}
		switch e.Kind {
		case "started", "harness_output", "exit", "error":
		default:
			return nil, ErrOutcomeUncertain
		}
		if len(events) > 0 && (e.Bytes < events[len(events)-1].Bytes || e.Lines < events[len(events)-1].Lines || (events[len(events)-1].Truncated && !e.Truncated) || e.RequestHash != events[len(events)-1].RequestHash || e.Attempt != events[len(events)-1].Attempt) {
			return nil, ErrOutcomeUncertain
		}
		events = append(events, e)
	}
	return events, nil
}

// ObserveRun reads native P3 telemetry for an already pinned request. It never
// supplies the custody evidence required by SSHExecutor.GetRun and the journal.
func (s *ForcedSSH) ObserveRun(ctx context.Context, id string) (P3RunObservation, error) {
	r, err := s.requestFor(id)
	if err != nil {
		return P3RunObservation{}, err
	}
	b, err := s.command(ctx, r, "status")
	if err != nil {
		return P3RunObservation{}, err
	}
	return decodeP3Run(b, r)
}

// ObserveEvents verifies every event against the full pinned request. No journal
// is changed and sequence/counter provenance is preserved.
func (s *ForcedSSH) ObserveEvents(ctx context.Context, id string) ([]P3EventObservation, error) {
	r, err := s.requestFor(id)
	if err != nil {
		return nil, err
	}
	b, err := s.command(ctx, r, "tail")
	if err != nil {
		return nil, err
	}
	events, err := decodeP3Events(b, id)
	request := nativeRequest(r)
	if err != nil {
		return nil, err
	}
	for _, e := range events {
		if e.RequestHash != request.Hash() || e.Attempt != request.Attempt {
			return nil, ErrOutcomeUncertain
		}
	}
	return events, nil
}

func projectP3Event(e P3EventObservation) StatusEvent {
	p := StatusEvent{ProtocolVersion: e.ProtocolVersion, RequestHash: e.RequestHash, Sequence: e.Sequence, NativeKind: e.Kind, NativeState: e.State, Quiescent: e.Quiescent, LiveProcesses: e.LiveProcesses, Type: StatusEventStatus, RunID: e.RunID, Attempt: e.Attempt, State: RunStatusUnknown, ExitStatus: e.ExitCode, ByteCount: int64(e.Bytes), LineCount: int64(e.Lines), Timestamp: e.Time, OutcomeUncertain: e.OutcomeUncertain, Truncated: e.Truncated}
	switch e.Kind {
	case "harness_output":
		p.Type = StatusEventProgress
	case "exit":
		p.Type = StatusEventExit
	}
	if e.OutcomeUncertain {
		return p
	}
	switch e.State {
	case "running":
		p.State = RunStatusRunning
	case "finished":
		p.State = RunStatusDone
		if e.ExitCode != nil && *e.ExitCode != 0 {
			p.State = RunStatusFailed
		}
	case "failed":
		p.State = RunStatusFailed
	case "cancelled":
		p.State = RunStatusCanceled
	}
	return p
}

// This projection is private to the dormant native path. decodePlatformRun
// remains the exported transport's custody fence, even for valid terminal data.
func decodeNativeRun(b []byte, r StartRunRequest) (RunRecord, error) {
	p, err := decodeP3Run(b, r)
	if err != nil {
		return unknownNativeRun(r), ErrOutcomeUncertain
	}
	rec := unknownNativeRun(r)
	if p.OutcomeUncertain {
		return rec, nil
	}
	rec.Status = projectP3Event(P3EventObservation{State: p.State, ExitCode: p.ExitCode}).State
	rec.ResultCommit = p.ResultCommit
	return rec, nil
}

// Decode every nested object independently with exact keys, including events
// that are not returned to the caller. No arbitrary peer text is retained.
func decodeNativeCollection(b []byte, r StartRunRequest, rec RunRecord) (CustodyReceipt, error) {
	var run, bundle json.RawMessage
	var events []json.RawMessage
	if decodeP3ObjectLimit(b, map[string]any{"run": &run, "events": &events, "bundle": &bundle}, nil, p3MaxReply) != nil {
		return CustodyReceipt{}, ErrOutcomeUncertain
	}
	p, err := decodeP3Run(run, r)
	got, e := decodeNativeRun(run, r)
	if err != nil || e != nil || got != rec || p.State != "finished" || p.OutcomeUncertain {
		return CustodyReceipt{}, ErrOutcomeUncertain
	}
	var path, digest string
	var size int64
	if decodeP3Object(bundle, map[string]any{"path": &path, "sha256": &digest, "size": &size}, nil) != nil ||
		path != rec.RunID+"/result.bundle" || !p3Digest.MatchString(digest) || size <= 0 || size > resultcustody.MaxBundleSize {
		return CustodyReceipt{}, ErrOutcomeUncertain
	}
	var lines bytes.Buffer
	for _, event := range events {
		lines.Write(event)
		lines.WriteByte('\n')
	}
	observed, err := decodeP3Events(lines.Bytes(), rec.RunID)
	if err != nil {
		return CustodyReceipt{}, ErrOutcomeUncertain
	}
	for _, event := range observed {
		if event.RequestHash != p.RequestHash || event.Attempt != p.Attempt || event.Bytes > p.Bytes || event.Lines > p.Lines {
			return CustodyReceipt{}, ErrOutcomeUncertain
		}
	}
	receipt := resultcustody.Seal(CustodyReceipt{Key: stepKey(r.CardID, int(p.Attempt), "collect"), RequestHash: p.RequestHash, CardID: r.CardID, Attempt: p.Attempt, RunID: rec.RunID, Status: string(rec.Status), Base: r.BaseRef, Result: p.ResultCommit, SHA256: digest, Size: size})
	if !validCustody(receipt, r, rec) {
		return CustodyReceipt{}, ErrOutcomeUncertain
	}
	return receipt, nil
}
