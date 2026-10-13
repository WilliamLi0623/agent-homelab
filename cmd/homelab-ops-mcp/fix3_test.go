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

func TestFix3ExecutableStructuralTail(t *testing.T) {
	configureEnv(t, "https://example.invalid")
	binary := filepath.Join(t.TempDir(), "homelab-ops-mcp")
	if b, e := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); e != nil {
		t.Fatalf("build: %v %s", e, b)
	}
	fake := filepath.Join(t.TempDir(), "ssh")
	script := `#!/bin/sh
cat <<'LOG'
{"api_key":"inert-hidden-value","nested":[{"password":"inert-hidden-value"}],"safe":"visible"}
Authorization: Bearer inert-hidden-value
'inert'='visible'
inert-env
-secret
@BEGIN@ OPENSSH PRIVATE KEY-----
inert-hidden-value
-----END OPENSSH PRIVATE KEY-----
@BEGIN@ RSA PRIVATE KEY-----
inert-truncated-body
LOG
`
	// Synthetic markers are assembled; the fixture contains no actual key.
	script = strings.ReplaceAll(script, "@BEGIN@", "-----"+"BEGIN")
	if err := os.WriteFile(fake, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOMELAB_OPS_MCP_SSH_BINARY", fake)
	t.Setenv("EXAMPLE_API_KEY", "inert-env-secret")
	req := opsmcp.StartRunRequest{Host: "pve-node", Harness: opsmcp.HarnessCodex, Repo: "/work/example", BaseRef: "main", ObjectiveFile: "objective.md", CardID: "c1", IdempotencyKey: "c1:start"}
	id := opsmcp.RunIdentity(req)
	pin, _ := json.Marshal(req)
	if err := os.WriteFile(os.Getenv("HOMELAB_OPS_MCP_STATE_PATH")+".run-"+id, pin, 0600); err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]any{"run_id": id, "lines": 200})
	cmd := exec.Command(binary)
	cmd.Stdin = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"tail_run","arguments":` + string(args) + "}}\n")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("execute: %v %s", err, out)
	}
	audit, err := os.ReadFile(os.Getenv("HOMELAB_OPS_MCP_AUDIT_PATH"))
	if err != nil {
		t.Fatal(err)
	}
	for _, fragment := range []string{"inert-hidden-value", "inert-truncated-body", "inert-env", "PRIVATE KEY"} {
		if bytes.Contains(append(append([]byte(nil), out...), audit...), []byte(fragment)) {
			t.Fatalf("secret exposed: %s", out)
		}
	}
	if !bytes.Contains(out, []byte("visible")) || !bytes.Contains(out, []byte("untrusted")) || bytes.Contains(out, []byte(`"isError":true`)) {
		t.Fatalf("not a sanitised success: %s", out)
	}
}
