package mcp

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadPrincipalsControllerTokenFileAndRemoteForwarding(t *testing.T) {
	dir := t.TempDir()
	defaultGatewayTok := strings.Repeat("d", 43)
	hermesGatewayTok := strings.Repeat("h", 43)
	hermesCtrlTok := strings.Repeat("c", 43)
	defaultCtrlTok := strings.Repeat("u", 43)

	ctrlTokPath := filepath.Join(dir, "hermes-controller.token")
	if err := os.WriteFile(ctrlTokPath, []byte(hermesCtrlTok+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	hSum := sha256.Sum256([]byte(hermesGatewayTok))
	principalsRaw, err := json.Marshal([]map[string]any{
		{
			"name":                  "hermes",
			"token_sha256":          hex.EncodeToString(hSum[:]),
			"tools":                 []string{"get_task_by_idempotency_key", "list_task_attempts"},
			"controller_token_file": ctrlTokPath,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	principalsPath := filepath.Join(dir, "gateway-principals.json")
	if err := os.WriteFile(principalsPath, principalsRaw, 0o600); err != nil {
		t.Fatal(err)
	}

	creds, err := LoadPrincipalsFile(principalsPath, defaultGatewayTok, NewServer(nil).ToolNames())
	if err != nil {
		t.Fatalf("LoadPrincipalsFile() error = %v", err)
	}
	if len(creds) != 1 || creds[0].ControllerToken != hermesCtrlTok || creds[0].Principal.ControllerToken() != hermesCtrlTok {
		t.Fatalf("unexpected credentials loaded")
	}

	// Same token as gateway principal's own token must be rejected.
	if err := os.WriteFile(ctrlTokPath, []byte(hermesGatewayTok+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadPrincipalsFile(principalsPath, defaultGatewayTok, NewServer(nil).ToolNames()); err == nil {
		t.Fatal("accepted controller_token_file equal to principal's gateway token")
	}
	if err := os.WriteFile(ctrlTokPath, []byte(hermesCtrlTok+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var seenAuth []string
	var seenPaths []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = append(seenAuth, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		seenPaths = append(seenPaths, r.URL.RequestURI())
		switch r.URL.Path {
		case "/v1/tasks/by-idempotency-key":
			_, _ = w.Write([]byte(`{"task":{"id":"task-1","repository":"owner/repo","base_ref":"main","objective":"goal","execution_class":"dedicated-lxc","state":"RUNNING"},"idempotency_key":"card-key-1"}`))
		case "/v1/tasks/task-1/attempts":
			_, _ = w.Write([]byte(`{"attempts":[{"id":"att-1","number":1,"model_profile":"worker","state":"STARTING"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	remote, err := NewRemoteController(upstream.URL, defaultCtrlTok)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := NewRemoteServer(remote)
	if err != nil {
		t.Fatal(err)
	}
	auth := principalAuthenticator{
		hermesGatewayTok:  creds[0].Principal,
		defaultGatewayTok: DefaultPrincipal(),
	}
	transport := NewTransport(srv, auth)
	transport.Audit = nil
	transport.EnableRateLimits(GatewayRateLimitConfig{
		ReadCancelRate:           60,
		ReadCancelBurst:          10,
		ReadCancelMaxInFlight:    4,
		WriteDispatchRate:        0.01,
		WriteDispatchBurst:       1,
		WriteDispatchMaxInFlight: 2,
	})

	rec := callAs(t, transport, hermesGatewayTok, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_task_by_idempotency_key","arguments":{"idempotency_key":"card-key-1"}}}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "task-1") {
		t.Fatalf("lookup reply = %d %s", rec.Code, rec.Body.String())
	}
	rec = callAs(t, transport, hermesGatewayTok, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_task_attempts","arguments":{"task_id":"task-1"}}}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "att-1") {
		t.Fatalf("attempts reply = %d %s", rec.Code, rec.Body.String())
	}
	rec = callAs(t, transport, defaultGatewayTok, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"list_task_attempts","arguments":{"task_id":"task-1"}}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("default attempts reply = %d %s", rec.Code, rec.Body.String())
	}
	if len(seenAuth) != 3 || seenAuth[0] != hermesCtrlTok || seenAuth[1] != hermesCtrlTok || seenAuth[2] != defaultCtrlTok {
		t.Fatalf("upstream auth forwarding mismatch: %v", seenAuth)
	}
	if seenPaths[0] != "/v1/tasks/by-idempotency-key?idempotency_key=card-key-1" || seenPaths[1] != "/v1/tasks/task-1/attempts" {
		t.Fatalf("upstream paths mismatch: %v", seenPaths)
	}

	// Gateway write rate limit rejects second write without harming reads.
	_ = callAs(t, transport, defaultGatewayTok, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"retry_task","arguments":{"task_id":"task-1"}}}`)
	throttled := callAs(t, transport, defaultGatewayTok, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"retry_task","arguments":{"task_id":"task-1"}}}`)
	if !strings.Contains(throttled.Body.String(), `"code":-32002`) {
		t.Fatalf("expected JSON-RPC -32002 rate limit, got: %s", throttled.Body.String())
	}
	readAfter := callAs(t, transport, defaultGatewayTok, `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"list_task_attempts","arguments":{"task_id":"task-1"}}}`)
	if strings.Contains(readAfter.Body.String(), `"code":-32002`) {
		t.Fatalf("read was throttled by write exhaustion: %s", readAfter.Body.String())
	}
}
