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
// describe the raw log kept on the worker; EventCount describes this reply.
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
