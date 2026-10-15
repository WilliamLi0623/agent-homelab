package main

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

// Each case is a minimal wire example for one failure family. The common helper
// feeds the actual runner sink, reads the actual event file, and calls actual tail.
func TestRootCauseProbe(t *testing.T) {
	const ascii = "Aq7Bm2Cz9Dx4"
	cases := []struct {
		name, secret, wire string
		literal            bool
	}{
		{"json-unicode", ascii, `\u0041q7Bm2Cz9Dx4`, true},
		{"other-escapes", ascii, probeByteEscape(ascii, `\x`, "%02x"), true},
		{"mixed-encoding", "JkLpMnQrsTuv", "4A6b4C704D6e517273547576", true},
		{"soft-break", ascii, "Aq7Bm2=\r\nCz9Dx4", true},
		{"nested-encoding", ascii, base64.StdEncoding.EncodeToString([]byte(probeUnicode(ascii, true, false))), true},
		{"unicode-normalization", "é" + ascii, "e\u0301" + ascii, true},
		{"unicode-byte-wrap", "Aq7Bm2Cz9DéEf8Gh3", string(mustProbeJSON(probeWrap("Aq7Bm2Cz9DéEf8Gh3", 11, "\n"))), true},
		{"interleaved-control", ascii, probeInterleave(ascii, "\x00"), false},
		{"case-transform", ascii, strings.ToLower(ascii), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e, tail, collect := probeCapture(t, c.secret, c.wire, 1)
			needles := probeNeedles(c.secret)
			if h := probeFindMode(e, needles, c.literal); h != nil {
				t.Errorf("events.ndjson exposes %d-rune window at %d via %s (literal criterion=%t)", h.Runes, h.Start, h.Encoding, c.literal)
			}
			if h := probeFindMode(collect, needles, c.literal); h != nil {
				t.Errorf("collect exposes %d-rune window via %s", h.Runes, h.Encoding)
			}
			if h := probeFindMode(tail, needles, c.literal); h != nil {
				t.Errorf("tail exposes %d-rune window at %d via %s (literal criterion=%t)", h.Runes, h.Start, h.Encoding, c.literal)
			}
		})
	}
}

func mustProbeJSON(s string) []byte { b, _ := json.Marshal(s); return b }
