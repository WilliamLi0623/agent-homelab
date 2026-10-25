package main

import (
	"bytes"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WilliamLi0623/codex-homelab/internal/opsmcp"
	"github.com/WilliamLi0623/codex-homelab/internal/opsmcp/testfixture"
)

func configureEnv(t *testing.T, base string) {
	t.Helper()
	// The production secret-name filter conservatively includes "session".
	// A host login's short numeric identifier is not a fixture credential and
	// can accidentally occur in a newly hashed synthetic run ID.
	t.Setenv("XDG_SESSION_ID", "")
	for k, v := range map[string]string{
		"CLIENT_GENERATION": "1", "RUN_RUNTIME_SECONDS": "60", "RUN_FILE_SIZE_BYTES": "1048576", "PVE_BASE_URL": base, "PVE_NODE": "pve-node", "SSH_HOSTS": "worker.example.invalid,pve-node", "MAX_WORKERS": "2", "MAX_LARGE": "1", "VM101_MAX_RUNS": "1", "VM101_HOST": "pve-node", "STATE_PATH": filepath.Join(t.TempDir(), "state.json"), "AUDIT_PATH": filepath.Join(t.TempDir(), "audit.ndjson"), "SSH_BINARY": "/usr/bin/ssh", "PVE_TOKEN": "inert-test-token",
	} {
		t.Setenv("HOMELAB_OPS_MCP_"+k, v)
	}
	for k, v := range testfixture.TrustFiles(t, "worker.example.invalid") {
		t.Setenv(k, v)
	}
	if cert := os.Getenv("X1_TEST_CA_FILE"); cert != "" {
		t.Setenv("HOMELAB_OPS_MCP_PVE_CA_FILE", cert)
	}
	if err := os.Chmod(filepath.Dir(os.Getenv("HOMELAB_OPS_MCP_STATE_PATH")), 0700); err != nil {
		t.Fatal(err)
	}
	if err := opsmcp.InitializeJournal(os.Getenv("HOMELAB_OPS_MCP_STATE_PATH")); err != nil {
		t.Fatal(err)
	}
}

// Pin the synthetic fixture CA through the production path input, including
// in the exit-code subprocess; no ambient roots or transport override.
func trustProxmoxTestTLS(t *testing.T, api *httptest.Server) {
	t.Helper()
	certPath := filepath.Join(t.TempDir(), "pve-test-ca.pem")
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: api.Certificate().Raw})
	if err := os.WriteFile(certPath, cert, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("X1_TEST_CA_FILE", certPath)
	t.Setenv("HOMELAB_OPS_MCP_PVE_CA_FILE", certPath)
}
func TestReviewConfiguredLoopSkipsNotifications(t *testing.T) {
	configureEnv(t, "https://example.invalid")
	var out bytes.Buffer
	if err := run(strings.NewReader(`{"jsonrpc":"2.0","method":"notifications/initialized"}`+"\n"), &out); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatal("notification received response")
	}
}
func TestReviewConfiguredBackendAndProcessExit78(t *testing.T) {
	if os.Getenv("P2_EXIT_HELPER") == "1" {
		os.Args = os.Args[:1]
		main()
		return
	}
	submits := 0
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "inert-test-token" {
			t.Error("configured token missing")
		}
		if r.Method == http.MethodGet {
			io.WriteString(w, `{"data":[]}`)
			return
		}
		submits++
		w.Header().Set("Location", "https://example.invalid/refused")
		w.WriteHeader(http.StatusTemporaryRedirect)
	}))
	defer api.Close()
	trustProxmoxTestTLS(t, api)
	configureEnv(t, api.URL)
	cmd := exec.Command(os.Args[0], "-test.run=^TestReviewConfiguredBackendAndProcessExit78$")
	cmd.Env = append(os.Environ(), "P2_EXIT_HELPER=1")
	// Worker creation additionally requires a deployment-enrolled host binding.
	// Use the existing snapshot path to exercise configured transport/exit 78.
	cmd.Stdin = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"snapshot_vm101","arguments":{"label":"synthetic","card_id":"c1","idempotency_key":"c1:attempt:1:snapshot"}}}` + "\n")
	output, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 78 {
		t.Fatalf("exit = %v, output = %s", err, output)
	}
	if !bytes.Contains(output, []byte("outcome_uncertain")) || bytes.Contains(output, []byte("inert-test-token")) {
		t.Fatalf("bad reply %s", output)
	}
	if submits != 1 {
		t.Fatalf("submissions = %d", submits)
	}
	// Restart with the same journal and call: no HTTP submission, still exit 78.
	cmd = exec.Command(os.Args[0], "-test.run=^TestReviewConfiguredBackendAndProcessExit78$")
	cmd.Env = append(os.Environ(), "P2_EXIT_HELPER=1")
	cmd.Stdin = strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"snapshot_vm101","arguments":{"label":"synthetic","card_id":"c1","idempotency_key":"c1:attempt:1:snapshot"}}}` + "\n")
	if err = cmd.Run(); !errors.As(err, &exit) || exit.ExitCode() != 78 {
		t.Fatalf("restart exit %v", err)
	}
	if submits != 1 {
		t.Fatal("replayed after restart")
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }
func TestReviewWriteErrorsSurface(t *testing.T) {
	configureEnv(t, "https://example.invalid")
	if err := run(strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n"), failWriter{}); err == nil {
		t.Fatal("writer error discarded")
	}
}
func TestReviewConfiguredListBackend(t *testing.T) {
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"data":[]}`) }))
	defer api.Close()
	trustProxmoxTestTLS(t, api)
	configureEnv(t, api.URL)
	var out bytes.Buffer
	if err := run(strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_workers","arguments":{}}}`+"\n"), &out); err != nil {
		t.Fatal(err)
	}
	var response rpcResponse
	if err := json.Unmarshal(out.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(response.Result, []byte(`"isError":true`)) {
		t.Fatalf("backend unavailable: %s", out.String())
	}
}
