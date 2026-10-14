package opsmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestFix5MixedStreamRedaction(t *testing.T) {
	cases := map[string]string{
		"exact-mixed-record-regression": `{"safe":"visible-before"}` + "\nINFO\n" + `{"\u0070assword":[{"v":"inert-fifth-labelled-value"}],"safe":"visible-after"}`,
		"common-escape-malformed":       "visible\n" + `"pass\tword": {invalid: "inert-hidden-value"}` + "\nafter visible",
		"safe-quoted-log":               `INFO "{\"ok\":17,\"message\":\"visible\"}" after visible`,
		"json-common-escape-key":        `{"pass\tword":["inert-hidden-value"],"safe":"visible"}`,
		"quoted-bearer":                 `visible Bearer "inert-hidden-value"; after visible`,
		"quoted-basic":                  `visible Basic 'inert-hidden-value'; after visible`,
		"log-escaped-key":               "INFO visible\n" + `{"\u0070assword":["inert-hidden-value",{"x":"inert-hidden-value"}],"safe":"visible"}`,
		"mixed-record-escaped-key":      "{\"safe\":\"visible\"}\nINFO\n" + `{"\u0070assword":{"x":"inert-hidden-value"},"after":"after visible"}`,
		"json-string-escaped-key":       `{"message":"{\"api\\u005fkey\":{\"x\":\"inert-hidden-value\"},\"ok\":true}","safe":"visible"}`,
		"log-prefixed":                  `INFO visible {"api\u005fkey":{"x":"inert-hidden-value"},"after":"after visible"}`,
		"quoted-log":                    `INFO visible "{\"\u0070assword\":[\"inert-hidden-value\"]}" after visible`,
		"escaped-malformed":             "visible\n" + `"\u0070assword": {invalid: ["inert-hidden-value"]}` + "\nafter visible",
		"hex-malformed":                 "visible\n" + `'\x70assword' = [inert-hidden-value]` + "\nafter visible",
		"escaped-truncated":             "visible\n" + `"api\u005fkey": {invalid: ["inert-hidden-value"`,
		"embedded-depth":                `{"message":"\"{\\\"password\\\":\\\"inert-hidden-value\\\"}\"","safe":"visible"}`,
		"object":                        "{\n\"api_key\": {\n\"value\": \"inert-hidden-value\", \"nested\": [{\"x\": 5}]\n},\n\"safe\": \"visible\"\n}",
		"array":                         "{\n\"password\": [\n\"inert-hidden-value\", [{\"x\": \"inert-hidden-value\"}]] ,\n\"safe\": \"visible\"}",
		"nested":                        "[\n[{\"api_key\": {\"x\": \"inert-hidden-value\"}, \"safe\": \"visible\"}]\n]",
		"multiline string":              "{\"safe\":\"visible\", \"password\": \"inert-hidden-value\nmore hidden\"}",
		"truncated":                     "visible\napi_key = {\nvalue: inert-hidden-value\n[\nmore hidden",
		"concatenated":                  `{ "api_key": {"value": "inert-hidden-value"}, "safe": "visible"}{"password":["inert-hidden-value"],"ok":17}`,
		"log":                           "log visible\napi_key = {\nvalue: inert-hidden-value, nested: [ { x: \"} ] \\\"\" } ]\n}\npassword = [\ninert-hidden-value\n]\nafter visible",
		"mixed":                         "{\"safe\":\"visible\"}\nlog\npassword: [\ninert-hidden-value\n]\nafter visible",
		"escaped multiline":             `{ "password": "inert-hidden-value\nmore hidden", "safe": "visible" }`,
		"numeric":                       `{ "secret": 987654321, "safe": "visible" }`,
		"unterminated string":           "visible\npassword: \"inert-hidden-value\nmore hidden",
	}
	embedded := `{"password":"inert-hidden-value"}`
	for i := 0; i < 8; i++ {
		encoded, _ := json.Marshal(embedded)
		embedded = string(encoded)
	}
	outer, _ := json.Marshal(map[string]string{"message": embedded, "safe": "visible"})
	cases["depth-limit"] = string(outer)
	for name, text := range cases {
		t.Run(name, func(t *testing.T) {
			var audit bytes.Buffer
			s := NewServer(newFakeProxmox(), credentialSSH{newFakeSSH(), strings.Split(text, "\n")}, testConfig(t), NewAuditLogger(&audit))
			v, err := s.CallTool(context.Background(), "tail_run", json.RawMessage(`{"run_id":"r-safe","lines":200}`))
			if err != nil {
				t.Fatal(err)
			}
			b, _ := json.Marshal(v)
			for _, output := range []string{string(b), s.redact(text), audit.String()} {
				for _, hidden := range []string{"inert-hidden-value", "inert-fifth-labelled-value", "more hidden", "987654321"} {
					if strings.Contains(output, hidden) {
						t.Errorf("leaked %s: %s", hidden, output)
					}
				}
			}
			if !strings.Contains(string(b), "visible") {
				t.Errorf("lost safe neighbour: %s", b)
			}
			if name == "exact-mixed-record-regression" && (!strings.Contains(string(b), "visible-before") || !strings.Contains(string(b), "visible-after")) {
				t.Error("lost mixed-record neighbours")
			}
			if (name == "log" || name == "mixed" || name == "mixed-record-escaped-key" || name == "log-prefixed" || name == "quoted-log" || name == "escaped-malformed" || name == "hex-malformed") && !strings.Contains(string(b), "after visible") {
				t.Errorf("lost following neighbour: %s", b)
			}
		})
	}
}

func TestFix5EmbeddedScopeAndSafeValues(t *testing.T) {
	var v map[string]any
	text := `{"message":"{\"password\":{\"v\":\"inert-hidden-value\"},\"ok\":17}","neighbour":"visible","safe_json":"{\"ok\":17}","safe":[true,17]}`
	if err := json.Unmarshal([]byte(redactTail(text, nil)), &v); err != nil {
		t.Fatal(err)
	}
	if v["message"] != "[redacted]" || v["neighbour"] != "visible" || v["safe_json"] != `{"ok":17}` {
		t.Fatalf("incorrect string scope: %v", v)
	}
	safe := v["safe"].([]any)
	if safe[0] != true || safe[1] != float64(17) {
		t.Fatalf("changed safe values: %v", safe)
	}
}

func TestFix5EscapedScopeBeforeSuffix(t *testing.T) {
	for _, text := range []string{
		"INFO visible\n" + `"\u0070assword": {invalid: [` + "\ninert-hidden-value\n",
		"INFO visible\n" + `"api\u005fkey": "` + "\ninert-hidden-value\n",
	} {
		s := NewServer(newFakeProxmox(), credentialSSH{newFakeSSH(), strings.Split(text, "\n")}, testConfig(t), NullAudit())
		out, err := s.TailRun(context.Background(), "r-safe", 1)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(strings.Join(out, ""), "inert-hidden-value") {
			t.Fatal("suffix leaked escaped credential scope")
		}
	}
}
