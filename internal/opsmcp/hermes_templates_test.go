package opsmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/execenv"
	"github.com/WilliamLi0623/agent-homelab/internal/opsmcp/testfixture"
)

var hermesProfiles = []string{"shared", "planner", "scheduler", "runner", "vm101-runner"}

// Pin the simple launcher scalars without adding a Go YAML dependency. Python
// separately parses the full closed YAML structure and all tool allowlists.
func TestHermesTemplateLauncherEntries(t *testing.T) {
	t.Parallel()
	for _, profile := range hermesProfiles {
		path := "../../deploy/hermes/mcp.example.yaml"
		if profile != "shared" {
			path = "../../deploy/hermes/profiles/" + profile + "/config.example.yaml"
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range []string{
			"    command: /usr/bin/sudo\n",
			"    args: [\"-n\", \"/usr/local/libexec/homelab-ops-launch\"]\n",
			"    env: {}\n",
		} {
			if strings.Count(string(data), line) != 1 {
				t.Fatal("template launcher entry differs")
			}
		}
		if bytes.Contains(data, []byte("HOMELAB_OPS_MCP_")) {
			t.Fatal("profile carries an ops binding")
		}
	}
}

func hermesBindings(dir, ssh string) map[string]string {
	return map[string]string{
		"HOMELAB_OPS_MCP_PVE_BASE_URL":        "https://pve-node.example.invalid:8006",
		"HOMELAB_OPS_MCP_PVE_NODE":            "pve-node",
		"HOMELAB_OPS_MCP_PVE_TOKEN":           "synthetic-w8-secret",
		"HOMELAB_OPS_MCP_SSH_HOSTS":           "worker.example.invalid,vm101.example.invalid",
		"HOMELAB_OPS_MCP_VM101_HOST":          "vm101.example.invalid",
		"HOMELAB_OPS_MCP_MAX_WORKERS":         "2",
		"HOMELAB_OPS_MCP_RUN_RUNTIME_SECONDS": "60",
		"HOMELAB_OPS_MCP_RUN_FILE_SIZE_BYTES": "1048576",
		"HOMELAB_OPS_MCP_MAX_LARGE":           "1",
		"HOMELAB_OPS_MCP_STATE_PATH":          filepath.Join(dir, "journal.json"),
		"HOMELAB_OPS_MCP_CLIENT_GENERATION":   "1",
		"HOMELAB_OPS_MCP_AUDIT_PATH":          filepath.Join(dir, "audit.ndjson"),
		"HOMELAB_OPS_MCP_SSH_BINARY":          ssh,
	}
}

func TestHermesOpsEnvReachesActualLoadConfig(t *testing.T) {
	t.Parallel()
	values := hermesBindings(t.TempDir(), "/usr/bin/ssh")
	for k, v := range testfixture.TrustFiles(t, "worker.example.invalid") {
		values[k] = v
	}
	env, err := validateHermesOpsEnv(t, values)
	if err != nil {
		t.Fatal("valid ops.env refused")
	}
	cfg, err := LoadConfig(env)
	if err != nil {
		t.Fatalf("ops.env does not reach actual LoadConfig: %v", err)
	}
	if cfg.Limits.VM101MaxRuns != 0 {
		t.Fatal("VM101 must remain disabled")
	}
	for key, value := range env {
		delete(env, key)
		_, err := LoadConfig(env)
		env[key] = value
		if !errors.Is(err, ErrInvalidArguments) {
			t.Fatalf("missing %s accepted", key)
		}
		if strings.Contains(err.Error(), cfg.Token) {
			t.Fatal("configuration error exposed synthetic secret")
		}
	}
}

// The real Python CLI emits only a fixed verdict. After success, parse the same
// synthetic bytes with the Go launcher parser and construct the ops input map.
// No resolved values cross stdout, and no test-only renderer remains.
func validateHermesOpsEnv(t *testing.T, values map[string]string) (map[string]string, error) {
	t.Helper()
	bundle := map[string]string{
		"HOMELAB_OPS_LAUNCH_USER":   "homelab-ops",
		"HOMELAB_OPS_LAUNCH_BINARY": "/usr/local/libexec/homelab-ops-mcp",
		"HOMELAB_OPS_LAUNCH_TMPDIR": "/var/lib/homelab-ops/tmp",
	}
	for k, v := range values {
		bundle[k] = v
	}
	var names []string
	for k := range bundle {
		names = append(names, k)
	}
	sort.Strings(names)
	var data strings.Builder
	for _, k := range names {
		data.WriteString(k + "=" + bundle[k] + "\n")
	}
	path := filepath.Join(t.TempDir(), "ops.env")
	if err := os.WriteFile(path, []byte(data.String()), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("python3", "-B", "../../tests/profiles/validate_ops_env.py", path)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if stderr.Len() != 0 {
		t.Fatal("validator emitted unexpected diagnostics")
	}
	if err != nil {
		if stdout.String() != "ops.env: refused parser\n" && stdout.String() != "ops.env: refused values\n" {
			t.Fatal("validator refusal was not a fixed category")
		}
		return nil, err
	}
	if stdout.String() != "ops.env: ok\n" {
		t.Fatal("validator success was not value-free")
	}
	parsed, err := execenv.ParseEnv([]byte(data.String()), names)
	if err != nil {
		t.Fatal("Python-accepted ops.env refused by Go parser")
	}
	env := map[string]string{"HOMELAB_OPS_MCP_VM101_MAX_RUNS": "0"}
	for k, v := range parsed {
		if strings.HasPrefix(k, "HOMELAB_OPS_MCP_") {
			env[k] = v
		}
	}
	return env, nil
}

func TestHermesOpsEnvTransportsAndSharedState(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := InitializeJournal(filepath.Join(dir, "journal.json")); err != nil {
		t.Fatal(err)
	}
	sshPath := filepath.Join(dir, "fake-ssh")
	marker := filepath.Join(dir, "ssh-calls")
	// No socket, host or credential is used. Fail if SSH receives ambient secrets
	// or loses the direct host and fixed config/verification flags.
	script := "#!/bin/sh\n[ \"$1\" = '-F' ] && [ \"$2\" = '" + os.DevNull + "' ] || exit 9\n" +
		"[ -z \"${HOMELAB_OPS_MCP_PVE_TOKEN+x}\" ] || exit 10\n" +
		"case \" $* \" in *' StrictHostKeyChecking=yes '*) ;; *) exit 11;; esac\n" +
		"case \" $* \" in *' -- worker.example.invalid '*) ;; *) exit 12;; esac\n" +
		"printf 'observation\\n' >> " + remoteQuote(marker) + "\n" +
		"printf 'synthetic-w8-secret' >&2\nexit 1\n"
	if err := os.WriteFile(sshPath, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	values := hermesBindings(dir, sshPath)
	for k, v := range testfixture.TrustFiles(t, "worker.example.invalid") {
		values[k] = v
	}
	env, err := validateHermesOpsEnv(t, values)
	if err != nil {
		t.Fatal("valid ops.env refused")
	}
	httpCalls := 0
	for _, profile := range hermesProfiles {
		cfg, err := LoadConfig(env)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.StatePath != filepath.Join(dir, "journal.json") || cfg.AuditPath != filepath.Join(dir, "audit.ndjson") {
			t.Fatal("profiles do not share one state/audit root")
		}
		client := &http.Client{Transport: n01RoundTripper(func(r *http.Request) (*http.Response, error) {
			httpCalls++
			if r.URL.String() != "https://pve-node.example.invalid:8006/api2/json/cluster/resources?type=vm" || strings.Count(r.URL.Path, "/api2/json") != 1 || r.Header.Get("Authorization") != cfg.Token {
				t.Fatal("wrong HTTP endpoint or credential wiring")
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"data":[]}`)), Request: r}, nil
		})}
		pve := NewProxmoxHTTP(ProxmoxHTTPConfig{BaseURL: cfg.PVEBaseURL, Node: cfg.PVENode, Pool: cfg.Pool, Token: cfg.Token, Client: client})
		ssh, err := newFixtureSSHExecutor(t, cfg)
		if err != nil {
			t.Fatal(err)
		}
		audit, err := os.OpenFile(cfg.AuditPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		s := NewServer(pve, ssh, cfg, NewAuditLogger(audit))
		if _, err := s.CallTool(context.Background(), "list_workers", nil); err != nil {
			t.Fatal(err)
		}
		// A synthetic, already-pinned read request is visible across all profiles.
		// It is not a start bypass or authority to settle a run.
		r := StartRunRequest{Budget: testBudget(), WorkerID: 3000, ObjectiveSHA256: strings.Repeat("b", 64), Host: "worker.example.invalid", Harness: HarnessCodex, Repo: "/work/example", BaseRef: strings.Repeat("a", 40), ObjectiveFile: "objective.md", CardID: "w8", IdempotencyKey: "w8:attempt:1:start"}
		if profile == "shared" {
			if err := ssh.pin(r); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := ssh.getRun(context.Background(), runIdentity(r)); !errors.Is(err, ErrOutcomeUncertain) {
			t.Fatal("fake SSH failure was not sanitized")
		}
		if _, err := s.StartRun(context.Background(), r); !errors.Is(err, ErrOutcomeUncertain) {
			t.Fatal("X2 missing create receipt was not refused")
		}
		if len(recoveryJournal(t, cfg.StatePath).Operations) != 0 {
			t.Fatal("refused start wrote an intent")
		}
		if _, err := s.CallTool(context.Background(), cfg.Token, nil); !errors.Is(err, ErrInvalidArguments) {
			t.Fatal("secret-bearing tool name was not refused")
		}
		if err := audit.Close(); err != nil {
			t.Fatal(err)
		}
	}
	calls, err := os.ReadFile(marker)
	if err != nil || strings.Count(string(calls), "observation\n") != len(hermesProfiles) || httpCalls != len(hermesProfiles) {
		t.Fatal("unexpected transport launch count")
	}
	audit, err := os.ReadFile(filepath.Join(dir, "audit.ndjson"))
	if err != nil || bytes.Contains(audit, []byte("synthetic-w8-secret")) || bytes.Count(audit, []byte("\n")) != 2*len(hermesProfiles) {
		t.Fatal("shared audit missing records or exposed a synthetic secret")
	}
	// Distinct server instances must read the same durable UNKNOWN intent. A
	// profile switch cannot make it disappear and issue another create.
	req := CreateWorkerRequest{Profile: ProfileStandard, CardID: "w8", IdempotencyKey: "w8:attempt:1:create"}
	params, _ := json.Marshal(req)
	for _, profile := range hermesProfiles {
		cfg, err := LoadConfig(env)
		if err != nil {
			t.Fatal(err)
		}
		// Nil transports intentionally panic if the shared intent is bypassed.
		s := NewServer(nil, nil, cfg, nil)
		if profile == "shared" {
			unlock, err := s.lock()
			if err != nil {
				t.Fatal(err)
			}
			err = s.submit(&operation{Kind: "create_worker", Card: "w8", Key: "w8:attempt:1:create", Params: params, VMID: 3000, Profile: ProfileStandard})
			unlock()
			if err != nil {
				t.Fatal(err)
			}
		}
		if _, err := s.CreateWorker(context.Background(), req); !errors.Is(err, ErrOutcomeUncertain) {
			t.Fatal("profile did not retain the shared UNKNOWN intent")
		}
	}
}

func TestHermesConfigRefusalBeforeLaunch(t *testing.T) {
	t.Parallel()
	for _, mutation := range []string{"missing", "unused", "state", "audit", "url", "secret"} {
		t.Run(mutation, func(t *testing.T) {
			env := hermesBindings(t.TempDir(), "/usr/bin/ssh")
			for k, v := range testfixture.TrustFiles(t, "worker.example.invalid") {
				env[k] = v
			}
			switch mutation {
			case "missing":
				delete(env, "HOMELAB_OPS_MCP_PVE_TOKEN")
			case "unused":
				env["PROXMOX_SSH_TARGET"] = "synthetic-w8-secret"
			case "state":
				env["HOMELAB_OPS_MCP_STATE_PATH"] = "/srv/private/other/journal.json"
			case "audit":
				env["HOMELAB_OPS_MCP_AUDIT_PATH"] = "/srv/private/other/audit.ndjson"
			case "url":
				env["HOMELAB_OPS_MCP_PVE_BASE_URL"] += "/api2/json"
			case "secret":
				env["synthetic-w8-secret"] = "synthetic-w8-secret"
			}
			if configs, err := validateHermesOpsEnv(t, env); err == nil || configs != nil {
				t.Fatal("invalid bundle crossed the offline validation boundary")
			}
		})
	}
}
