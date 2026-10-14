package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/WilliamLi0623/codex-homelab/internal/responsesbridge"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:17842", "loopback listen address")
	upstream := flag.String("upstream", os.Getenv("CCH_CHAT_URL"), "CC Hub Chat Completions base URL")
	model := flag.String("model", responsesbridge.DefaultModel, "allowed upstream model")
	allowLoopbackHTTP := flag.Bool("allow-loopback-http", false, "allow plaintext upstream HTTP on literal loopback for development")
	flag.Parse()
	config, err := bridgeConfigFromEnv(*listen, *upstream, *model, *allowLoopbackHTTP)
	if err != nil {
		log.Fatal(err)
	}
	bridge, err := responsesbridge.NewBridge(config)
	if err != nil {
		log.Fatal(err)
	}
	server := &http.Server{Addr: *listen, Handler: bridge, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 2 * time.Minute, IdleTimeout: 30 * time.Second}
	log.Printf("responses bridge listening on loopback")
	if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal("responses bridge listener failed")
	}
}

func bridgeConfigFromEnv(listen, upstream, model string, allowLoopbackHTTP bool) (responsesbridge.BridgeConfig, error) {
	config := responsesbridge.BridgeConfig{
		AllowedHost:       listen,
		ClientSecret:      os.Getenv("RESPONSES_BRIDGE_CLIENT_SECRET"),
		AllowLoopbackHTTP: allowLoopbackHTTP,
		UpstreamURL:       upstream,
		APIKey:            os.Getenv("CCH_API_KEY"),
		UserAgent:         strings.TrimSpace(os.Getenv("CCH_USER_AGENT")),
		Model:             model,
		UpstreamTimeout:   90 * time.Second,
	}
	if config.ClientSecret == "" {
		return responsesbridge.BridgeConfig{}, fmt.Errorf("RESPONSES_BRIDGE_CLIENT_SECRET is required")
	}
	if err := config.Validate(); err != nil {
		return responsesbridge.BridgeConfig{}, err
	}
	if err := validateCodingAgentUserAgent(config.UserAgent); err != nil {
		return responsesbridge.BridgeConfig{}, err
	}
	return config, nil
}

func validateCodingAgentUserAgent(value string) error {
	if !strings.HasPrefix(value, "codex_cli_rs/") || !strings.Contains(value, " (") || !strings.Contains(value, "; ") || !strings.Contains(value, ") ") {
		return fmt.Errorf("CCH_USER_AGENT must use the configured codex_cli_rs/<version> (<OS> <version>; <architecture>) <terminal> format")
	}
	return nil
}

func validateLoopback(address string) error {
	return responsesbridge.ValidateListenAddress(address)
}
