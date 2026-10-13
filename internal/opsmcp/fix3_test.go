package opsmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestFix3StructuralTailRedaction(t *testing.T) {
	cases := map[string][]string{
		"json":              {`{"api_key":"inert-hidden-value","password":"inert-hidden-value","safe":17}`},
		"nested":            {`{"outer":{"private-key":"inert-hidden-value"},"safe":"visible"}`},
		"array":             {`[{"session_cookie":"inert-hidden-value"},{"authorization":["inert-hidden-value"]}]`},
		"quoted assignment": {`'API-KEY' = 'inert-hidden-value'`, `"password": "inert-hidden-value"`},
		"headers":           {"Authorization: Basic inert-hidden-value", "Cookie: inert-hidden-value", "Bearer inert-hidden-value"},
		"pem":               {"before", "-----" + "BEGIN OPENSSH PRIVATE KEY-----", "inert-hidden-value", "-----END OPENSSH PRIVATE KEY-----", "after"},
		"truncated pem":     {"-----" + "BEGIN RSA PRIVATE KEY-----", "inert-hidden-value"},
		"split token":       {"inert-con", "figured-token"},
		"escaped token":     {`inert-con\n"figured"-token`},
		"env secret":        {`inert-env\n-secret`},
	}
	for name, lines := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := testConfig(t)
			cfg.Token = "inert-configured-token"
			// LoadConfig must collect secret-valued configuration, not just the PVE token.
			env := map[string]string{"HOMELAB_OPS_MCP_PVE_BASE_URL": "https://example.invalid", "HOMELAB_OPS_MCP_PVE_NODE": "pve-node", "HOMELAB_OPS_MCP_SSH_HOSTS": "pve-node", "HOMELAB_OPS_MCP_MAX_WORKERS": "2", "HOMELAB_OPS_MCP_MAX_LARGE": "1", "HOMELAB_OPS_MCP_VM101_MAX_RUNS": "1", "HOMELAB_OPS_MCP_VM101_HOST": "pve-node", "HOMELAB_OPS_MCP_STATE_PATH": cfg.StatePath, "HOMELAB_OPS_MCP_AUDIT_PATH": cfg.StatePath + ".audit", "HOMELAB_OPS_MCP_SSH_BINARY": "/usr/bin/ssh", "HOMELAB_OPS_MCP_PVE_TOKEN": cfg.Token, "EXAMPLE_API_KEY": "inert-env-secret"}
			loaded, err := LoadConfig(env)
			if err != nil {
				t.Fatal(err)
			}
			var audit bytes.Buffer
			s := NewServer(newFakeProxmox(), credentialSSH{newFakeSSH(), lines}, loaded, NewAuditLogger(&audit))
			// Full records exercise recursive JSON and complete PEM suppression.
			v, err := s.CallTool(context.Background(), "tail_run", json.RawMessage(`{"run_id":"r-safe","lines":200}`))
			if err != nil {
				t.Fatal(err)
			}
			b, _ := json.Marshal(v)
			for _, fragment := range []string{"inert-hidden-value", "figured-token", "figured", "inert-env", "PRIVATE KEY"} {
				if strings.Contains(string(b)+audit.String(), fragment) {
					t.Errorf("leaked %q: %s", fragment, b)
				}
			}
			if !strings.Contains(string(b), `"untrusted":true`) {
				t.Errorf("tail not labelled untrusted: %s", b)
			}
		})
	}
}

func TestFix3JSONKeepsNonCredentialFields(t *testing.T) {
	text := redactCredentials(`{"safe":17,"nested":[{"password":"inert-hidden-value","ok":true}]}`)
	var v map[string]any
	if json.Unmarshal([]byte(text), &v) != nil || v["safe"] != float64(17) || strings.Contains(text, "inert-hidden-value") {
		t.Fatalf("bad structural redaction: %s", text)
	}
}

// The suffix may omit the marker or beginning of a known secret, but must
// never omit the context needed to suppress it.
func TestFix3RedactionPrecedesSuffix(t *testing.T) {
	for _, lines := range [][]string{
		{"-----" + "BEGIN PRIVATE KEY-----", "inert-hidden-value"},
		{"inert-con", "figured-token"},
	} {
		s := NewServer(newFakeProxmox(), credentialSSH{newFakeSSH(), lines}, testConfig(t), NullAudit())
		s.SetTokenForTest("inert-configured-token")
		out, err := s.TailRun(context.Background(), "r-safe", 1)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(strings.Join(out, ""), "inert-hidden-value") || strings.Contains(strings.Join(out, ""), "figured-token") {
			t.Fatalf("suffix leaked: %v", out)
		}
	}
}

func TestFix3KnownSecretAuditFields(t *testing.T) {
	cfg := testConfig(t)
	cfg.Secrets = []string{"inert-card-secret"}
	var audit bytes.Buffer
	s := NewServer(newFakeProxmox(), newFakeSSH(), cfg, NewAuditLogger(&audit))
	_, _ = s.CallTool(context.Background(), "get_run", json.RawMessage(`{"run_id":"inert-card-secret"}`))
	if strings.Contains(audit.String(), "inert-card-secret") {
		t.Fatalf("audit leaked known secret: %s", audit.String())
	}
}

func TestFix3RepeatedEscapeKnownSecret(t *testing.T) {
	for _, text := range []string{`inert-con\\nfigured-token`, `{"safe":"inert-con\\nfigured-token"}`} {
		out := redactTail(text, []string{"inert-configured-token"})
		if strings.Contains(out, "figured-token") {
			t.Fatalf("escaped secret leaked: %s", out)
		}
	}
}
