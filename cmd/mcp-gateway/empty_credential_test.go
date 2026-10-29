package main

import (
	"context"
	"crypto/sha256"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"unicode"

	"github.com/WilliamLi0623/agent-homelab/internal/mcp"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// blankCredentials are bearer values that are empty after strings.TrimSpace, the
// trimming the token loader uses. Go's HTTP server strips only ASCII space and
// tab from header values, so the Unicode forms reach the authenticator intact.
var blankCredentials = map[string]string{
	"empty":         "",
	"space":         " ",
	"tab":           "\t",
	"no-break":      " ",
	"next-line":     "\u0085",
	"ogham":         " ",
	"em-space":      " ",
	"line-sep":      " ",
	"para-sep":      " ",
	"narrow-nb":     " ",
	"medium-math":   " ",
	"ideographic":   "　",
	"mixed":         "   　 ",
	"nb-then-space": "  ",
}

const submitBody = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"submit_task","arguments":{"repository":"r","base_ref":"main","objective":"must not be created","idempotency_key":"blank-credential"}}}`

func nativePost(t *testing.T, url, authorization, body string) (int, string) {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header["Authorization"] = []string{authorization}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, string(data)
}

// assertBlankCredentialsRejected sends every blank bearer form over real HTTP,
// requires the existing generic 401, then proves with the default token that no
// task row was written.
func assertBlankCredentialsRejected(t *testing.T, handler http.Handler) {
	t.Helper()
	server := httptest.NewServer(handler)
	defer server.Close()
	var reference string
	for name, blank := range blankCredentials {
		status, body := nativePost(t, server.URL+"/mcp", "Bearer "+blank, submitBody)
		if status != http.StatusUnauthorized {
			t.Errorf("%s: status = %d, want 401 (body %s)", name, status, body)
			continue
		}
		if reference == "" {
			reference = body
		}
		if body != reference || body != "{\"error\":\"MCP authentication failed\"}\n" {
			t.Errorf("%s: 401 body = %q, want the generic body", name, body)
		}
	}
	status, body := nativePost(t, server.URL+"/mcp", "Bearer "+testDefaultToken, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_tasks","arguments":{}}}`)
	if status != http.StatusOK || !strings.Contains(body, `\"tasks\":[]`) {
		t.Fatalf("store holds tasks after blank-credential requests (status %d): %s", status, body)
	}
}

func TestBlankBearerRejectedWithDefaultTokenOnly(t *testing.T) {
	handler, closeStore, err := newHandler(testGatewayConfig(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore()
	assertBlankCredentialsRejected(t, handler)
}

func TestBlankBearerRejectedWithPrincipalsFile(t *testing.T) {
	file := writeTestPrincipals(t, 0o600, hermesPrincipalsJSON(testHermesToken, `["submit_task","list_tasks"]`))
	handler, closeStore, err := newHandler(testGatewayConfig(t, file))
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore()
	assertBlankCredentialsRejected(t, handler)
}

// The authenticator must not depend on startup validation: even when a
// principal carries SHA-256 of the empty string, a blank bearer authenticates
// nobody. This is the reviewer's reproduction (principal hash = SHA-256("")).
func TestBlankBearerRejectedEvenWhenAPrincipalHashIsTheEmptyHash(t *testing.T) {
	database, err := store.Open(filepath.Join(t.TempDir(), "controller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	empty := sha256.Sum256(nil)
	auth := bearerAuthenticator{token: testDefaultToken, principals: []mcp.PrincipalCredential{
		{Name: "blank", TokenSHA256: empty, Principal: mcp.NewPrincipal("blank", []string{"submit_task", "list_tasks"})},
	}}
	server := mcp.NewServer(database)
	handler := mcp.NewTransport(server, auth)
	assertBlankCredentialsRejected(t, handler)
	tasks, err := database.ListTasks(context.Background())
	if err != nil || len(tasks) != 0 {
		t.Fatalf("tasks = %d, err = %v; want 0", len(tasks), err)
	}
}

func TestBlankBearerIsRejectedBeforeAnyComparison(t *testing.T) {
	var comparisons int
	auth := bearerAuthenticator{token: testDefaultToken, principals: []mcp.PrincipalCredential{
		{Name: "a", TokenSHA256: sha256.Sum256([]byte("a-token")), Principal: mcp.NewPrincipal("a", []string{"get_task"})},
	}, compare: func(a, b []byte) int { comparisons++; return 0 }}
	for name, blank := range blankCredentials {
		request := httptest.NewRequest(http.MethodPost, "/mcp", nil)
		request.Header["Authorization"] = []string{"Bearer " + blank}
		if principal, err := auth.AuthenticatePrincipal(request); err == nil || principal != nil {
			t.Errorf("%s: blank credential authenticated as %+v", name, principal)
		}
	}
	if comparisons != 0 {
		t.Fatalf("blank credentials triggered %d comparisons, want 0", comparisons)
	}
}

func TestLegitimateCredentialsStillAuthenticateAfterBlankRejection(t *testing.T) {
	file := writeTestPrincipals(t, 0o600, hermesPrincipalsJSON(testHermesToken, `["get_task","list_tasks"]`))
	handler, closeStore, err := newHandler(testGatewayConfig(t, file))
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore()
	server := httptest.NewServer(handler)
	defer server.Close()
	list := `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`
	for token, want := range map[string]string{testHermesToken: "hermes", testDefaultToken: "default"} {
		status, body := nativePost(t, server.URL+"/mcp", "Bearer "+token, list)
		if status != http.StatusOK || !strings.Contains(body, `"get_task"`) {
			t.Fatalf("%s token: status %d body %s", want, status, body)
		}
	}
	// A real token with surrounding whitespace keeps working: the loader trims the
	// configured token and the authenticator trims the presented one the same way.
	status, _ := nativePost(t, server.URL+"/mcp", "Bearer  "+testHermesToken+"　", list)
	if status != http.StatusOK {
		t.Fatalf("whitespace-padded real token status = %d, want 200", status)
	}
	for _, wrong := range []string{"Bearer wrong", "Bearer " + sha256Hex(testHermesToken), "Basic " + testHermesToken, "Bearer"} {
		if status, _ := nativePost(t, server.URL+"/mcp", wrong, list); status != http.StatusUnauthorized {
			t.Fatalf("%q status = %d, want 401", wrong, status)
		}
	}
}

func TestNewHandlerRefusesBlankDefaultToken(t *testing.T) {
	for name, blank := range blankCredentials {
		config := testGatewayConfig(t, "")
		config.AuthToken = blank
		if handler, closeStore, err := newHandler(config); err == nil {
			closeStore()
			t.Errorf("%s: newHandler accepted a blank default token (handler=%v)", name, handler != nil)
		}
	}
}

func TestNewHandlerTrimsDefaultTokenLikeTheLoader(t *testing.T) {
	config := testGatewayConfig(t, "")
	config.AuthToken = " " + testDefaultToken + "\n"
	handler, closeStore, err := newHandler(config)
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore()
	if got := len(listedTools(t, handler, testDefaultToken)); got != 10 {
		t.Fatalf("trimmed default token lists %d tools, want 10", got)
	}
}

func TestLoadGatewayConfigRefusesBlankToken(t *testing.T) {
	for name, blank := range blankCredentials {
		env := map[string]string{"MCP_GATEWAY_DATABASE": "db.sqlite", "MCP_GATEWAY_TOKEN": blank}
		if _, err := loadGatewayConfig(func(key string) string { return env[key] }, "", "", ""); err == nil {
			t.Errorf("%s: loadGatewayConfig accepted a blank MCP_GATEWAY_TOKEN", name)
		}
		if _, err := loadGatewayConfig(func(string) string { return "" }, "127.0.0.1:8090", "db.sqlite", blank); err == nil {
			t.Errorf("%s: loadGatewayConfig accepted a blank --token", name)
		}
	}
}

func TestNewHandlerRefusesPrincipalsWithBlankTokenHash(t *testing.T) {
	hashes := map[string]string{"empty": sha256Hex("")}
	for name, blank := range blankCredentials {
		// Whitespace runs longer than two characters are not enumerated at load; the
		// authenticator refuses them regardless (TestBlankBearerRejected*).
		if len([]rune(blank)) <= 2 {
			hashes[name] = sha256Hex(blank)
		}
	}
	hashes["newline"] = sha256Hex("\n")
	hashes["crlf"] = sha256Hex("\r\n")
	hashes["two-spaces"] = sha256Hex("  ")
	for name, hash := range hashes {
		body := `[{"name":"hermes","token_sha256":"` + hash + `","tools":["get_task"]}]`
		file := writeTestPrincipals(t, 0o600, body)
		if handler, closeStore, err := newHandler(testGatewayConfig(t, file)); err == nil {
			closeStore()
			t.Errorf("%s: newHandler accepted a principal whose hash is of a blank token (handler=%v)", name, handler != nil)
		}
	}
}

func TestEveryUnicodeSpaceIsCoveredByBlankCredentialList(t *testing.T) {
	// Guards the test table: every rune strings.TrimSpace removes is exercised
	// either directly or through the loader's enumeration.
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if !unicode.IsSpace(r) {
			continue
		}
		body := `[{"name":"hermes","token_sha256":"` + sha256Hex(string(r)) + `","tools":["get_task"]}]`
		file := writeTestPrincipals(t, 0o600, body)
		if _, closeStore, err := newHandler(testGatewayConfig(t, file)); err == nil {
			closeStore()
			t.Fatalf("hash of U+%04X accepted", r)
		}
	}
}
