package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/mcp"
)

func TestGatewayMainDoesNotOpenControllerSQLite(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "gateway")
	buildCtx, stopBuild := context.WithTimeout(context.Background(), 2*time.Minute)
	defer stopBuild()
	if output, err := exec.CommandContext(buildCtx, "go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build gateway: %v\n%s", err, output)
	}
	state := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary)
	cmd.Dir = state
	cmd.Env = []string{
		"MCP_GATEWAY_LISTEN=127.0.0.1:invalid",
		"MCP_GATEWAY_DATABASE=" + filepath.Join(state, "must-not-open.sqlite"),
		"MCP_GATEWAY_TOKEN=" + strings.Repeat("gateway-token-", 4),
		"MCP_GATEWAY_CONTROLLER_URL=http://127.0.0.1:1",
		"MCP_GATEWAY_CONTROLLER_TOKEN=" + strings.Repeat("controller-token-", 4),
	}
	// An invalid port prevents a listener in either implementation. The real
	// entry point still assembles its handler, which previously created SQLite.
	output, err := cmd.CombinedOutput()
	if err == nil || ctx.Err() != nil {
		t.Fatalf("unexpected exit: %v timeout=%v", err, ctx.Err())
	}
	entries, err := os.ReadDir(state)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("gateway opened Controller state before serving: %v", entries)
	}
	if !strings.Contains(string(output), "unknown port") {
		t.Fatalf("handler setup did not reach the controlled listen refusal: %s", output)
	}
}

func TestProductionGatewayScopesAndCredentialSeparation(t *testing.T) {
	calls := 0
	upstreamToken := strings.Repeat("controller-token-", 4)
	gatewayToken := strings.Repeat("gateway-token-", 4)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != http.MethodPost || r.URL.Path != "/v1/tasks/task-a/cancellations" || r.Header.Get("Authorization") != "Bearer "+upstreamToken {
			t.Error("wrong Controller request")
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"task":{"id":"task-a","repository":"owner/repo","base_ref":"main","objective":"change","execution_class":"dedicated-lxc","state":"RUNNING"},"cancellation":{"id":"cancel-one","task_id":"task-a","attempt_id":"attempt-a","outcome":"CANCELLED","state":"REQUESTED","cleanup_state":"PENDING"}}`))
	}))
	defer upstream.Close()
	config := gatewayConfig{AuthToken: gatewayToken, ControllerURL: upstream.URL, ControllerToken: upstreamToken, DatabasePath: filepath.Join(t.TempDir(), "never.sqlite")}
	handler, closeHandler, err := newProductionHandler(config)
	if err != nil {
		t.Fatal(err)
	}
	defer closeHandler()
	transport := handler.(*mcp.Transport)
	transport.Audit = nil
	request := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"cancel_task","arguments":{"task_id":"task-a"}}}`))
	request.Header.Set("Authorization", "Bearer "+gatewayToken)
	w := httptest.NewRecorder()
	transport.ServeHTTP(w, request)
	if calls != 1 || w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "pending") || strings.Contains(w.Body.String(), upstreamToken) {
		t.Fatalf("proxy cancellation: calls=%d status=%d body=%s", calls, w.Code, w.Body.String())
	}
	if _, err := os.Stat(config.DatabasePath); !os.IsNotExist(err) {
		t.Fatal("production gateway touched SQLite")
	}
	duplicate := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{}`))
	duplicate.Header.Add("Authorization", "Bearer "+gatewayToken)
	duplicate.Header.Add("Authorization", "Bearer "+gatewayToken)
	w = httptest.NewRecorder()
	transport.ServeHTTP(w, duplicate)
	if w.Code != http.StatusUnauthorized || calls != 1 {
		t.Fatal("duplicate caller authorization reached Controller")
	}
	config.AuthToken = upstreamToken
	if _, _, err := newProductionHandler(config); err == nil {
		t.Fatal("shared upstream/client credential accepted")
	}
	config.AuthToken = gatewayToken
	config.PrincipalsFile = writeTestPrincipals(t, 0600, hermesPrincipalsJSON(upstreamToken, `["get_task"]`))
	if _, _, err := newProductionHandler(config); err == nil {
		t.Fatal("principal reused upstream credential")
	}
	config.PrincipalsFile = writeTestPrincipals(t, 0600, hermesPrincipalsJSON(testHermesToken, `["get_task"]`))
	handler, closeHandler, err = newProductionHandler(config)
	if err != nil {
		t.Fatal(err)
	}
	defer closeHandler()
	transport = handler.(*mcp.Transport)
	transport.Audit = nil
	request = httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"cancel_task","arguments":{"task_id":"task-a"}}}`))
	request.Header.Set("Authorization", "Bearer "+testHermesToken)
	w = httptest.NewRecorder()
	transport.ServeHTTP(w, request)
	var result map[string]any
	if json.Unmarshal(w.Body.Bytes(), &result) != nil || calls != 1 || !strings.Contains(w.Body.String(), "Tool not permitted") {
		t.Fatal("gateway tool allowlist did not refuse before upstream")
	}
}
