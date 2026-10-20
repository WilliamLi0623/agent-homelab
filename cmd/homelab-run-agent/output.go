package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"
)

var (
	runIDPattern    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)
	commitPattern   = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
	branchPattern   = regexp.MustCompile(`^refs/heads/[a-zA-Z0-9][a-zA-Z0-9_./-]{0,255}$`)
	artifactPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}/result\.bundle$`)
	hashPattern     = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Public records are a separate schema from durable process/lease state. No
// field can hold harness text. Counts are cumulative raw bytes and logical
// lines (LF-terminated lines, including empty lines, plus a nonempty EOF line).
type event struct {
	ProtocolVersion  int    `json:"protocol_version"`
	RequestHash      string `json:"request_hash"`
	Attempt          int64  `json:"attempt"`
	Quiescent        bool   `json:"quiescent"`
	LiveProcesses    int    `json:"live_processes"`
	Sequence         uint64 `json:"sequence"`
	Time             string `json:"time"`
	Kind             string `json:"kind"`
	RunID            string `json:"run_id"`
	State            string `json:"state,omitempty"`
	ExitCode         *int   `json:"exit_code,omitempty"`
	Bytes            uint64 `json:"bytes"`
	Lines            uint64 `json:"lines"`
	Truncated        bool   `json:"truncated"`
	OutcomeUncertain bool   `json:"outcome_uncertain"`
}

type runStatus struct {
	ProtocolVersion  int    `json:"protocol_version"`
	RequestHash      string `json:"request_hash"`
	Attempt          int64  `json:"attempt"`
	ID               string `json:"run_id"`
	State            string `json:"state"`
	Created          string `json:"created"`
	Harness          string `json:"harness,omitempty"`
	Base             string `json:"base,omitempty"`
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

type artifact struct {
	// Relative to the configured state root; no deployment path is exposed.
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}
type collection struct {
	Run    runStatus `json:"run"`
	Events []event   `json:"events"`
	Bundle artifact  `json:"bundle"`
}

func projectStatus(r record) runStatus {
	if terminal(r.State) && (!r.Quiescent || r.LiveProcesses != 0) {
		r.State = "outcome_uncertain"
	}
	return runStatus{ProtocolVersion: r.Request.ProtocolVersion, RequestHash: r.RequestHash, Attempt: r.Request.Attempt, ID: r.ID, State: r.State, Created: r.Created.UTC().Format(time.RFC3339Nano), Harness: r.Harness,
		Base: r.Base, ResultCommit: r.ResultCommit, ExitCode: r.ExitCode, Quiescent: r.Quiescent,
		LiveProcesses: r.LiveProcesses, CancelRequested: r.CancelRequested, CancelReceipt: r.CancelReceipt, Bytes: r.OutputBytes,
		Lines: r.OutputLines, Truncated: r.OutputTruncated, OutcomeUncertain: r.State == "outcome_uncertain"}
}

func statusReply(r record, err error) (string, error) {
	if err != nil && !errors.Is(err, ErrOutcomeUncertain) {
		return "", err
	}
	if validateBoundRecord(r) != nil {
		return "", errors.New("invalid bound record")
	}
	status := projectStatus(r)
	status.OutcomeUncertain = status.OutcomeUncertain || errors.Is(err, ErrOutcomeUncertain)
	out, e := publicJSON(status)
	if e != nil {
		return "", e
	}
	return out, err
}

// Defence in depth: validate EVERY string on the public boundary, including
// future fields. Unknown string fields fail closed. This is schema validation,
// not a credential matcher; safety primarily comes from field provenance.
func allowedPublicString(key, value string) bool {
	switch key {
	case "run_id":
		return runIDPattern.MatchString(value)
	case "base", "result_commit":
		return commitPattern.MatchString(value)
	case "path":
		return artifactPattern.MatchString(value)
	case "sha256", "request_hash", "cancel_receipt":
		return hashPattern.MatchString(value)
	case "time", "created":
		t, err := time.Parse(time.RFC3339Nano, value)
		return err == nil && t.UTC().Format(time.RFC3339Nano) == value
	case "harness":
		return value == "codex" || value == "claude-code" || value == "opencode"
	case "state":
		switch value {
		case "starting", "running", "finished", "failed", "cancelled", "outcome_uncertain":
			return true
		}
	case "kind":
		switch value {
		case "started", "harness_output", "exit", "error":
			return true
		}
	case "code":
		switch value {
		case "invalid_command", "operation_failed", "outcome_uncertain":
			return true
		}
	}
	return false
}

func marshalPublic(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, errors.New("invalid public record")
	}
	var value any
	if json.Unmarshal(b, &value) != nil {
		return nil, errors.New("invalid public record")
	}
	var validate func(string, any) bool
	validate = func(key string, v any) bool {
		switch v := v.(type) {
		case string:
			return allowedPublicString(key, v)
		case map[string]any:
			for k, x := range v {
				if !validate(k, x) {
					return false
				}
			}
		case []any:
			for _, x := range v {
				if !validate(key, x) {
					return false
				}
			}
		}
		return true
	}
	if !validate("", value) {
		return nil, errors.New("invalid public string field")
	}
	return b, nil
}

func publicJSON(v any) (string, error) {
	b, err := marshalPublic(v)
	if len(b) > maxTotal {
		return "", errors.New("reply exceeds limit")
	}
	return string(b), err
}

func diagnostic(code string) string {
	out, err := publicJSON(struct {
		Kind string `json:"kind"`
		Code string `json:"code"`
	}{"error", code})
	if err != nil {
		return ""
	}
	return out
}

// Fail closed on old text-bearing records, unknown fields, duplicate keys,
// alternate key spellings or malformed data. Only our canonical serialization
// is accepted from disk; raw file bytes are never returned to the caller.
func (s *Store) readEvents(id string) ([]event, error) {
	r, err := s.read(id)
	if err != nil || validateBoundRecord(r) != nil {
		return nil, errors.New("invalid event binding")
	}
	b, err := readBounded(filepath.Join(s.runDir(id), "events.ndjson"), maxTotal)
	if err != nil {
		return nil, err
	}
	events := make([]event, 0)
	if len(b) == 0 {
		return events, nil
	}
	if b[len(b)-1] != '\n' {
		return nil, errors.New("invalid event log")
	}
	for _, line := range bytes.Split(b[:len(b)-1], []byte{'\n'}) {
		var ev event
		decoder := json.NewDecoder(bytes.NewReader(line))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&ev) != nil || len(line) > 4096 || ev.ProtocolVersion != r.Request.ProtocolVersion || ev.RequestHash != r.RequestHash || ev.Attempt != r.Request.Attempt || ev.RunID != id || ev.Sequence != uint64(len(events)+1) || ev.Bytes > math.MaxInt64 || ev.Lines > ev.Bytes || ev.LiveProcesses < 0 || (terminal(ev.State) && (!ev.Quiescent || ev.LiveProcesses != 0 || ev.OutcomeUncertain)) {
			return nil, errors.New("invalid event log")
		}
		canonical, e := marshalPublic(ev)
		if e != nil || !bytes.Equal(canonical, line) {
			return nil, errors.New("invalid event log")
		}
		if len(events) > 0 {
			prev := events[len(events)-1]
			if ev.Bytes < prev.Bytes || ev.Lines < prev.Lines || (prev.Truncated && !ev.Truncated) {
				return nil, errors.New("invalid event counters")
			}
		}
		events = append(events, ev)
	}
	return events, nil
}

// Reserve space for an EOF count snapshot and the process exit even after the
// detail cap. A refused detail record does not stop counting or drain handling.
const eventReserve = 4096

var errEventCapacity = errors.New("event capacity reached")

func (s *Store) append(id, kind string) error {
	return s.locked(func() error { return s.appendUnlocked(id, kind, false) })
}
func (s *Store) appendUnlocked(id, kind string, detail bool) error {
	r, err := s.read(id)
	if err != nil {
		return err
	}
	p := filepath.Join(s.runDir(id), "events.ndjson")
	prior, err := readBounded(p, maxTotal)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	status := projectStatus(r)
	ev := event{ProtocolVersion: r.Request.ProtocolVersion, RequestHash: r.RequestHash, Attempt: r.Request.Attempt, Quiescent: r.Quiescent, LiveProcesses: r.LiveProcesses, Sequence: uint64(bytes.Count(prior, []byte{'\n'}) + 1), Time: time.Now().UTC().Format(time.RFC3339Nano),
		Kind: kind, RunID: id, State: status.State, ExitCode: r.ExitCode, Bytes: r.OutputBytes, Lines: r.OutputLines,
		Truncated: r.OutputTruncated, OutcomeUncertain: status.OutcomeUncertain}
	b, err := marshalPublic(ev)
	if err != nil {
		return err
	}
	limit := maxTotal
	if detail {
		limit -= eventReserve
	}
	if len(prior)+len(b)+1 > limit {
		return errEventCapacity
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(b, '\n'))
	return err
}

func (s *Store) countOutput(id string, n, lines uint64, truncated, final bool) error {
	return s.locked(func() error {
		r, err := s.read(id)
		if err != nil {
			return err
		}
		if r.OutputBytes > math.MaxInt64 || r.OutputLines > math.MaxInt64 || n > math.MaxInt64-r.OutputBytes || lines > math.MaxInt64-r.OutputLines {
			return errors.New("output counters exceed limit")
		}
		r.OutputBytes += n
		r.OutputLines += lines
		r.OutputTruncated = r.OutputTruncated || truncated
		if err = s.writeUnlocked(r); err != nil {
			return err
		}
		if err = s.appendUnlocked(id, "harness_output", !final); errors.Is(err, errEventCapacity) && !final {
			r.Version++
			r.OutputTruncated = true
			return s.writeUnlocked(r)
		}
		return err
	})
}

// The sink never buffers or parses harness text, including JSON. No supported
// adapter currently has a pinned trusted status schema, so even claimed typed
// statuses are discarded. Authoritative exit status comes from cmd.Wait only.
// Memory is constant regardless of line length, chunking, encoding or nesting.
// Snapshots checkpoint every maxLine bytes and at EOF. Live counters can lag by
// the current count-only suffix, which is lost if the worker dies before EOF.
// Stdout/stderr share this sink and are counted as one merged byte stream.
type lineSink struct {
	s            *Store
	id           string
	mu           sync.Mutex
	bytes, lines uint64
	lineBytes    uint64
	truncated    bool
	closed       bool
	err          error
}

func (w *lineSink) publish(final bool) {
	if w.err == nil {
		w.err = w.s.countOutput(w.id, w.bytes, w.lines, w.truncated, final)
	}
	w.bytes, w.lines = 0, 0
}

// Caller holds mu (or has exclusive ownership).
func (w *lineSink) flush() {
	if w.closed {
		return
	}
	w.closed = true
	if w.lineBytes > 0 {
		w.lines++
	}
	w.publish(true)
}
func (w *lineSink) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return 0, io.ErrClosedPipe
	}
	if w.err != nil {
		return 0, w.err
	}
	for i, c := range b {
		w.bytes++
		if c == '\n' {
			w.lines++
			w.lineBytes = 0
		} else {
			// Saturate line length: only the threshold and nonempty flag matter.
			if w.lineBytes <= maxLine {
				w.lineBytes++
			}
			if w.lineBytes > maxLine {
				w.truncated = true
			}
		}
		if w.bytes == maxLine {
			w.publish(false)
			if w.err != nil {
				return i + 1, w.err
			}
		}
	}
	return len(b), nil
}
