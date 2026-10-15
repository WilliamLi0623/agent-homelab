package main

import (
	"strings"
	"testing"
)

func TestValidateLoopbackRejectsPublicListeners(t *testing.T) {
	for _, address := range []string{"0.0.0.0:17842", ":17842", "10.0.0.1:17842", "127.0.0.2:17842", "[::2]:17842"} { // hygiene:allow-synthetic: reject non-loopback bridge listener
		if err := validateLoopback(address); err == nil {
			t.Errorf("validateLoopback(%q) accepted public listener", address)
		}
	}
	for _, address := range []string{"127.0.0.1:17842", "[::1]:17842"} {
		if err := validateLoopback(address); err != nil {
			t.Errorf("validateLoopback(%q) rejected loopback: %v", address, err)
		}
	}
	if err := validateLoopback("localhost:17842"); err == nil {
		t.Fatal("localhost must not bypass literal loopback restriction")
	}
}

func TestValidateCodingAgentUserAgent(t *testing.T) {
	if err := validateCodingAgentUserAgent("codex_cli_rs/0.156.1 (Ubuntu 24.04; x86_64) bash/5.2"); err != nil {
		t.Fatalf("valid coding-agent UA rejected: %v", err)
	}
	for _, value := range []string{"", "Go-http-client/1.1", "codex_cli_rs/0.156.1"} {
		if err := validateCodingAgentUserAgent(value); err == nil {
			t.Errorf("invalid UA %q accepted", value)
		}
	}
}

func TestValidateLoopbackRequiresNumericNonzeroPort(t *testing.T) {
	for _, address := range []string{"127.0.0.1:", "127.0.0.1:0", "127.0.0.1:http", "127.0.0.1:65536", "127.0.0.1:-1"} {
		if err := validateLoopback(address); err == nil {
			t.Errorf("invalid listen port accepted")
		}
	}
}

func TestBridgeConfigFromEnvBoundary(t *testing.T) {
	t.Setenv("CCH_USER_AGENT", "codex_cli_rs/0.156.1 (Ubuntu 24.04; x86_64) bash/5.2")
	t.Setenv("CCH_API_KEY", "synthetic-provider-secret")
	for _, tc := range []struct {
		name, secret, upstream, listen string
		allowHTTP, valid               bool
	}{
		{"authorized", "synthetic-local-secret", "https://example.invalid/v1", "127.0.0.1:17842", false, true},
		{"IPv6 listener", "synthetic-local-secret", "https://example.invalid/v1", "[::1]:17842", false, true},
		{"missing secret", "", "https://example.invalid/v1", "127.0.0.1:17842", false, false},
		{"provider secret reused", "synthetic-provider-secret", "https://example.invalid/v1", "127.0.0.1:17842", false, false},
		{"whitespace secret", "synthetic-local-secret\n", "https://example.invalid/v1", "127.0.0.1:17842", false, false},
		{"missing upstream", "synthetic-local-secret", "", "127.0.0.1:17842", false, false},
		{"public HTTP", "synthetic-local-secret", "http://example.invalid/v1", "127.0.0.1:17842", true, false},
		{"implicit loopback HTTP", "synthetic-local-secret", "http://127.0.0.1:8080/v1", "127.0.0.1:17842", false, false},
		{"explicit loopback HTTP", "synthetic-local-secret", "http://127.0.0.1:8080/v1", "127.0.0.1:17842", true, true},
		{"foreign listener", "synthetic-local-secret", "https://example.invalid/v1", "192.0.2.1:17842", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("RESPONSES_BRIDGE_CLIENT_SECRET", tc.secret)
			config, err := bridgeConfigFromEnv(tc.listen, tc.upstream, "synthetic-model", tc.allowHTTP)
			if (err == nil) != tc.valid {
				t.Fatalf("configuration accepted=%t want=%t", err == nil, tc.valid)
			}
			if err != nil {
				if strings.Contains(err.Error(), "synthetic-") || strings.Contains(err.Error(), "example.invalid") || len(err.Error()) > 256 {
					t.Fatal("configuration error contains private data or is unbounded")
				}
				if config.ClientSecret != "" || config.APIKey != "" {
					t.Fatal("invalid configuration returned credentials")
				}
				return
			}
			if config.ClientSecret != tc.secret || config.APIKey != "synthetic-provider-secret" || config.AllowedHost != tc.listen || config.AllowLoopbackHTTP != tc.allowHTTP {
				t.Fatal("environment credentials or boundary policy not wired to bridge")
			}
		})
	}
}
