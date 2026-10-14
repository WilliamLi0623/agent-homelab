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

func TestFix6ExecutableClosedEvents(t *testing.T) {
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
	event := `{"type":"status","run_id":"` + id + `","attempt":1,"state":"running","byte_count":321,"line_count":12,"timestamp":"2026-10-14T00:00:00Z","outcome_uncertain":false,"truncated":false,"message":"inert-hidden-value"}`
	logs := `INFO "\u0070assword": \n{"a":"inert-first", "b":"inert-second"}; safe=visible` + "\npassword:\u00a0{\nvalue: inert-second\n}\n" + `{"safe":"visible-before"}` + "\nINFO\n" + `{"\u0070assword":[{"v":"inert-fifth-labelled-value"}],"safe":"visible-after"}` + "\nAuthorization: Bearer inert-hidden-value\n" + `{"api\\x5fkey":{"a":"inert-hidden-value"}}` + "\n" + strings.Repeat("x", 5000) + "\n" + `{"message":"{\"password\":\"inert-hidden-value\"}"}` + "\n" + `inert-con\\nfigured-token` + "\npassword: \v{\nvalue: inert-second\n" + `"api\u005fkey": \u0020{invalid: ["inert-hidden-value"`
	tests := []struct {
		name, text string
		count      int
		truncated  bool
	}{
		{"raw", logs, 0, false}, {"unknown-fields", event, 1, false},
		{"unknown-type", strings.Replace(event, `"status"`, `"inert-hidden-value"`, 1), 0, false},
		{"bad-enum", strings.Replace(event, `"running"`, `"password=inert-hidden-value"`, 1), 0, false},
		{"bad-count", strings.Replace(event, `"byte_count":321`, `"byte_count":"inert-hidden-value"`, 1), 0, false},
		{"numeric-enum", strings.Replace(event, `"type":"status"`, `"type":5`, 1), 0, false},
		{"numeric-state", strings.Replace(event, `"state":"running"`, `"state":5`, 1), 0, false},
		{"bad-time", strings.Replace(event, `2026-10-14T00:00:00Z`, `inert-hidden-value`, 1), 0, false},
		{"foreign-id", strings.Replace(event, id, "r-foreign", 1), 0, false},
		{"bad-exit", strings.Replace(event, `"attempt":1`, `"exit_status":"inert-hidden-value","attempt":1`, 1), 0, false},
		{"bad-flag", strings.Replace(event, `"truncated":false`, `"truncated":"inert-hidden-value"`, 1), 0, false},
		{"duplicate", strings.Replace(event, `"attempt":1`, `"attempt":1,"attempt":2`, 1), 0, false},
		{"worker-truncation", strings.Replace(event, `"truncated":false`, `"truncated":true`, 1), 1, true},
		{"suffix", logs + "\n" + event + "\n" + event + "\n" + event, 2, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if e := os.WriteFile(fake, []byte("#!/bin/sh\ncat <<'LOG'\n"+tc.text+"\nLOG\n"), 0700); e != nil {
				t.Fatal(e)
			}
			if e := os.WriteFile(os.Getenv("HOMELAB_OPS_MCP_AUDIT_PATH"), nil, 0600); e != nil {
				t.Fatal(e)
			}
			args, _ := json.Marshal(map[string]any{"run_id": id, "lines": 2})
			cmd := exec.Command(binary)
			cmd.Stdin = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"tail_run","arguments":` + string(args) + "}}\n")
			out, e := cmd.CombinedOutput()
			if e != nil {
				t.Fatalf("execute: %v %s", e, out)
			}
			var reply struct {
				Result struct {
					IsError bool `json:"isError"`
					Content []struct {
						Text string `json:"text"`
					} `json:"content"`
				} `json:"result"`
			}
			if json.Unmarshal(out, &reply) != nil || reply.Result.IsError || len(reply.Result.Content) != 1 {
				t.Fatalf("invalid success: %s", out)
			}
			var fields map[string]json.RawMessage
			if json.Unmarshal([]byte(reply.Result.Content[0].Text), &fields) != nil {
				t.Fatal("invalid payload")
			}
			for k := range fields {
				if k != "run_id" && k != "events" && k != "event_count" && k != "truncated" {
					t.Errorf("unexpected field %s", k)
				}
			}
			var events []map[string]any
			var count int
			var truncated bool
			json.Unmarshal(fields["events"], &events)
			json.Unmarshal(fields["event_count"], &count)
			json.Unmarshal(fields["truncated"], &truncated)
			if len(events) != tc.count || count != tc.count || truncated != tc.truncated {
				t.Errorf("incorrect counts: %s", out)
			}
			allowed := map[string]bool{"type": true, "run_id": true, "attempt": true, "state": true, "exit_status": true, "byte_count": true, "line_count": true, "timestamp": true, "outcome_uncertain": true, "truncated": true}
			for _, event := range events {
				for k := range event {
					if !allowed[k] {
						t.Errorf("unknown field %s", k)
					}
				}
				if event["byte_count"] != float64(321) || event["line_count"] != float64(12) {
					t.Error("incorrect worker counts")
				}
			}
			audit, e := os.ReadFile(os.Getenv("HOMELAB_OPS_MCP_AUDIT_PATH"))
			if e != nil {
				t.Fatal(e)
			}
			if bytes.Count(audit, []byte("\n")) != 1 {
				t.Error("expected one audit")
			}
			for _, hidden := range []string{"inert-", "visible", "password", "Authorization"} {
				if bytes.Contains(out, []byte(hidden)) || bytes.Contains(audit, []byte(hidden)) {
					t.Errorf("worker text exposed: %s", hidden)
				}
			}
		})
	}
}
