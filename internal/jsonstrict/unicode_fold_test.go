package jsonstrict

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode"
	"unicode/utf16"
)

// Every SimpleFold cycle must be rejected like encoding/json struct aliases,
// including cycles with more than two members (S/s/ſ, K/k/K, Σ/σ/ς).
func TestCheckRejectsEveryUnicodeFoldCycle(t *testing.T) {
	for first := rune(0); first <= unicode.MaxRune; first++ {
		next := unicode.SimpleFold(first)
		if next <= first {
			continue
		}
		cycle := []rune{first}
		for r := next; r != first; r = unicode.SimpleFold(r) {
			cycle = append(cycle, r)
		}
		smallest := true
		for _, r := range cycle {
			if r < first {
				smallest = false
			}
		}
		if !smallest {
			continue
		}
		for i, a := range cycle {
			for _, b := range cycle[i+1:] {
				ka, kb := "field"+string(a), "field"+string(b)
				if !strings.EqualFold(ka, kb) {
					t.Fatalf("fixture not equivalent: %q/%q", ka, kb)
				}
				for _, quote := range []func(string) string{quoteJSONLiteral, quoteJSONASCII} {
					for _, keys := range [][2]string{{ka, kb}, {kb, ka}} {
						body := "{" + quote(keys[0]) + ":null," + quote(keys[1]) + ":[]}"
						if err := Check([]byte(body)); !errors.Is(err, ErrDuplicateKey) {
							t.Errorf("Check(%s)=%v, want duplicate", body, err)
						}
					}
				}
			}
		}
	}
}

func TestCheckMatchesDecoderAliasesAndPreservesMapKeys(t *testing.T) {
	for _, pair := range [][2]string{{"events", "eventſ"}, {"status", "ſtatus"}, {"exitstatus", "exitſtatus"}} {
		for _, quote := range []func(string) string{quoteJSONLiteral, quoteJSONASCII} {
			for _, keys := range [][2]string{pair, {pair[1], pair[0]}} {
				body := "{" + quote(keys[0]) + ":null," + quote(keys[1]) + ":[]}"
				var decoded struct {
					Events     json.RawMessage `json:"events"`
					Status     json.RawMessage `json:"status"`
					ExitStatus json.RawMessage `json:"exitstatus"`
				}
				if err := json.Unmarshal([]byte(body), &decoded); err != nil {
					t.Fatal(err)
				}
				if err := Check([]byte(body)); !errors.Is(err, ErrDuplicateKey) {
					t.Errorf("decoder aliases passed Check: %s (%v)", body, err)
				}
			}
		}
	}
	for _, field := range []string{"labels", "Labels", "LABELS", "labelſ", "annotations", "Annotations", "ANNOTATIONS", "annotationſ"} {
		body := `{"metadata":{"` + field + `":{"S":"one","s":"two","ſ":"three","K":"four","k":"five","K":"six","Σ":"seven","σ":"eight","ς":"nine"}}}`
		if err := Check([]byte(body)); err != nil {
			t.Errorf("case-sensitive map %s: %v", field, err)
		}
		duplicate := `{"metadata":{"` + field + `":{"ſ":"one","\u017f":"two"}}}`
		if err := Check([]byte(duplicate)); !errors.Is(err, ErrDuplicateKey) {
			t.Errorf("exact escaped map duplicate accepted: %v", err)
		}
	}
}

func quoteJSONLiteral(name string) string {
	data, _ := json.Marshal(name)
	return string(data)
}

func quoteJSONASCII(name string) string {
	var out strings.Builder
	for _, r := range quoteJSONLiteral(name) {
		switch {
		case r < 128:
			out.WriteRune(r)
		case r <= 0xffff:
			fmt.Fprintf(&out, "\\u%04x", r)
		default:
			high, low := utf16.EncodeRune(r)
			fmt.Fprintf(&out, "\\u%04x\\u%04x", high, low)
		}
	}
	return out.String()
}
