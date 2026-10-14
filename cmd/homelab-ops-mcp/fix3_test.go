package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestFix3ExecutableRefusalAudit(t *testing.T) {
	configureEnv(t, "https://example.invalid")
	binary := filepath.Join(t.TempDir(), "homelab-ops-mcp")
	if b, e := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); e != nil {
		t.Fatalf("build: %v %s", e, b)
	}
	cases := []string{
		`{"name":"","arguments":{"password":"inert-dispatch-secret"}}`,
		`{"arguments":{"password":"inert-dispatch-secret"}}`,
		`{"name":"inert-dispatch-secret","arguments":{"password":"inert-dispatch-secret"}}`,
		`"inert-dispatch-secret"`,
		`{"name":5,"arguments":{"password":"inert-dispatch-secret"}}`,
	}
	for _, count := range []int{3, len(cases)} {
		if err := os.WriteFile(os.Getenv("HOMELAB_OPS_MCP_AUDIT_PATH"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		var input strings.Builder
		for _, params := range cases[:count] {
			input.WriteString(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":` + params + "}\n")
		}
		cmd := exec.Command(binary)
		cmd.Stdin = strings.NewReader(input.String())
		out, e := cmd.CombinedOutput()
		if e != nil {
			t.Fatalf("execute: %v %s", e, out)
		}
		audit, e := os.ReadFile(os.Getenv("HOMELAB_OPS_MCP_AUDIT_PATH"))
		if e != nil {
			t.Fatal(e)
		}
		events := bytes.Split(bytes.TrimSpace(audit), []byte("\n"))
		if len(events) != count {
			t.Fatalf("%d calls produced %d events: %s", count, len(events), audit)
		}
		for _, line := range events {
			var event map[string]any
			if json.Unmarshal(line, &event) != nil || event["result"] != "refused" {
				t.Errorf("not a refusal: %s", line)
			}
			if bytes.Contains(line, []byte("inert-dispatch-secret")) || bytes.Contains(line, []byte("arguments")) {
				t.Errorf("unsafe audit: %s", line)
			}
		}
		if bytes.Count(out, []byte("\n")) != count {
			t.Fatalf("missing replies: %s", out)
		}
	}
}
