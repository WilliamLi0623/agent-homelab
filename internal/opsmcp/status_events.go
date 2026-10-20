package opsmcp

import (
	"encoding/json"
	"io"
	"regexp"
	"strings"
	"time"
)

// StatusEventType enumerates the only accepted run-agent telemetry records.
type StatusEventType string

const (
	StatusEventStatus   StatusEventType = "status"
	StatusEventProgress StatusEventType = "progress"
	StatusEventExit     StatusEventType = "exit"
)

// StatusEvent is the closed run-agent telemetry contract. It contains no
// worker-controlled prose or output. These observations never settle a journal.
type StatusEvent struct {
	ProtocolVersion  int             `json:"protocol_version,omitempty"`
	RequestHash      string          `json:"request_hash,omitempty"`
	Sequence         uint64          `json:"sequence,omitempty"`
	NativeKind       string          `json:"native_kind,omitempty"`
	NativeState      string          `json:"native_state,omitempty"`
	Quiescent        bool            `json:"quiescent"`
	LiveProcesses    int             `json:"live_processes"`
	WindowTruncated  bool            `json:"window_truncated,omitempty"`
	Type             StatusEventType `json:"type"`
	RunID            string          `json:"run_id"`
	Attempt          int64           `json:"attempt"`
	State            RunStatus       `json:"state"`
	ExitStatus       *int            `json:"exit_status,omitempty"`
	ByteCount        int64           `json:"byte_count"`
	LineCount        int64           `json:"line_count"`
	Timestamp        string          `json:"timestamp"`
	OutcomeUncertain bool            `json:"outcome_uncertain"`
	Truncated        bool            `json:"truncated"`
}

// TailResult exposes status telemetry only. ByteCount/LineCount in each event
// describe cumulative raw output (whose text is discarded by the native runner); EventCount describes this reply.
type TailResult struct {
	RunID      string        `json:"run_id"`
	Events     []StatusEvent `json:"events"`
	EventCount int           `json:"event_count"`
	Truncated  bool          `json:"truncated"`
}

var eventTimestamp = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?Z$`)

// decodeStatusEvent projects exact allowlisted fields, discarding all unknown
// fields. Duplicate keys and malformed known fields reject the whole event.
// Never interpret embedded JSON or reconstruct events from arbitrary log text.
func decodeStatusEvent(line, id string) (StatusEvent, bool) {
	var event StatusEvent
	if len(line) > 4096 {
		return event, false
	}
	d := json.NewDecoder(strings.NewReader(line))
	token, err := d.Token()
	if err != nil || token != json.Delim('{') {
		return event, false
	}
	fields := make(map[string]json.RawMessage)
	for d.More() {
		keyToken, e := d.Token()
		if e != nil {
			return event, false
		}
		key, ok := keyToken.(string)
		if !ok {
			return event, false
		}
		if _, exists := fields[key]; exists {
			return event, false
		}
		var raw json.RawMessage
		if d.Decode(&raw) != nil {
			return event, false
		}
		fields[key] = raw
	}
	if _, err = d.Token(); err != nil {
		return event, false
	}
	// A complete record is required, with no trailing second value or log suffix.
	if d.Decode(new(any)) != io.EOF {
		return event, false
	}
	required := map[string]any{
		"type": &event.Type, "run_id": &event.RunID, "attempt": &event.Attempt,
		"state": &event.State, "byte_count": &event.ByteCount, "line_count": &event.LineCount,
		"timestamp": &event.Timestamp, "outcome_uncertain": &event.OutcomeUncertain, "truncated": &event.Truncated,
	}
	for key, dest := range required {
		raw, ok := fields[key]
		if !ok || string(raw) == "null" || json.Unmarshal(raw, dest) != nil {
			return StatusEvent{}, false
		}
	}
	if raw, ok := fields["exit_status"]; ok {
		if string(raw) == "null" || json.Unmarshal(raw, &event.ExitStatus) != nil || event.ExitStatus == nil || *event.ExitStatus < -1 || *event.ExitStatus > 255 {
			return StatusEvent{}, false
		}
	}
	if _, native := fields["protocol_version"]; native {
		for key, dest := range map[string]any{"protocol_version": &event.ProtocolVersion, "request_hash": &event.RequestHash, "sequence": &event.Sequence, "native_kind": &event.NativeKind, "native_state": &event.NativeState, "quiescent": &event.Quiescent, "live_processes": &event.LiveProcesses} {
			raw, ok := fields[key]
			if !ok || string(raw) == "null" || json.Unmarshal(raw, dest) != nil {
				return StatusEvent{}, false
			}
		}
		if raw, ok := fields["window_truncated"]; ok {
			if string(raw) == "null" || json.Unmarshal(raw, &event.WindowTruncated) != nil {
				return StatusEvent{}, false
			}
		}
		if event.ProtocolVersion != 1 || event.Sequence == 0 || !p3Digest.MatchString(event.RequestHash) || !p3State(event.NativeState) || event.LiveProcesses < 0 {
			return StatusEvent{}, false
		}
		nativeEvent := P3EventObservation{ProtocolVersion: event.ProtocolVersion, RequestHash: event.RequestHash, Sequence: event.Sequence, Kind: event.NativeKind, State: event.NativeState, RunID: event.RunID, Attempt: event.Attempt, Quiescent: event.Quiescent, LiveProcesses: event.LiveProcesses, ExitCode: event.ExitStatus, Bytes: uint64(event.ByteCount), Lines: uint64(event.LineCount), Time: event.Timestamp, OutcomeUncertain: event.OutcomeUncertain, Truncated: event.Truncated}
		switch event.NativeKind {
		case "started", "harness_output", "exit", "error":
		default:
			return StatusEvent{}, false
		}
		projected := projectP3Event(nativeEvent)
		if event.State != projected.State || event.Type != projected.Type || (terminal(event.State) && (!event.Quiescent || event.LiveProcesses != 0 || event.OutcomeUncertain)) {
			return StatusEvent{}, false
		}
	}
	if !validStatusEvent(event, id) {
		return StatusEvent{}, false
	}
	return event, true
}

// Defence in depth: every returned string is an exact enum, pinned identifier
// or strict ISO timestamp. Do not add a free-form string to this schema.
func validStatusEvent(e StatusEvent, id string) bool {
	switch e.Type {
	case StatusEventStatus, StatusEventProgress, StatusEventExit:
	default:
		return false
	}
	if e.RunID != id || !identifier.MatchString(e.RunID) || e.Attempt < 1 || e.ByteCount < 0 || e.LineCount < 0 {
		return false
	}
	if _, err := ParseRunStatus(string(e.State)); err != nil {
		return false
	}
	if !eventTimestamp.MatchString(e.Timestamp) {
		return false
	}
	if _, err := time.Parse(time.RFC3339Nano, e.Timestamp); err != nil {
		return false
	}
	return true
}
