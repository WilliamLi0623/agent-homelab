package main

// Adversarial probes only. All credentials below are invented fixtures.
import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode"
	"unicode/utf16"
)

type probeVariant struct {
	name, cause string
	encode      func(string) string
}
type probeCredential struct{ name, value string }

func probeCredentials() []probeCredential {
	return []probeCredential{
		{"ASCII", `Aq7Bm2Cz9Dx4Ef8Gh3Jk6Lp1Mr5Ns0Pt7Uv2Wx9Yb4Za8Cd3Eg6Fh1Jm5Kn0` + " Rv7St2Uw9Xy4Za8Bc3De6Fg1Hi5Jk0/Lm7+Np2=Qr9\"St4'Vw8\\Xy3"},
		{"Unicode", "AéΩÅ中😀ßﬃøЖq7Bñδ界🚀çŁ9Düσ京🧪ťÆ4Eáλ語🎯žĐ8Föπ漢🌙ğÞ3Gíψ字🦊šŒ6Húφ文🐳řĦ1Jýχ学🍀đŊ5Kàξ校🔥łƏ0Lêζ試🎵ńÐ7Môθ験🌈ćØ2Nèη合💎źŦ9Pûκ成🪐æŴ4Q R/+=\"'\\"},
	}
}

func probeJSON(s string) string { b, _ := json.Marshal(s); return string(b[1 : len(b)-1]) }
func probeUnicode(s string, all, upper bool) string {
	var b strings.Builder
	for _, r := range s {
		if !all && r < 128 {
			b.WriteString(probeJSON(string(r)))
			continue
		}
		for _, u := range utf16.Encode([]rune{r}) {
			f := `\u%04x`
			if upper {
				f = `\u%04X`
			}
			fmt.Fprintf(&b, f, u)
		}
	}
	return b.String()
}
func probeByteEscape(s, prefix, format string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		b.WriteString(prefix)
		fmt.Fprintf(&b, format, c)
	}
	return b.String()
}
func probeRuneEscape(s, format string) string {
	var b strings.Builder
	for _, r := range s {
		fmt.Fprintf(&b, format, r)
	}
	return b.String()
}
func probeInterleave(s, sep string) string {
	a := []rune(s)
	var b strings.Builder
	for i, r := range a {
		if i > 0 {
			b.WriteString(sep)
		}
		b.WriteRune(r)
	}
	return b.String()
}
func probeWrap(s string, n int, sep string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if i > 0 && i%n == 0 {
			b.WriteString(sep)
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
func probeNFD(s string) string {
	// Exact canonical decompositions for every composed Latin character in our fixture.
	return strings.NewReplacer("é", "e\u0301", "Å", "A\u030a", "ñ", "n\u0303", "ç", "c\u0327", "ü", "u\u0308", "ť", "t\u030c", "á", "a\u0301", "ž", "z\u030c", "ö", "o\u0308", "ğ", "g\u0306", "í", "i\u0301", "š", "s\u030c", "ú", "u\u0301", "ř", "r\u030c", "ý", "y\u0301", "à", "a\u0300", "ê", "e\u0302", "ń", "n\u0301", "ô", "o\u0302", "ć", "c\u0301", "è", "e\u0300", "ź", "z\u0301", "û", "u\u0302", "Ŵ", "W\u0302").Replace(s)
}
func probeVariants() []probeVariant {
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	hexlo := func(s string) string { return hex.EncodeToString([]byte(s)) }
	return []probeVariant{
		{"raw", "supported", func(s string) string { return s }},
		{"base64-std", "supported", b64},
		{"base64-url", "supported", func(s string) string { return base64.URLEncoding.EncodeToString([]byte(s)) }},
		{"base64-rawstd", "supported", func(s string) string { return base64.RawStdEncoding.EncodeToString([]byte(s)) }},
		{"base64-rawurl", "supported", func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }},
		{"hex-lower", "supported", hexlo},
		{"hex-upper", "supported", func(s string) string { return strings.ToUpper(hexlo(s)) }},
		{"hex-mixed", "mixed-encoding", func(s string) string {
			var b strings.Builder
			for i, c := range []byte(s) {
				f := "%02x"
				if i%2 == 0 {
					f = "%02X"
				}
				fmt.Fprintf(&b, f, c)
			}
			return b.String()
		}},
		{"percent-upper", "supported", func(s string) string { return probeByteEscape(s, "%", "%02X") }},
		{"percent-lower", "supported", func(s string) string { return probeByteEscape(s, "%", "%02x") }},
		{"percent-mixed", "mixed-encoding", func(s string) string {
			var b strings.Builder
			for i, c := range []byte(s) {
				f := "%%%02x"
				if i%2 == 0 {
					f = "%%%02X"
				}
				fmt.Fprintf(&b, f, c)
			}
			return b.String()
		}},
		{"percent-selective", "mixed-encoding", func(s string) string { return strings.ReplaceAll(url.PathEscape(s), "A", "%41") }},
		{"url-form-plus", "supported", url.QueryEscape},
		{"url-path", "supported", url.PathEscape},
		{"json-standard", "supported", probeJSON},
		{"json-unicode-nonascii-lower", "unicode-escape", func(s string) string { return probeUnicode(s, false, false) }},
		{"json-unicode-nonascii-upper", "unicode-escape", func(s string) string { return probeUnicode(s, false, true) }},
		{"json-unicode-all-lower", "unicode-escape", func(s string) string { return probeUnicode(s, true, false) }},
		{"json-unicode-all-upper", "unicode-escape", func(s string) string { return probeUnicode(s, true, true) }},
		{"json-escaped-ASCII-A", "unicode-escape", func(s string) string { return strings.ReplaceAll(probeJSON(s), "A", `\u0041`) }},
		{"json-escaped-slash", "unicode-escape", func(s string) string { return strings.ReplaceAll(probeJSON(s), "/", `\/`) }},
		{"x-bytes-lower", "other-escape", func(s string) string { return probeByteEscape(s, `\x`, "%02x") }},
		{"x-bytes-upper", "other-escape", func(s string) string { return probeByteEscape(s, `\x`, "%02X") }},
		{"unicode-braces-lower", "other-escape", func(s string) string { return probeRuneEscape(s, `\u{%x}`) }},
		{"unicode-braces-upper", "other-escape", func(s string) string { return probeRuneEscape(s, `\u{%X}`) }},
		{"html-decimal", "other-escape", func(s string) string { return probeRuneEscape(s, "&#%d;") }},
		{"html-hex-lower", "other-escape", func(s string) string { return probeRuneEscape(s, "&#x%x;") }},
		{"html-hex-upper", "other-escape", func(s string) string { return probeRuneEscape(s, "&#x%X;") }},
		{"html-decimal-padded", "other-escape", func(s string) string { return probeRuneEscape(s, "&#%08d;") }},
		{"unicode-NFC", "supported", func(s string) string { return s }},
		{"unicode-NFD", "unicode-equivalence", probeNFD},
		{"unicode-NFKD", "unicode-equivalence", func(s string) string { return strings.ReplaceAll(probeNFD(s), "ﬃ", "ffi") }},
		{"unicode-NFKC", "unicode-equivalence", func(s string) string { return strings.ReplaceAll(s, "ﬃ", "ffi") }},
		{"fullwidth-ASCII", "unicode-equivalence", func(s string) string {
			return strings.Map(func(r rune) rune {
				if r >= 33 && r <= 126 {
					return r + 0xfee0
				}
				if r == ' ' {
					return '\u3000'
				}
				return r
			}, s)
		}},
		{"case-lower", "case-transform", strings.ToLower},
		{"case-upper", "case-transform", strings.ToUpper},
		{"case-swap", "case-transform", func(s string) string {
			return strings.Map(func(r rune) rune {
				if unicode.IsUpper(r) {
					return unicode.ToLower(r)
				}
				return unicode.ToUpper(r)
			}, s)
		}},
		{"interleave-ANSI", "interleaved-control", func(s string) string { return probeInterleave(s, "\x1b[31m") }},
		{"interleave-NUL", "interleaved-control", func(s string) string { return probeInterleave(s, "\x00") }},
		{"interleave-ZWSP", "interleaved-control", func(s string) string { return probeInterleave(s, "\u200b") }},
		{"interleave-ZWJ", "interleaved-control", func(s string) string { return probeInterleave(s, "\u200d") }},
		{"interleave-wordjoiner", "interleaved-control", func(s string) string { return probeInterleave(s, "\u2060") }},
		{"shell-single-quoted", "supported", func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }},
		{"shell-segmented", "supported", func(s string) string { return "'" + probeInterleave(s, "''") + "'" }},
		{"shell-backslash-LF", "supported", func(s string) string { return probeInterleave(s, "\\\n") }},
		{"shell-backslash-CRLF", "supported", func(s string) string { return probeInterleave(s, "\\\r\n") }},
		{"shell-ANSI-C", "other-escape", func(s string) string { return "$'" + probeByteEscape(s, `\x`, "%02x") + "'" }},
		{"quoted-printable-soft-LF", "soft-break", func(s string) string { return probeWrap(s, 13, "=\n") }},
		{"quoted-printable-soft-CRLF", "soft-break", func(s string) string { return probeWrap(s, 13, "=\r\n") }},
		{"quoted-printable-encoded", "soft-break", func(s string) string { return probeWrap(probeByteEscape(s, "=", "%02X"), 15, "=\r\n") }},
		{"base64-of-json-standard", "nested-encoding", func(s string) string { return b64(probeJSON(s)) }},
		{"base64-of-json-unicode", "nested-encoding", func(s string) string { return b64(probeUnicode(s, true, false)) }},
		{"base64-of-hex", "nested-encoding", func(s string) string { return b64(hexlo(s)) }},
		{"json-of-base64", "supported", func(s string) string { return probeJSON(b64(s)) }},
		{"json-unicode-of-base64", "nested-encoding", func(s string) string { return probeUnicode(b64(s), true, false) }},
		{"percent-of-base64", "nested-encoding", func(s string) string { return probeByteEscape(b64(s), "%", "%02X") }},
	}
}

type probeFrame struct {
	name                    string
	width                   int
	sep, transport, context string
	chunk                   int
}

// Six pairwise framing/chunk samples retain all transport and wrapping classes.
func probeFrames() []probeFrame {
	return []probeFrame{
		{"raw/U/c1", 0, "", "raw", "solo", 1},
		{"json/U/c7", 0, "", "json", "text", 7},
		{"event/U/all", 0, "", "event", "twice", 0},
		{"raw/L64/all", 64, "\n", "raw", "text", 0},
		{"json/C76/c1", 76, "\r\n", "json", "twice", 1},
		{"event/L76/c7", 76, "\n", "event", "solo", 7},
	}
}
func (f probeFrame) render(value string) string {
	if f.width > 0 {
		value = probeWrap(value, f.width, f.sep)
	}
	if f.context == "text" {
		value = "BEFORE! " + value + " !AFTER"
	}
	if f.context == "twice" {
		value = value + " !REPEAT! " + value
	}
	if f.transport == "json" {
		b, _ := json.Marshal(value)
		value = string(b)
	}
	if f.transport == "event" {
		b, _ := json.Marshal(struct {
			Type    string `json:"type"`
			Content string `json:"content"`
		}{"message", value})
		value = string(b)
	}
	return value
}

func probeCapture(t *testing.T, secret, wire string, chunk int) (string, string, string) {
	t.Helper()
	// Explicitly replace every credential recognized by selectedEnvironment; never use host credentials.
	for _, k := range []string{"OPENAI_API_KEY", "CODEX_API_KEY", "ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN", "OPENCODE_SERVER_PASSWORD"} {
		t.Setenv(k, "")
	}
	t.Setenv("OPENAI_API_KEY", secret)
	work := t.TempDir()
	gitFixture(t, work)
	return probeCaptureAt(t, secret, wire, chunk, work)
}

func probeCaptureAt(t *testing.T, secret, wire string, chunk int, work string) (string, string, string) {
	t.Helper()
	for _, k := range []string{"OPENAI_API_KEY", "CODEX_API_KEY", "ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN", "OPENCODE_SERVER_PASSWORD"} {
		t.Setenv(k, "")
	}
	t.Setenv("OPENAI_API_KEY", secret)
	s := NewStore(t.TempDir(), []string{work}, "", "")
	if err := os.MkdirAll(s.runDir("probe"), 0700); err != nil {
		t.Fatal(err)
	}
	head, err := fixtureGit("-C", work, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	code := 0
	if err := s.write(boundRecord(record{ID: "probe", Harness: "codex", Worktree: work, State: "finished", Quiescent: true, Branch: "refs/heads/run", Base: strings.TrimSpace(string(head)), ResultCommit: strings.TrimSpace(string(head)), ExitCode: &code})); err != nil {
		t.Fatal(err)
	}
	w := &lineSink{s: s, id: "probe"}
	if chunk == 0 {
		chunk = len(wire)
	}
	if chunk == 0 {
		chunk = 1
	}
	for i := 0; i < len(wire); i += chunk {
		end := i + chunk
		if end > len(wire) {
			end = len(wire)
		}
		if _, err := w.Write([]byte(wire[i:end])); err != nil {
			t.Fatal(err)
		}
	}
	w.flush()
	if w.err != nil {
		t.Fatal(w.err)
	}
	b, err := os.ReadFile(filepath.Join(s.runDir("probe"), "events.ndjson"))
	if err != nil {
		t.Fatal(err)
	}
	tail, err := s.Execute(Command{ProtocolVersion: 1, Action: "tail", RunID: "probe"})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENAI_API_KEY", "")
	tailAbsent, err := s.Execute(Command{ProtocolVersion: 1, Action: "tail", RunID: "probe"})
	if err != nil {
		t.Fatal(err)
	}
	if tail != tailAbsent {
		t.Fatal("tail depends on credential environment")
	}
	collect, err := s.Execute(Command{ProtocolVersion: 1, Action: "collect", RunID: "probe"})
	if err != nil {
		t.Fatal(err)
	}
	return string(b), tailAbsent, collect
}

type probeNeedle struct {
	Value, Encoding string
	Start, Runes    int
	Literal         bool
}

func probeCompact(s string) string { return strings.NewReplacer("\n", "", "\r", "").Replace(s) }
func probeNeedles(secret string) []probeNeedle {
	// Independent test-only encoding generators; no product decoding or matching.
	// Six to eight rune windows also provide base64 windows aligned to 3-byte boundaries.
	r := []rune(secret)
	seen := map[string]bool{}
	var out []probeNeedle
	for start := 0; start+6 <= len(r); start++ {
		for n := 6; n <= 8 && start+n <= len(r); n++ {
			for _, v := range probeVariants() {
				x := v.encode(string(r[start : start+n]))
				// Strip only wrappers introduced by these generators. A quote
				// belonging to the credential is part of the six-rune witness.
				switch v.name {
				case "shell-single-quoted", "shell-segmented":
					x = x[1 : len(x)-1]
				case "shell-ANSI-C":
					x = x[2 : len(x)-1]
				}
				x = probeCompact(x)
				if x != "" && !seen[x] {
					seen[x] = true
					literal := v.cause != "unicode-equivalence" && v.cause != "case-transform" && v.cause != "interleaved-control"
					out = append(out, probeNeedle{x, v.name, start, n, literal})
				}
			}
		}
	}
	return out
}

type probeView struct{ name, value string }

func probeViews(s string) []probeView {
	out := []probeView{{"serialized", s}}
	seen := map[string]bool{s: true}
	var texts []string
	for _, line := range strings.Split(s, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var e struct {
			Text string `json:"text"`
		}
		if json.Unmarshal([]byte(line), &e) == nil {
			texts = append(texts, e.Text)
		}
	}
	if len(texts) > 0 {
		out = append(out, probeView{"event-text-joined", strings.Join(texts, "")}, probeView{"event-text-lines", strings.Join(texts, "\n")})
	}
	// Decode valid nested JSON strings/objects as consumers do, bounded to three layers.
	for depth := 0; depth < 3; depth++ {
		prior := append([]probeView(nil), out...)
		for _, v := range prior {
			var any interface{}
			if json.Unmarshal([]byte(v.value), &any) != nil {
				continue
			}
			var walk func(interface{})
			walk = func(x interface{}) {
				switch x := x.(type) {
				case string:
					if !seen[x] {
						seen[x] = true
						out = append(out, probeView{v.name + "/json-string", x})
					}
				case map[string]interface{}:
					for _, y := range x {
						walk(y)
					}
				case []interface{}:
					for _, y := range x {
						walk(y)
					}
				}
			}
			walk(any)
		}
	}
	return out
}

type probeHit struct {
	View, Encoding, Witness string
	Start, Runes            int
}

// Aho-Corasick literal search keeps the large independent oracle linear in
// observed output size. This is test infrastructure, not the product matcher.
type probeTrieNode struct {
	edges   map[byte]int
	fail    int
	outputs []int
}

var probeTries = map[*probeNeedle][]probeTrieNode{}

func probeTrie(needles []probeNeedle) []probeTrieNode {
	if cached, ok := probeTries[&needles[0]]; ok {
		return cached
	}
	nodes := []probeTrieNode{{edges: map[byte]int{}}}
	for i, n := range needles {
		state := 0
		for _, c := range []byte(n.Value) {
			next, ok := nodes[state].edges[c]
			if !ok {
				next = len(nodes)
				nodes[state].edges[c] = next
				nodes = append(nodes, probeTrieNode{edges: map[byte]int{}})
			}
			state = next
		}
		nodes[state].outputs = append(nodes[state].outputs, i)
	}
	var queue []int
	for _, child := range nodes[0].edges {
		queue = append(queue, child)
	}
	for q := 0; q < len(queue); q++ {
		state := queue[q]
		for c, child := range nodes[state].edges {
			queue = append(queue, child)
			f := nodes[state].fail
			for f != 0 {
				if _, ok := nodes[f].edges[c]; ok {
					break
				}
				f = nodes[f].fail
			}
			if next, ok := nodes[f].edges[c]; ok {
				nodes[child].fail = next
			}
			nodes[child].outputs = append(nodes[child].outputs, nodes[nodes[child].fail].outputs...)
		}
	}
	probeTries[&needles[0]] = nodes
	return nodes
}
func probeFindMode(s string, needles []probeNeedle, literal bool) *probeHit {
	nodes := probeTrie(needles)
	for _, v := range probeViews(s) {
		state := 0
		for _, c := range []byte(probeCompact(v.value)) {
			for state != 0 {
				if _, ok := nodes[state].edges[c]; ok {
					break
				}
				state = nodes[state].fail
			}
			if next, ok := nodes[state].edges[c]; ok {
				state = next
			}
			for _, i := range nodes[state].outputs {
				n := needles[i]
				if !literal || n.Literal {
					return &probeHit{v.name, n.Encoding, n.Value, n.Start, n.Runes}
				}
			}
		}
	}
	return nil
}
func probeFind(s string, needles []probeNeedle) *probeHit { return probeFindMode(s, needles, false) }

// This reduced matrix keeps representatives of every red-team root-cause class.
// The full independent generator catalog is retained for witness detection.
func TestEncodingClassProbe(t *testing.T) {
	selected := map[string]bool{}
	for _, name := range []string{
		"raw", "base64-std", "base64-rawurl", "hex-mixed", "percent-mixed", "percent-selective",
		"json-standard", "json-unicode-nonascii-upper", "json-unicode-all-lower", "json-escaped-ASCII-A",
		"x-bytes-lower", "unicode-braces-upper", "html-decimal", "html-hex-upper",
		"unicode-NFD", "unicode-NFKD", "unicode-NFKC", "fullwidth-ASCII", "case-swap",
		"interleave-ANSI", "interleave-NUL", "interleave-ZWSP", "shell-segmented", "shell-ANSI-C",
		"quoted-printable-soft-CRLF", "quoted-printable-encoded", "base64-of-json-unicode", "json-unicode-of-base64",
	} {
		selected[name] = true
	}
	work := t.TempDir()
	gitFixture(t, work)
	for _, c := range probeCredentials() {
		needles := probeNeedles(c.value)
		for _, v := range probeVariants() {
			if !selected[v.name] {
				continue
			}
			for _, f := range probeFrames() {
				t.Run(c.name+"/"+v.name+"/"+f.name, func(t *testing.T) {
					wire := f.render(v.encode(c.value))
					control, _ := json.Marshal(map[string]string{"text": wire})
					if probeFind(string(control), needles) == nil {
						t.Fatal("oracle blind spot on positive control")
					}
					if probeFind(`{"kind":"harness_output","bytes":123,"lines":2}`, needles) != nil {
						t.Fatal("oracle false positive")
					}
					e, tail, collect := probeCaptureAt(t, c.value, wire, f.chunk, work)
					for name, output := range map[string]string{"events.ndjson": e, "tail": tail, "collect": collect} {
						if h := probeFind(output, needles); h != nil {
							t.Errorf("%s exposes %d-rune witness via %s", name, h.Runes, h.Encoding)
						}
					}
				})
			}
		}
	}
}

func TestEncodingOracleProbe(t *testing.T) {
	for _, c := range probeCredentials() {
		n := probeNeedles(c.value)
		for _, v := range probeVariants() {
			if probeFind(v.encode(c.value), n) == nil {
				t.Errorf("no witness for %s/%s", c.name, v.name)
			}
		}
	}
}
