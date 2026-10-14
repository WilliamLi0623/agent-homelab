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
	name = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || strings.ContainsRune("-_\"'", r) {
			return -1
		}
		return unicode.ToLower(r)
	}, name)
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
var authScheme = regexp.MustCompile(`(?i)\b(bearer|basic)\s+`)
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

// The boolean records labelled material anywhere in the decoded value. Embedded
// JSON strings are suppressed as a whole when they carry such material.
func redactJSON(value any, depth int) (any, bool) {
	found := false
	switch v := value.(type) {
	case map[string]any:
		for key, child := range v {
			if credentialName(key) {
				v[key] = "[redacted]"
				found = true
			} else {
				clean, sensitive := redactJSON(child, depth)
				v[key] = clean
				found = found || sensitive
			}
		}
	case []any:
		for i, child := range v {
			clean, sensitive := redactJSON(child, depth)
			v[i] = clean
			found = found || sensitive
		}
	case string:
		clean, sensitive := redactEmbedded(v, depth)
		return clean, sensitive
	}
	return value, found
}

const embeddedDepthLimit = 3

func redactEmbedded(text string, depth int) (string, bool) {
	// At the recursion bound, fail closed for further structured/quoted content.
	if depth >= embeddedDepthLimit {
		if strings.ContainsAny(text, "{[\"'") || credentialName(text) {
			return "[redacted]", true
		}
		return redactPEM(redactAssignments(text)), false
	}
	clean, sensitive := redactRegions(text, depth+1)
	if sensitive {
		return "[redacted]", true
	}
	return clean, false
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

// Sensitive fallback values retain their scope across physical lines. A malformed
// or unfinished quoted/container value is suppressed through end of stream.
var sensitivePrefix = regexp.MustCompile(`(?i)(?:"((?:\\.|[^"\\])+)"|'((?:\\.|[^'\\])+)'|((?:\\.|[a-z0-9_-])+))\s*[:=]\s*`)

func scopedValueEnd(text string, start int) int {
	if start == len(text) {
		return start
	}
	quote := byte(0)
	var stack []byte
	for i := start; i < len(text); i++ {
		ch := text[i]
		if quote != 0 {
			if ch == '\\' {
				i++
				continue
			}
			if ch == quote {
				quote = 0
				if len(stack) == 0 {
					return i + 1
				}
			}
			continue
		}
		switch ch {
		case '"', '\'':
			quote = ch
		case '{':
			stack = append(stack, '}')
		case '[':
			stack = append(stack, ']')
		case '}', ']':
			if len(stack) == 0 || stack[len(stack)-1] != ch {
				return len(text)
			}
			stack = stack[:len(stack)-1]
			if len(stack) == 0 {
				return i + 1
			}
		}
	}
	return len(text)
}

// Scan every offset, consuming decoded spans atomically. A malformed outer
// value never hides a sensitive prefix: its scope is suppressed before scanning
// any nested spans. Other log text remains eligible for later JSON decoding.
func redactRegions(text string, depth int) (string, bool) {
	var out, plain strings.Builder
	flush := func() {
		out.WriteString(redactAssignments(plain.String()))
		plain.Reset()
	}
	prefixes := make(map[int][]int)
	for _, match := range sensitivePrefix.FindAllStringSubmatchIndex(text, -1) {
		prefixes[match[0]] = match
	}
	// Treat quoted/container scheme payloads with the same scoped suppression as
	// assignments, before decoded spans can split them from their scheme label.
	for _, match := range authScheme.FindAllStringSubmatchIndex(text, -1) {
		if _, exists := prefixes[match[0]]; !exists {
			prefixes[match[0]] = match
		}
	}
	found := false
	for i := 0; i < len(text); {
		if text[i] == '{' || text[i] == '[' {
			decoder := json.NewDecoder(strings.NewReader(text[i:]))
			decoder.UseNumber()
			var value any
			if decoder.Decode(&value) == nil {
				flush()
				clean, sensitive := redactJSON(value, depth)
				found = found || sensitive
				encoded, err := json.Marshal(clean)
				if err != nil {
					out.WriteString("[redacted]")
				} else {
					out.Write(encoded)
				}
				i += int(decoder.InputOffset())
				continue
			}
		}
		if match := prefixes[i]; match != nil {
			key := ""
			for group := 2; group < len(match); group += 2 {
				if match[group] >= 0 {
					key = text[match[group]:match[group+1]]
					break
				}
			}
			normal, _, _ := secretStream(key)
			if credentialName(normal) || strings.EqualFold(normal, "basic") {
				start := match[1]
				end := start
				if start < len(text) {
					switch text[start] {
					case '{', '[', '"', '\'':
						end = scopedValueEnd(text, start)
					default:
						for end < len(text) && !strings.ContainsRune(",;\r\n}", rune(text[end])) {
							end++
						}
					}
				}
				flush()
				out.WriteString("[redacted]")
				found = true
				i = end
				continue
			}
		}
		if text[i] == '"' || text[i] == '\'' {
			end := scopedValueEnd(text, i)
			region := text[i:end]
			var value string
			err := json.Unmarshal([]byte(region), &value)
			if err != nil {
				// Go-style quoted logs additionally support hex escapes and single quotes.
				value, err = unquoteLogString(region)
			}
			if err == nil {
				flush()
				clean, sensitive := redactEmbedded(value, depth)
				found = found || sensitive
				if clean == value {
					out.WriteString(region)
				} else {
					encoded, _ := json.Marshal(clean)
					out.Write(encoded)
				}
				i = end
				continue
			}
		}
		plain.WriteByte(text[i])
		i++
	}
	flush()
	return redactPEM(out.String()), found
}

func unquoteLogString(region string) (string, error) {
	if len(region) < 2 || region[0] != region[len(region)-1] {
		return "", strconv.ErrSyntax
	}
	quote := region[0]
	remaining := region[1 : len(region)-1]
	var out strings.Builder
	for len(remaining) > 0 {
		r, _, tail, err := strconv.UnquoteChar(remaining, quote)
		if err != nil {
			return "", err
		}
		out.WriteRune(r)
		remaining = tail
	}
	return out.String(), nil
}

func redactCredentials(text string) string {
	clean, _ := redactRegions(text, 0)
	return clean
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
	return redactCredentials(text)
}
