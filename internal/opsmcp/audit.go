package opsmcp

import (
	"encoding/json"
	"io"
	"regexp"
	"strings"
	"sync"
	"time"
)

// AuditLogger writes one NDJSON line per tool call (H9): time, profile,
// tool, card, result and the VMID or run id. It never writes tokens,
// credentials or full prompts.
type AuditLogger struct {
	mutex  sync.Mutex
	writer io.Writer
}

// NewAuditLogger builds an audit logger writing to writer.
func NewAuditLogger(writer io.Writer) *AuditLogger {
	return &AuditLogger{writer: writer}
}

// NullAudit discards audit lines (tests that do not assert on audit).
func NullAudit() *AuditLogger {
	return NewAuditLogger(io.Discard)
}

// Write writes one NDJSON line: time, profile, tool, card, result, vmid/run id.
func (a *AuditLogger) Write(profile, tool, card, result string, vmid int, runID string, start time.Time) error {
	if a == nil || a.writer == nil {
		return io.ErrClosedPipe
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
		return io.ErrClosedPipe
	}
	a.mutex.Lock()
	defer a.mutex.Unlock()
	n, err := a.writer.Write(append(encoded, '\n'))
	if err == nil && n != len(encoded)+1 {
		err = io.ErrShortWrite
	}
	return err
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

// Redact complete credential values before reply truncation. Quoted env values
// may contain spaces; header credentials consume the rest of the log line.
var credentialPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?im)(authorization\s*[:=]\s*)([^\r\n]+)`),
	regexp.MustCompile(`(?i)(\b(?:bearer|basic)\s+)([^\s,;]+)`),
	regexp.MustCompile(`(?i)(\b[A-Za-z0-9_]*(?:token|secret|password|passwd|credential|api_key|apikey|access_key|private_key)[A-Za-z0-9_]*\s*[:=]\s*)(?:"[^"\r\n]*"|'[^'\r\n]*'|[^\s,;]+)`),
}

func redactCredentials(text string) string {
	for _, pattern := range credentialPatterns {
		text = pattern.ReplaceAllString(text, "${1}[redacted]")
	}
	return text
}
