package opsmcp

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"strings"
	"sync"
	"time"
)

// AuditLogger writes one NDJSON line per tool call (H9): time, profile,
// tool, card, result and the VMID or run id. It never writes tokens,
// credentials or full prompts.
type AuditLogger struct {
	mutex  sync.Mutex
	logger *log.Logger
}

// NewAuditLogger builds an audit logger writing to writer.
func NewAuditLogger(writer io.Writer) *AuditLogger {
	return &AuditLogger{logger: log.New(writer, "", 0)}
}

// NullAudit discards audit lines (tests that do not assert on audit).
func NullAudit() *AuditLogger {
	return NewAuditLogger(io.Discard)
}

// Log writes one NDJSON line: time, profile, tool, card, result, vmid/run id.
func (a *AuditLogger) Log(profile, tool, card, result string, vmid int, runID string, start time.Time) {
	if a == nil || a.logger == nil {
		return
	}
	entry := map[string]any{
		"time":    start.UTC().Format(time.RFC3339Nano),
		"profile": profile,
		"tool":    tool,
		"card":    card,
		"result":  result,
	}
	if vmid != 0 {
		entry["vmid"] = vmid
	}
	if runID != "" {
		entry["run_id"] = runID
	}
	encoded, err := json.Marshal(entry)
	if err != nil {
		return
	}
	a.mutex.Lock()
	defer a.mutex.Unlock()
	a.logger.Printf("%s", encoded)
}

// ScrubForTest reports whether text carries secret-looking material.
func ScrubForTest(text string) bool {
	lowered := strings.ToLower(text)
	for _, marker := range []string{"bearer ", "token=", "secret", "credential", "objective", "prompt="} {
		if strings.Contains(lowered, marker) {
			return true
		}
	}
	return false
}

var _ = bytes.MinRead
