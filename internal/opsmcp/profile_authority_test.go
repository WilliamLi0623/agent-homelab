package opsmcp

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// Read the checked-in literal include list, not a second hand-maintained tool
// list. This deliberately accepts only its current quoted block-list format;
// template shape/duplicate YAML keys are also checked by tests/profiles.
func profileIncludedTools(t *testing.T, profile string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "deploy", "hermes", "profiles", profile, "config.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var tools []string
	inList, seen, closed := false, false, false
	for _, line := range strings.Split(string(data), "\n") {
		if line == "      include:" {
			if seen {
				t.Fatal("duplicate include list")
			}
			inList, seen = true, true
			continue
		}
		if !inList {
			continue
		}
		if line == "      exclude: []" {
			inList, closed = false, true
			continue
		}
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if !strings.HasPrefix(line, "        - ") {
			t.Fatalf("unsupported include list format in %s", profile)
		}
		name, err := strconv.Unquote(strings.TrimPrefix(line, "        - "))
		if err != nil || !identifier.MatchString(name) || contains(tools, name) {
			t.Fatalf("include must contain unique literal tool names in %s", profile)
		}
		tools = append(tools, name)
	}
	if !closed || len(tools) == 0 {
		t.Fatalf("missing or unclosed include list in %s", profile)
	}
	return tools
}

type profileSSH struct {
	*fakeSSH
	exports int
}

func (f *profileSSH) CollectRun(ctx context.Context, id, key string) (CollectResult, error) {
	f.exports++
	return f.fakeSSH.CollectRun(ctx, id, key)
}

func TestW4ProfileToolsDoNotWriteBackends(t *testing.T) {
	t.Parallel()
	arguments := map[string]string{
		"list_workers":     `{}`,
		"get_worker":       `{"vmid":3000}`,
		"get_run":          `{"run_id":"run-1"}`,
		"tail_run":         `{"run_id":"run-1","lines":10}`,
		"retain_run":       `{"run_id":"run-1","card_id":"c1","idempotency_key":"c1:attempt:1:collect"}`,
		"collect_run":      `{"run_id":"run-1","card_id":"c1","idempotency_key":"c1:attempt:1:collect"}`,
		"reconcile_run":    `{"card_id":"c1","idempotency_key":"c1:attempt:1:create"}`,
		"reconcile_worker": `{"card_id":"c1","idempotency_key":"c1:attempt:1:create"}`,
	}
	definitions := map[string]ToolDefinition{}
	for _, tool := range ToolTable() {
		definitions[tool.Name] = tool
	}
	for _, profile := range []string{"planner", "scheduler"} {
		for _, name := range profileIncludedTools(t, profile) {
			t.Run(profile+"/"+name, func(t *testing.T) {
				definition, ok := definitions[name]
				if !ok || !definition.Annotations.ReadOnlyHint {
					t.Errorf("%s exposes a tool without the read-only contract: %s", profile, name)
				}
				args, ok := arguments[name]
				if !ok {
					t.Fatalf("new reachable tool %s needs a backend-write probe", name)
				}
				cfg := testConfig(t)
				f := &lxcPlatform{t: t, taskStatus: "stopped", taskExit: "OK", readFail: "clone"}
				s := lxcServer(t, f, cfg)
				if _, err := s.CreateWorker(context.Background(), lxcRequest()); !errors.Is(err, ErrOutcomeUncertain) {
					t.Fatalf("expected UNKNOWN after clone: %v", err)
				}
				if !reflect.DeepEqual(f.writes, []string{"clone"}) {
					t.Fatalf("setup writes = %v", f.writes)
				}
				f.readFail = ""
				s = lxcServer(t, f, cfg) // Reload the actual persisted original receipt.
				ssh := &profileSSH{fakeSSH: newFakeSSH()}
				s.ssh = ssh
				// Project the real profile's reachable tools onto the real dispatcher.
				// Some reads refuse incomplete evidence; none may advance creation.
				_, _ = s.CallTool(context.Background(), name, json.RawMessage(args))
				if !reflect.DeepEqual(f.writes, []string{"clone"}) || ssh.startCalls != 0 || len(ssh.cancelCalls) != 0 || ssh.exports != 0 {
					t.Fatalf("%s/%s wrote to a backend: HTTP=%v SSH start=%d cancel=%d export=%d",
						profile, name, f.writes, ssh.startCalls, len(ssh.cancelCalls), ssh.exports)
				}
			})
		}
	}
}

func TestW4RunnerProfileContinuesOriginalCreate(t *testing.T) {
	t.Parallel()
	if !contains(profileIncludedTools(t, "runner"), "reconcile_worker") {
		t.Fatal("runner must retain worker continuation authority")
	}
	cfg := testConfig(t)
	f := &lxcPlatform{t: t, taskStatus: "stopped", taskExit: "OK", readFail: "clone"}
	s := lxcServer(t, f, cfg)
	if _, err := s.CreateWorker(context.Background(), lxcRequest()); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal(err)
	}
	f.readFail = ""
	s = lxcServer(t, f, cfg)
	for i := 0; i < 2; i++ {
		_, err := s.CallTool(context.Background(), "reconcile_worker", json.RawMessage(`{"card_id":"c1","idempotency_key":"c1:attempt:1:create"}`))
		if err != nil || !reflect.DeepEqual(f.writes, []string{"clone", "config", "boot"}) {
			t.Fatalf("runner continuation must submit each step once: %v %v", err, f.writes)
		}
	}
}

func TestW4ProfileSuccessfulReadsDoNotWriteBackends(t *testing.T) {
	t.Parallel()
	// Exercise successful reads and custody refusal for collect_run: a missing run
	// alone would not detect accidental use of the SSH export method.
	for _, profile := range []string{"planner", "scheduler"} {
		for _, name := range profileIncludedTools(t, profile) {
			t.Run(profile+"/"+name, func(t *testing.T) {
				f := &lxcPlatform{t: t, taskStatus: "stopped", taskExit: "OK"}
				s := lxcServer(t, f, testConfig(t))
				ssh := &profileSSH{fakeSSH: newFakeSSH()}
				s.ssh = ssh
				ctx := context.Background()
				if _, err := s.CreateWorker(ctx, lxcRequest()); err != nil {
					t.Fatal(err)
				}
				run, err := s.StartRun(ctx, StartRunRequest{WorkerID: 3000, Budget: testBudget(),
					Host: "worker-1", Harness: HarnessCodex, Repo: "/work/repo", BaseRef: "main",
					ObjectiveFile: "/work/objective.txt", CardID: "c1", IdempotencyKey: "c1:attempt:1:start",
				})
				if err != nil {
					t.Fatal(err)
				}
				run.Status = RunStatusDone
				ssh.runs[run.RunID] = run
				ssh.startCalls = 0
				args := map[string]any{}
				switch name {
				case "list_workers":
				case "get_worker":
					args["vmid"] = 3000
				case "get_run", "tail_run", "collect_run":
					args["run_id"] = run.RunID
					if name == "collect_run" {
						args["card_id"], args["idempotency_key"] = "c1", "c1:attempt:1:collect"
					}
				case "reconcile_run":
					args["card_id"], args["idempotency_key"] = "c1", "c1:attempt:1:start"
				default:
					t.Fatalf("new reachable tool %s needs a successful-read probe", name)
				}
				raw, err := json.Marshal(args)
				if err != nil {
					t.Fatal(err)
				}
				_, err = s.CallTool(ctx, name, raw)
				if name == "collect_run" {
					if err == nil {
						t.Fatal("metadata-only collect accepted")
					}
				} else if err != nil {
					t.Fatalf("expected successful read: %v", err)
				}
				if !reflect.DeepEqual(f.writes, []string{"clone", "config", "boot"}) ||
					ssh.startCalls != 0 || len(ssh.cancelCalls) != 0 || ssh.exports != 0 {
					t.Fatalf("successful %s/%s wrote to a backend", profile, name)
				}
			})
		}
	}
}
