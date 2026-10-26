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
	"strconv"
	"strings"
	"testing"

	"github.com/WilliamLi0623/codex-homelab/internal/opsmcp/testfixture"
)

var hermesProfiles = []string{"shared", "planner", "scheduler", "runner", "vm101-runner"}

// Read only the templates' deliberately simple env mapping: double-quoted
// string scalars, one per line. The Python CI gate parses the complete YAML
// with its pinned parser and rejects any other structure. No YAML Go dependency.
func hermesTemplateEnvs(t *testing.T) map[string]map[string]string {
	t.Helper()
	out := map[string]map[string]string{}
	for _, profile := range hermesProfiles {
		path := "../../deploy/hermes/mcp.example.yaml"
		if profile != "shared" {
			path = "../../deploy/hermes/profiles/" + profile + "/config.example.yaml"
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		env, inside, found := map[string]string{}, false, false
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(line, "    env:") {
				if found {
					t.Fatal("duplicate template env mapping")
				}
				found, inside = true, true
				continue
			}
			trimmed := strings.TrimSpace(line)
			if !inside || trimmed == "" || strings.HasPrefix(trimmed, "#") {
				continue
			}
			if !strings.HasPrefix(line, "      ") {
				inside = false
				continue
			}
			name, raw, ok := strings.Cut(trimmed, ":")
			raw, _, _ = strings.Cut(raw, " #")
			value, err := strconv.Unquote(strings.TrimSpace(raw))
			if _, exists := env[name]; !ok || err != nil || exists {
				t.Fatal("unsupported template env syntax")
			}
			env[name] = value
		}
		if !found {
			t.Fatal("missing template env mapping")
		}
		out[profile] = env
	}
	return out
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

func TestHermesTemplatesReachActualLoadConfig(t *testing.T) {
	bindings := hermesBindings(t.TempDir(), "/usr/bin/ssh")
	for k, v := range testfixture.TrustFiles(t, "worker.example.invalid") {
		bindings[k] = v
	}
	for profile, template := range hermesTemplateEnvs(t) {
		t.Run(profile, func(t *testing.T) {
			env := map[string]string{}
			for key, value := range template {
				if strings.HasPrefix(value, "${") {
					value = bindings[strings.TrimSuffix(strings.TrimPrefix(value, "${"), "}")]
				}
				env[key] = value
			}
			cfg, err := LoadConfig(env)
			if err != nil {
				t.Fatalf("template does not reach actual LoadConfig: %v", err)
			}
			if cfg.Limits.VM101MaxRuns != 0 {
				t.Fatal("VM101 must remain disabled")
			}
			// Every loader input, including fixed VM101=0, is mandatory.
			for key, value := range env {
				delete(env, key)
				_, err := LoadConfig(env)
				env[key] = value
				if !errors.Is(err, ErrInvalidArguments) {
					t.Fatalf("missing %s was accepted", key)
				}
				if strings.Contains(err.Error(), cfg.Token) {
					t.Fatal("configuration error exposed synthetic secret")
				}
			}
		})
	}
}

// Exercise the SAME offline renderer used by the Python structure/prelaunch
// gate, then the actual Go loader and transports. Python's standard library is
// sufficient here; the full YAML validation separately uses pinned PyYAML.
func renderHermes(t *testing.T, templates, bindings map[string]map[string]string) (map[string]map[string]string, error) {
	t.Helper()
	input, err := json.Marshal(map[string]any{"templates": templates, "bindings": bindings})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("python3", "../../tests/profiles/ops_config.py")
	cmd.Stdin = bytes.NewReader(input)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	if strings.Contains(stderr.String(), "synthetic-w8-secret") {
		t.Fatal("renderer diagnostic exposed synthetic secret")
	}
	if err != nil {
		if stdout.Len() != 0 || stderr.String() != "invalid ops configuration\n" {
			t.Fatal("renderer must refuse without partial output or raw diagnostics")
		}
		return nil, err
	}
	var result map[string]map[string]string
	if json.Unmarshal(stdout.Bytes(), &result) != nil || len(result) != len(hermesProfiles) {
		t.Fatal("invalid rendered bundle")
	}
	return result, nil
}

func TestHermesRenderedConfigTransportsAndSharedState(t *testing.T) {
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
	bindings := map[string]map[string]string{}
	trust := testfixture.TrustFiles(t, "worker.example.invalid")
	for _, profile := range hermesProfiles {
		bindings[profile] = hermesBindings(dir, sshPath)
		for k, v := range trust {
			bindings[profile][k] = v
		}
	}
	rendered, err := renderHermes(t, hermesTemplateEnvs(t), bindings)
	if err != nil {
		t.Fatal("valid template bundle refused")
	}
	httpCalls := 0
	for _, profile := range hermesProfiles {
		cfg, err := LoadConfig(rendered[profile])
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
		if _, err := ssh.GetRun(context.Background(), runIdentity(r)); !errors.Is(err, ErrOutcomeUncertain) {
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
		cfg, err := LoadConfig(rendered[profile])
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
	dir := t.TempDir()
	for _, profile := range hermesProfiles {
		for _, mutation := range []string{"missing", "unused", "state", "audit", "url", "secret", "template"} {
			t.Run(profile+"/"+mutation, func(t *testing.T) {
				templates := hermesTemplateEnvs(t)
				bindings := map[string]map[string]string{}
				trust := testfixture.TrustFiles(t, "worker.example.invalid")
				for _, p := range hermesProfiles {
					bindings[p] = hermesBindings(dir, "/usr/bin/ssh")
					for k, v := range trust {
						bindings[p][k] = v
					}
				}
				env := bindings[profile]
				switch mutation {
				case "missing":
					delete(env, "HOMELAB_OPS_MCP_PVE_TOKEN")
				case "unused":
					env["PROXMOX_SSH_TARGET"] = "synthetic-w8-secret"
				case "state":
					env["HOMELAB_OPS_MCP_STATE_PATH"] = filepath.Join(dir, profile, "journal.json")
				case "audit":
					env["HOMELAB_OPS_MCP_AUDIT_PATH"] = filepath.Join(dir, profile, "audit.ndjson")
				case "url":
					for _, e := range bindings {
						e["HOMELAB_OPS_MCP_PVE_BASE_URL"] += "/api2/json"
					}
				case "secret":
					env["synthetic-w8-secret"] = "synthetic-w8-secret"
				case "template":
					templates[profile]["PROXMOX_API_URL"] = "${HOMELAB_OPS_MCP_PVE_BASE_URL}"
				}
				// No config can reach LoadConfig or either transport unless the
				// whole bundle is returned. Rejection emits no partial env maps.
				if configs, err := renderHermes(t, templates, bindings); err == nil || configs != nil {
					t.Fatal("invalid bundle crossed the prelaunch configuration boundary")
				}
			})
		}
	}
}
