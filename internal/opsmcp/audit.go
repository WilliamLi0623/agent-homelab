package opsmcp

import (
	"encoding/json"
	"io"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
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

// Credential recognition is layered, not a guarantee: unknown unlabelled
// secrets cannot be recognised. Tail replies are untrusted and bounded;
// raw logs remain on the worker.
func credentialName(name string) bool {
	name = strings.NewReplacer("-", "", "_", "", "'", "", "\"", "").Replace(strings.ToLower(name))
	for _, marker := range []string{"token", "secret", "password", "passwd", "apikey", "authorization", "bearer", "credential", "privatekey", "cookie", "session", "accesskey"} {
		if strings.Contains(name, marker) {
			return true
		}
	}
	return false
}

var assignment = regexp.MustCompile(`(?i)(["']?([a-z0-9_-]+)["']?\s*[:=]\s*)(?:"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|[^\s,;]+)`)
var header = regexp.MustCompile(`(?im)(["']?(?:authorization|cookie|set-cookie)["']?\s*[:=]\s*)[^\r\n]+`)
var bearer = regexp.MustCompile(`(?i)(\b(?:bearer|basic)\s+)[^\s,;]+`)
var privateBegin = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`)
var privateEnd = regexp.MustCompile(`-----END [A-Z0-9 ]*PRIVATE KEY-----`)

func redactAssignments(text string) string {
	text = header.ReplaceAllString(text, "${1}[redacted]")
	text = bearer.ReplaceAllString(text, "${1}[redacted]")
	return assignment.ReplaceAllStringFunc(text, func(match string) string {
		parts := assignment.FindStringSubmatch(match)
		if credentialName(parts[2]) {
			return parts[1] + "[redacted]"
		}
		return match
	})
}

func redactJSON(value any) any {
	switch v := value.(type) {
	case map[string]any:
		for key, child := range v {
			if credentialName(key) {
				v[key] = "[redacted]"
			} else {
				v[key] = redactJSON(child)
			}
		}
	case []any:
		for i, child := range v {
			v[i] = redactJSON(child)
		}
	case string:
		// Strings can themselves contain labelled credentials or private-key blocks.
		return redactPEM(redactAssignments(v))
	}
	return value
}

// PEM suppression spans records and suppresses truncated blocks to end of stream.
func redactPEM(text string) string {
	var out strings.Builder
	for {
		begin := privateBegin.FindStringIndex(text)
		if begin == nil {
			out.WriteString(text)
			break
		}
		out.WriteString(text[:begin[0]])
		out.WriteString("[redacted]")
		remaining := text[begin[1]:]
		end := privateEnd.FindStringIndex(remaining)
		if end == nil {
			break
		}
		text = remaining[end[1]:]
	}
	return out.String()
}

func redactCredentials(text string) string {
	var value any
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	if decoder.Decode(&value) == nil {
		var extra any
		if decoder.Decode(&extra) == io.EOF {
			encoded, err := json.Marshal(redactJSON(value))
			if err == nil {
				return string(encoded)
			}
		}
	}
	return redactPEM(redactAssignments(text))
}

// Normalise a stream for known-secret matching, retaining byte positions so
// replacement removes the entire original span, including interleaved escapes,
// whitespace, quotes and newlines. Escaped characters are decoded first.
func secretStream(text string) (string, []int, []int) {
	var out strings.Builder
	var starts, ends []int
	for i := 0; i < len(text); {
		start := i
		r, width := utf8.DecodeRuneInString(text[i:])
		i += width
		if r == '\\' {
			// Escapes may themselves be escaped by an outer JSON/log layer.
			for i < len(text) && text[i] == '\\' {
				i++
			}
			if i == len(text) {
				continue
			}
			if decoded, _, tail, err := strconv.UnquoteChar("\\"+text[i:], '"'); err == nil {
				r = decoded
				i = len(text) - len(tail)
			} else {
				continue
			}
		}
		if unicode.IsSpace(r) || r == '\\' || r == '"' || r == '\'' {
			continue
		}
		encoded := string(r)
		out.WriteString(encoded)
		for range []byte(encoded) {
			starts = append(starts, start)
			ends = append(ends, i)
		}
	}
	return out.String(), starts, ends
}

func redactKnown(text string, secrets []string) string {
	for _, secret := range secrets {
		needle, _, _ := secretStream(secret)
		if needle == "" {
			continue
		}
		normal, starts, ends := secretStream(text)
		var out strings.Builder
		cursor, offset := 0, 0
		for {
			index := strings.Index(normal[offset:], needle)
			if index < 0 {
				break
			}
			index += offset
			out.WriteString(text[cursor:starts[index]])
			out.WriteString("[redacted]")
			cursor = ends[index+len(needle)-1]
			offset = index + len(needle)
		}
		out.WriteString(text[cursor:])
		text = out.String()
	}
	return text
}

func redactTail(text string, secrets []string) string {
	text = redactPEM(redactKnown(text, secrets))
	records := strings.Split(text, "\n")
	for i, record := range records {
		records[i] = redactCredentials(record)
	}
	return strings.Join(records, "\n")
}
