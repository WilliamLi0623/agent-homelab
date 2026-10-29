package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"github.com/WilliamLi0623/agent-homelab/internal/opsmcp"
	"github.com/WilliamLi0623/agent-homelab/internal/runcontract"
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
	req := opsmcp.StartRunRequest{Budget: runcontract.Budget{RuntimeSeconds: 60, FileSizeBytes: 1048576}, WorkerID: 3000, ObjectiveSHA256: strings.Repeat("a", 64), Host: "pve-node", Harness: opsmcp.HarnessCodex, Repo: "/work/example", BaseRef: strings.Repeat("a", 40), ObjectiveFile: "objective.md", CardID: "c1", IdempotencyKey: "c1:attempt:1:start"}
	id := opsmcp.RunIdentity(req)
	pin, _ := json.Marshal(req)
	if e := os.WriteFile(os.Getenv("HOMELAB_OPS_MCP_STATE_PATH")+".run-"+id, pin, 0600); e != nil {
		t.Fatal(e)
	}
	event := `{"type":"status","run_id":"` + id + `","attempt":1,"state":"running","byte_count":321,"line_count":12,"timestamp":"2026-10-14T00:00:00Z","outcome_uncertain":false,"truncated":false,"message":"inert-hidden-value"}`
	logs := `INFO "\u0070assword": \n{"a":"inert-first", "b":"inert-second"}; safe=visible` + "\npassword:\u00a0{\nvalue: inert-second\n}\n" + `{"safe":"visible-before"}` + "\nINFO\n" + `{"\u0070assword":[{"v":"inert-fifth-labelled-value"}],"safe":"visible-after"}` + "\nAuthorization: Bearer inert-hidden-value\n" + `{"api\\x5fkey":{"a":"inert-hidden-value"}}` + "\n" + strings.Repeat("x", 5000) + "\n" + `{"message":"{\"password\":\"inert-hidden-value\"}"}` + "\n" + `inert-con\\nfigured-token` + "\npassword: \v{\nvalue: inert-second\n" + `"api\u005fkey": \u0020{invalid: ["inert-hidden-value"`
	tests := []struct {
		name, text      string
		supportedNative bool
	}{
		{"raw", logs, false}, {"unknown-fields", event, false},
		{"unknown-type", strings.Replace(event, `"status"`, `"inert-hidden-value"`, 1), false},
		{"bad-enum", strings.Replace(event, `"running"`, `"password=inert-hidden-value"`, 1), false},
		{"bad-count", strings.Replace(event, `"byte_count":321`, `"byte_count":"inert-hidden-value"`, 1), false},
		{"numeric-enum", strings.Replace(event, `"type":"status"`, `"type":5`, 1), false},
		{"numeric-state", strings.Replace(event, `"state":"running"`, `"state":5`, 1), false},
		{"bad-time", strings.Replace(event, `2026-10-14T00:00:00Z`, `inert-hidden-value`, 1), false},
		{"foreign-id", strings.Replace(event, id, "r-foreign", 1), false},
		{"bad-exit", strings.Replace(event, `"attempt":1`, `"exit_status":"inert-hidden-value","attempt":1`, 1), false},
		{"bad-flag", strings.Replace(event, `"truncated":false`, `"truncated":"inert-hidden-value"`, 1), false},
		{"duplicate", strings.Replace(event, `"attempt":1`, `"attempt":1,"attempt":2`, 1), false},
		{"worker-truncation", strings.Replace(event, `"truncated":false`, `"truncated":true`, 1), false},
		{"suffix", logs + "\n" + event + "\n" + event + "\n" + event, false},
	}
	// Unversioned native P3 has no request/attempt proof and remains refused.
	tests = append(tests, struct {
		name, text      string
		supportedNative bool
	}{
		"native-p3", `{"sequence":1,"time":"2026-10-15T00:00:00Z","kind":"started","run_id":"` + id + `","state":"starting","bytes":0,"lines":0,"truncated":false,"outcome_uncertain":false}`, false,
	})
	t.Run("bound-v1", func(t *testing.T) {
		request := runcontract.Request{Budget: req.Budget, ProtocolVersion: 1, RunID: id, CardID: req.CardID, Attempt: 1, Host: req.Host, WorkerID: req.WorkerID, Worktree: req.Repo, Base: req.BaseRef, ObjectiveFile: req.ObjectiveFile, ObjectiveSHA256: req.ObjectiveSHA256, Harness: string(req.Harness)}
		native := opsmcp.P3EventObservation{ProtocolVersion: 1, RequestHash: request.Hash(), Attempt: 1, Sequence: 1, Time: "2026-10-20T00:00:00Z", Kind: "started", RunID: id, State: "starting"}
		b, _ := json.Marshal(native)
		if err := os.WriteFile(fake, []byte("#!/bin/sh\ncat <<'LOG'\n"+string(b)+"\nLOG\n"), 0700); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(binary)
		cmd.Stdin = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"tail_run","arguments":{"run_id":"` + id + `","lines":2}}}` + "\n")
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		var reply struct {
			Result struct {
				IsError bool `json:"isError"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			}
		}
		if json.Unmarshal(out, &reply) != nil || reply.Result.IsError || len(reply.Result.Content) != 1 {
			t.Fatal("v1 projection failed")
		}
		var tail opsmcp.TailResult
		if json.Unmarshal([]byte(reply.Result.Content[0].Text), &tail) != nil || tail.EventCount != 1 || len(tail.Events) != 1 || tail.Events[0].Sequence != 1 || tail.Events[0].Attempt != 1 || tail.Events[0].RequestHash != request.Hash() || tail.Events[0].NativeKind != "started" {
			t.Fatal("lost native identity")
		}
	})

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
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, e := cmd.Output()
			expected := "outcome_uncertain"
			if tc.supportedNative {
				expected = opsmcp.ErrUnsupportedRunContract.Error()
				if e != nil {
					t.Fatalf("native refusal: %v", e)
				}
			} else {
				var exit *exec.ExitError
				if !errors.As(e, &exit) || exit.ExitCode() != opsmcp.ExitOutcomeUncertain {
					t.Fatalf("malformed contract did not exit uncertain: %v", e)
				}
			}
			var reply struct {
				Result struct {
					IsError bool `json:"isError"`
					Content []struct {
						Text string `json:"text"`
					} `json:"content"`
				} `json:"result"`
			}
			if json.Unmarshal(out, &reply) != nil || !reply.Result.IsError || len(reply.Result.Content) != 1 || reply.Result.Content[0].Text != expected {
				t.Fatalf("invalid contract refusal: %s", out)
			}
			audit, e := os.ReadFile(os.Getenv("HOMELAB_OPS_MCP_AUDIT_PATH"))
			if e != nil {
				t.Fatal(e)
			}
			if bytes.Count(audit, []byte("\n")) != 1 {
				t.Error("expected one audit")
			}
			for _, hidden := range []string{"inert-", "visible", "password", "Authorization"} {
				if bytes.Contains(out, []byte(hidden)) || bytes.Contains(audit, []byte(hidden)) || bytes.Contains(stderr.Bytes(), []byte(hidden)) {
					t.Errorf("worker text exposed: %s", hidden)
				}
			}
		})
	}
}
