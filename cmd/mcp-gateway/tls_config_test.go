package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGatewayTLSConfigRequiresBothCertAndKey(t *testing.T) {
	base := map[string]string{
		"MCP_GATEWAY_TOKEN":            strings.Repeat("g", 43),
		"MCP_GATEWAY_CONTROLLER_URL":   "http://127.0.0.1:18080",
		"MCP_GATEWAY_CONTROLLER_TOKEN": strings.Repeat("c", 43),
	}
	getenv := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}
	certPath := filepath.Join(t.TempDir(), "tls-cert.pem")
	keyPath := filepath.Join(t.TempDir(), "tls-key.pem")
	onlyCert := map[string]string{}
	for k, v := range base {
		onlyCert[k] = v
	}
	onlyCert["MCP_GATEWAY_TLS_CERT"] = certPath
	if _, err := loadGatewayConfig(getenv(onlyCert), "", "", ""); err == nil {
		t.Fatal("accepted TLS cert without TLS key")
	}

	onlyKey := map[string]string{}
	for k, v := range base {
		onlyKey[k] = v
	}
	onlyKey["MCP_GATEWAY_TLS_KEY"] = keyPath
	if _, err := loadGatewayConfig(getenv(onlyKey), "", "", ""); err == nil {
		t.Fatal("accepted TLS key without TLS cert")
	}

	both := map[string]string{}
	for k, v := range base {
		both[k] = v
	}
	both["MCP_GATEWAY_TLS_CERT"] = certPath
	both["MCP_GATEWAY_TLS_KEY"] = keyPath
	cfg, err := loadGatewayConfig(getenv(both), "", "", "")
	if err != nil {
		t.Fatalf("both TLS fields failed: %v", err)
	}
	if cfg.TLSCertFile != certPath || cfg.TLSKeyFile != keyPath {
		t.Fatalf("unexpected TLS config: %+v", cfg)
	}
}

func TestProductionGatewayRejectsControllerTokenSharedWithAnotherPrincipal(t *testing.T) {
	dir := t.TempDir()
	sharedPeerTok := strings.Repeat("p", 43)
	hermesTok := strings.Repeat("h", 43)
	ctrlTokPath := filepath.Join(dir, "hermes-ctrl.token")
	if err := os.WriteFile(ctrlTokPath, []byte(sharedPeerTok), 0o600); err != nil {
		t.Fatal(err)
	}
	hHash := sha256.Sum256([]byte(hermesTok))
	pHash := sha256.Sum256([]byte(sharedPeerTok))
	raw, err := json.Marshal([]map[string]any{
		{"name": "hermes", "token_sha256": hex.EncodeToString(hHash[:]), "tools": []string{"get_task"}, "controller_token_file": ctrlTokPath},
		{"name": "peer", "token_sha256": hex.EncodeToString(pHash[:]), "tools": []string{"get_task"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	pPath := filepath.Join(dir, "principals.json")
	if err := os.WriteFile(pPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := gatewayConfig{
		AuthToken:       strings.Repeat("g", 43),
		ControllerURL:   "http://127.0.0.1:18080",
		ControllerToken: strings.Repeat("u", 43),
		PrincipalsFile:  pPath,
	}
	if _, _, err := newProductionHandler(cfg); err == nil {
		t.Fatal("accepted controller_token_file colliding with another principal's gateway token")
	}
}
