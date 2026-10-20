package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"github.com/WilliamLi0623/codex-homelab/internal/runcontract"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WilliamLi0623/codex-homelab/internal/opsmcp"
)

func TestFix2CompiledExecutableWithholdsHarnessCredentials(t *testing.T) {
	configureEnv(t, "https://example.invalid")
	binary := filepath.Join(t.TempDir(), "homelab-ops-mcp")
	build := exec.Command("go", "build", "-o", binary, ".")
	if b, e := build.CombinedOutput(); e != nil {
		t.Fatalf("build: %v %s", e, b)
	}
	fake := filepath.Join(t.TempDir(), "ssh")
	inert := "inert-harness-credential"
	script := "#!/bin/sh\nprintf '%s\\n' 'Authorization: Bearer " + inert + "' 'Authorization: Basic " + inert + "' 'token=" + inert + "' 'OPENAI_API_KEY=" + inert + "'\n"
	if e := os.WriteFile(fake, []byte(script), 0700); e != nil {
		t.Fatal(e)
	}
	t.Setenv("HOMELAB_OPS_MCP_SSH_BINARY", fake)
	req := opsmcp.StartRunRequest{Budget: runcontract.Budget{RuntimeSeconds: 60, FileSizeBytes: 1048576}, WorkerID: 3000, ObjectiveSHA256: strings.Repeat("a", 64), Host: "pve-node", Harness: opsmcp.HarnessCodex, Repo: "/work/example", BaseRef: strings.Repeat("a", 40), ObjectiveFile: "objective.md", CardID: "c1", IdempotencyKey: "c1:attempt:1:start"}
	id := opsmcp.RunIdentity(req)
	b, _ := json.Marshal(req)
	if e := os.WriteFile(os.Getenv("HOMELAB_OPS_MCP_STATE_PATH")+".run-"+id, b, 0600); e != nil {
		t.Fatal(e)
	}
	args, _ := json.Marshal(map[string]any{"run_id": id, "lines": 20})
	input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"tail_run","arguments":` + string(args) + "}}\n"
	cmd := exec.Command(binary)
	cmd.Stdin = strings.NewReader(input)
	out, e := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(e, &exit) || exit.ExitCode() != opsmcp.ExitOutcomeUncertain {
		t.Fatalf("incompatible tail must fail closed: %v %s", e, out)
	}
	audit, e := os.ReadFile(os.Getenv("HOMELAB_OPS_MCP_AUDIT_PATH"))
	if e != nil {
		t.Fatal(e)
	}
	if bytes.Contains(out, []byte(inert)) || bytes.Contains(audit, []byte(inert)) {
		t.Fatalf("credential exposed: %s", out)
	}
	if bytes.Contains(out, []byte("events")) || !bytes.Contains(out, []byte(`"isError":true`)) || !bytes.Contains(out, []byte("outcome_uncertain")) {
		t.Fatalf("not a protected contract error: %s", out)
	}
	if bytes.Count(audit, []byte("\n")) != 1 || !bytes.Contains(audit, []byte(id)) {
		t.Fatalf("audit: %s", audit)
	}
	// The actual executable must expose the typed unsupported contract refusal.
	start, _ := json.Marshal(map[string]any{"worker_id": req.WorkerID, "objective_sha256": req.ObjectiveSHA256, "host": req.Host, "harness": req.Harness, "repo": req.Repo, "base_ref": req.BaseRef, "objective_file": req.ObjectiveFile, "card_id": req.CardID, "idempotency_key": req.IdempotencyKey})
	cmd = exec.Command(binary)
	cmd.Stdin = strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"start_run","arguments":` + string(start) + "}}\n")
	out, e = cmd.CombinedOutput()
	if e != nil || !bytes.Contains(out, []byte("unsupported_run_contract")) {
		t.Fatalf("start refusal: %v %s", e, out)
	}
}
