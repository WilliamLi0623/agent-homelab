package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/mcp"
)

func TestNewGatewayHTTPServerUsesBoundedLongOperationTimeout(t *testing.T) {
	server := newGatewayHTTPServer("127.0.0.1:8090", http.NewServeMux())
	if server.WriteTimeout < 2*time.Minute {
		t.Fatalf("WriteTimeout = %s, want at least 2m for dynamic dispatch", server.WriteTimeout)
	}
	if server.WriteTimeout > 5*time.Minute {
		t.Fatalf("WriteTimeout = %s, want a bounded timeout no longer than 5m", server.WriteTimeout)
	}
}

func TestLoadGatewayConfigDefaultsToLoopback(t *testing.T) {
	config, err := loadGatewayConfig(func(name string) string {
		return map[string]string{
			"MCP_GATEWAY_DATABASE": "controller.sqlite",
			"MCP_GATEWAY_TOKEN":    "secret",
		}[name]
	}, "", "", "")
	if err != nil {
		t.Fatalf("loadGatewayConfig() error = %v", err)
	}
	if config.ListenAddress != defaultListenAddress {
		t.Fatalf("listen address = %q, want %q", config.ListenAddress, defaultListenAddress)
	}
}

func TestLoadGatewayConfigRequiresDatabaseAndToken(t *testing.T) {
	if _, err := loadGatewayConfig(func(string) string { return "" }, "", "", ""); err == nil {
		t.Fatal("loadGatewayConfig() accepted missing database and token")
	}
	if _, err := loadGatewayConfig(func(string) string { return "" }, "127.0.0.1:8090", "db.sqlite", "secret"); err != nil {
		t.Fatalf("explicit config error = %v", err)
	}
}

func TestLoadGatewayConfigRejectsPublicListenAddresses(t *testing.T) {
	for _, address := range []string{"0.0.0.0:8090", ":8090", "[::]:8090"} {
		if _, err := loadGatewayConfig(func(string) string { return "" }, address, "db.sqlite", "secret"); err == nil {
			t.Fatalf("loadGatewayConfig() accepted public address %q", address)
		}
	}
}

func TestBearerAuthenticator(t *testing.T) {
	auth := bearerAuthenticator{token: "secret"}
	request := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	if err := auth.Authenticate(request); err == nil {
		t.Fatal("Authenticate() accepted missing authorization")
	}
	request.Header.Set("Authorization", "Bearer secret")
	if err := auth.Authenticate(request); err != nil {
		t.Fatalf("Authenticate() rejected valid token: %v", err)
	}
	request.Header.Set("Authorization", "Bearer wrong")
	if err := auth.Authenticate(request); err == nil {
		t.Fatal("Authenticate() accepted wrong token")
	}
}

const (
	testDefaultToken = "default-gateway-token"
	testHermesToken  = "hermes-gateway-token"
)

func sha256Hex(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func writeTestPrincipals(t *testing.T, mode os.FileMode, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "principals.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func hermesPrincipalsJSON(token string, tools string) string {
	return `[{"name":"hermes","token_sha256":"` + sha256Hex(token) + `","tools":` + tools + `}]`
}

func testGatewayConfig(t *testing.T, principalsFile string) gatewayConfig {
	t.Helper()
	return gatewayConfig{
		ListenAddress:  "127.0.0.1:8090",
		DatabasePath:   filepath.Join(t.TempDir(), "controller.sqlite"),
		AuthToken:      testDefaultToken,
		PrincipalsFile: principalsFile,
	}
}

func postMCP(handler http.Handler, token, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func listedTools(t *testing.T, handler http.Handler, token string) []string {
	t.Helper()
	response := postMCP(handler, token, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
	if response.Code != http.StatusOK {
		t.Fatalf("tools/list status = %d, body = %s", response.Code, response.Body.String())
	}
	var body struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range body.Result.Tools {
		names = append(names, tool.Name)
	}
	return names
}

func TestLoadGatewayConfigReadsPrincipalsFileFromEnvironment(t *testing.T) {
	env := map[string]string{"MCP_GATEWAY_DATABASE": "db.sqlite", "MCP_GATEWAY_TOKEN": "secret", "MCP_GATEWAY_PRINCIPALS_FILE": " /etc/codex/principals.json "}
	config, err := loadGatewayConfig(func(name string) string { return env[name] }, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if config.PrincipalsFile != "/etc/codex/principals.json" {
		t.Fatalf("PrincipalsFile = %q", config.PrincipalsFile)
	}
	delete(env, "MCP_GATEWAY_PRINCIPALS_FILE")
	config, err = loadGatewayConfig(func(name string) string { return env[name] }, "", "", "")
	if err != nil || config.PrincipalsFile != "" {
		t.Fatalf("unset principals file = %q, %v", config.PrincipalsFile, err)
	}
}

func TestBearerAuthenticatorResolvesNamedPrincipals(t *testing.T) {
	file := writeTestPrincipals(t, 0o600, hermesPrincipalsJSON(testHermesToken, `["get_task","list_tasks"]`))
	handler, closeStore, err := newHandler(testGatewayConfig(t, file))
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore()

	if got := strings.Join(listedTools(t, handler, testHermesToken), ","); got != "get_task,list_tasks" {
		t.Fatalf("hermes tools = %s", got)
	}
	if got := len(listedTools(t, handler, testDefaultToken)); got != 10 {
		t.Fatalf("default token tools = %d, want all 10", got)
	}
	denied := postMCP(handler, testHermesToken, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"submit_task","arguments":{"repository":"r","base_ref":"main","objective":"o","idempotency_key":"k"}}}`)
	if !strings.Contains(denied.Body.String(), `"error"`) || strings.Contains(denied.Body.String(), `"result"`) {
		t.Fatalf("hermes submit_task = %s, want JSON-RPC error", denied.Body.String())
	}
	list := postMCP(handler, testDefaultToken, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"list_tasks","arguments":{}}}`)
	if !strings.Contains(list.Body.String(), `\"tasks\":[]`) {
		t.Fatalf("hermes denied submit_task created a task: %s", list.Body.String())
	}
}

func TestGateway401IsGenericAndIdentical(t *testing.T) {
	file := writeTestPrincipals(t, 0o600, hermesPrincipalsJSON(testHermesToken, `["get_task"]`))
	handler, closeStore, err := newHandler(testGatewayConfig(t, file))
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore()
	var reference string
	for _, token := range []string{"", "wrong", testHermesToken + "x", testHermesToken[:5], sha256Hex(testHermesToken), strings.ToUpper(testHermesToken)} {
		response := postMCP(handler, token, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("token %q: status = %d, want 401", token, response.Code)
		}
		if reference == "" {
			reference = response.Body.String()
		}
		if response.Body.String() != reference {
			t.Fatalf("token %q: body %q differs from %q", token, response.Body.String(), reference)
		}
		if response.Header().Get("WWW-Authenticate") != "Bearer" {
			t.Fatalf("token %q: WWW-Authenticate = %q", token, response.Header().Get("WWW-Authenticate"))
		}
	}
	if reference != "{\"error\":\"MCP authentication failed\"}\n" {
		t.Fatalf("401 body = %q, want the existing generic body", reference)
	}
	// The stored hash is not itself a credential.
	response := postMCP(handler, sha256Hex(testHermesToken), `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("presenting the hash authenticated: %d", response.Code)
	}
}

func TestBearerAuthenticatorComparesEveryCredentialWithoutEarlyExit(t *testing.T) {
	var principals []mcp.PrincipalCredential
	for _, name := range []string{"first", "second", "third"} {
		sum := sha256.Sum256([]byte(name + "-token"))
		principals = append(principals, mcp.PrincipalCredential{Name: name, TokenSHA256: sum, Principal: mcp.NewPrincipal(name, []string{"get_task"})})
	}
	var comparisons int
	auth := bearerAuthenticator{token: "default", principals: principals, compare: func(a, b []byte) int {
		comparisons++
		return subtle.ConstantTimeCompare(a, b)
	}}
	for _, token := range []string{"first-token", "third-token", "default", "nothing-matches", "x"} {
		comparisons = 0
		request := httptest.NewRequest(http.MethodPost, "/mcp", nil)
		request.Header.Set("Authorization", "Bearer "+token)
		_, _ = auth.AuthenticatePrincipal(request)
		if comparisons != 4 {
			t.Fatalf("token %q: %d comparisons, want 4 (default + 3 principals, no early exit)", token, comparisons)
		}
	}
	request := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	request.Header.Set("Authorization", "Bearer second-token")
	principal, err := auth.AuthenticatePrincipal(request)
	if err != nil || principal.Name != "second" {
		t.Fatalf("principal = %+v, err = %v", principal, err)
	}
}

func TestNewHandlerRefusesUnsafeOrInvalidPrincipalsFile(t *testing.T) {
	body := hermesPrincipalsJSON(testHermesToken, `["get_task"]`)
	cases := map[string]string{
		"world-readable":  writeTestPrincipals(t, 0o644, body),
		"unknown tool":    writeTestPrincipals(t, 0o600, hermesPrincipalsJSON(testHermesToken, `["get_task","wipe"]`)),
		"default reuse":   writeTestPrincipals(t, 0o600, hermesPrincipalsJSON(testDefaultToken, `["get_task"]`)),
		"malformed hash":  writeTestPrincipals(t, 0o600, `[{"name":"hermes","token_sha256":"zz","tools":["get_task"]}]`),
		"missing file":    filepath.Join(t.TempDir(), "absent.json"),
		"duplicate names": writeTestPrincipals(t, 0o600, `[{"name":"h","token_sha256":"`+sha256Hex("a")+`","tools":["get_task"]},{"name":"h","token_sha256":"`+sha256Hex("b")+`","tools":["get_task"]}]`),
	}
	for name, file := range cases {
		handler, closeStore, err := newHandler(testGatewayConfig(t, file))
		if err == nil {
			closeStore()
			t.Errorf("%s: newHandler accepted the file (handler=%v)", name, handler != nil)
		}
	}
}

func TestNewHandlerWithoutPrincipalsFileKeepsSingleDefaultPrincipal(t *testing.T) {
	handler, closeStore, err := newHandler(testGatewayConfig(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore()
	if got := len(listedTools(t, handler, testDefaultToken)); got != 10 {
		t.Fatalf("default tools = %d, want 10", got)
	}
	if postMCP(handler, testHermesToken, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`).Code != http.StatusUnauthorized {
		t.Fatal("unknown token accepted without a principals file")
	}
}
