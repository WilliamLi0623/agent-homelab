package opsmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestFix4WholeStreamRedaction(t *testing.T) {
	cases := map[string]string{
		"object":              "{\n\"api_key\": {\n\"value\": \"inert-hidden-value\", \"nested\": [{\"x\": 5}]\n},\n\"safe\": \"visible\"\n}",
		"array":               "{\n\"password\": [\n\"inert-hidden-value\", [{\"x\": \"inert-hidden-value\"}]] ,\n\"safe\": \"visible\"}",
		"nested":              "[\n[{\"api_key\": {\"x\": \"inert-hidden-value\"}, \"safe\": \"visible\"}]\n]",
		"multiline string":    "{\"safe\":\"visible\", \"password\": \"inert-hidden-value\nmore hidden\"}",
		"truncated":           "visible\napi_key = {\nvalue: inert-hidden-value\n[\nmore hidden",
		"concatenated":        `{ "api_key": {"value": "inert-hidden-value"}, "safe": "visible"}{"password":["inert-hidden-value"],"ok":17}`,
		"log":                 "log visible\napi_key = {\nvalue: inert-hidden-value, nested: [ { x: \"} ] \\\"\" } ]\n}\npassword = [\ninert-hidden-value\n]\nafter visible",
		"mixed":               "{\"safe\":\"visible\"}\nlog\npassword: [\ninert-hidden-value\n]\nafter visible",
		"escaped multiline":   `{ "password": "inert-hidden-value\nmore hidden", "safe": "visible" }`,
		"numeric":             `{ "secret": 987654321, "safe": "visible" }`,
		"unterminated string": "visible\npassword: \"inert-hidden-value\nmore hidden",
	}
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
				for _, hidden := range []string{"inert-hidden-value", "more hidden", "987654321"} {
					if strings.Contains(output, hidden) {
						t.Errorf("leaked %s: %s", hidden, output)
					}
				}
			}
			if !strings.Contains(string(b), "visible") {
				t.Errorf("lost safe neighbour: %s", b)
			}
			if (name == "log" || name == "mixed") && !strings.Contains(string(b), "after visible") {
				t.Errorf("lost following neighbour: %s", b)
			}
		})
	}
}

func TestFix4ScopedRedactionBeforeSuffix(t *testing.T) {
	for _, text := range []string{
		"visible\napi_key: {\nvalue: inert-hidden-value\n}",
		"visible\npassword: [\n{ value: inert-hidden-value }\n",
		"visible\npassword: {]\ninert-hidden-value",
	} {
		s := NewServer(newFakeProxmox(), credentialSSH{newFakeSSH(), strings.Split(text, "\n")}, testConfig(t), NullAudit())
		out, err := s.TailRun(context.Background(), "r-safe", 1)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(strings.Join(out, ""), "inert-hidden-value") {
			t.Fatalf("suffix leaked: %v", out)
		}
	}
}

func TestFix4JSONStreamKeepsTypedNeighbours(t *testing.T) {
	text := "{\n\"api_key\":{\"hidden\":17},\"safe\":[true,17,{\"ok\":\"visible\"}]}{\"password\":[1],\"ok\":false}"
	decoder := json.NewDecoder(strings.NewReader(redactTail(text, nil)))
	for i := 0; i < 2; i++ {
		var record map[string]any
		if err := decoder.Decode(&record); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if record["api_key"] != "[redacted]" {
				t.Fatalf("subtree not replaced: %v", record)
			}
			safe := record["safe"].([]any)
			if safe[0] != true || safe[1] != float64(17) || safe[2].(map[string]any)["ok"] != "visible" {
				t.Fatalf("changed safe subtree: %v", safe)
			}
		} else if record["password"] != "[redacted]" || record["ok"] != false {
			t.Fatalf("changed second record: %v", record)
		}
	}
}
