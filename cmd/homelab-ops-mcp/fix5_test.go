package main

import (
	"bytes"
	"encoding/json"
	"github.com/WilliamLi0623/codex-homelab/internal/opsmcp"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestFix5ExecutableMixedStream(t *testing.T) {
	configureEnv(t, "https://example.invalid")
	binary := filepath.Join(t.TempDir(), "homelab-ops-mcp")
	if b, e := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); e != nil {
		t.Fatalf("build: %v %s", e, b)
	}
	fake := filepath.Join(t.TempDir(), "ssh")
	t.Setenv("HOMELAB_OPS_MCP_SSH_BINARY", fake)
	req := opsmcp.StartRunRequest{Host: "pve-node", Harness: opsmcp.HarnessCodex, Repo: "/work/example", BaseRef: "main", ObjectiveFile: "objective.md", CardID: "c1", IdempotencyKey: "c1:start"}
	id := opsmcp.RunIdentity(req)
	pin, _ := json.Marshal(req)
	if e := os.WriteFile(os.Getenv("HOMELAB_OPS_MCP_STATE_PATH")+".run-"+id, pin, 0600); e != nil {
		t.Fatal(e)
	}
	args, _ := json.Marshal(map[string]any{"run_id": id, "lines": 200})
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
			if e := os.WriteFile(fake, []byte("#!/bin/sh\ncat <<'LOG'\n"+text+"\nLOG\n"), 0700); e != nil {
				t.Fatal(e)
			}
			if e := os.WriteFile(os.Getenv("HOMELAB_OPS_MCP_AUDIT_PATH"), nil, 0600); e != nil {
				t.Fatal(e)
			}
			cmd := exec.Command(binary)
			cmd.Stdin = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"tail_run","arguments":` + string(args) + "}}\n")
			out, e := cmd.CombinedOutput()
			if e != nil {
				t.Fatalf("execute: %v %s", e, out)
			}
			audit, e := os.ReadFile(os.Getenv("HOMELAB_OPS_MCP_AUDIT_PATH"))
			if e != nil {
				t.Fatal(e)
			}
			if bytes.Count(bytes.TrimSpace(audit), []byte("\n")) != 0 || len(bytes.TrimSpace(audit)) == 0 {
				t.Fatal("tail call did not produce exactly one audit event")
			}
			if !bytes.Contains(out, []byte("untrusted")) {
				t.Fatal("missing untrusted tail label")
			}
			for _, hidden := range []string{"inert-hidden-value", "inert-fifth-labelled-value", "more hidden", "987654321"} {
				if bytes.Contains(out, []byte(hidden)) || bytes.Contains(audit, []byte(hidden)) {
					t.Errorf("leaked %s: %s", hidden, out)
				}
			}
			if !bytes.Contains(out, []byte("visible")) || bytes.Contains(out, []byte(`"isError":true`)) {
				t.Errorf("not safe success: %s", out)
			}
			if name == "exact-mixed-record-regression" && (!strings.Contains(string(out), "visible-before") || !strings.Contains(string(out), "visible-after")) {
				t.Error("lost mixed-record neighbours")
			}
			if (name == "log" || name == "mixed" || name == "mixed-record-escaped-key" || name == "log-prefixed" || name == "quoted-log" || name == "escaped-malformed" || name == "hex-malformed") && !bytes.Contains(out, []byte("after visible")) {
				t.Errorf("lost following neighbour: %s", out)
			}
		})
	}
}
