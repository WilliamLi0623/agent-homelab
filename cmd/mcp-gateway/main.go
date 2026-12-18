package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/mcp"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

const defaultListenAddress = "127.0.0.1:8090"

const gatewayWriteTimeout = 2 * time.Minute

type gatewayConfig struct {
	ListenAddress   string
	DatabasePath    string
	AuthToken       string
	ControllerURL   string
	ControllerToken string
	// PrincipalsFile optionally names a JSON file of named principals; see
	// docs/integrations/hermes.md. Empty means the single default principal.
	PrincipalsFile string
	TLSCertFile    string
	TLSKeyFile     string
}

func main() {
	listenAddress := flag.String("listen", "", "private HTTP listen address; defaults to MCP_GATEWAY_LISTEN or loopback")
	databasePath := flag.String("database", "", "deprecated; production gateway uses the Controller API")
	authToken := flag.String("token", "", "Bearer token; defaults to MCP_GATEWAY_TOKEN")
	controllerURL := flag.String("controller", "", "Controller URL; defaults to MCP_GATEWAY_CONTROLLER_URL")
	controllerToken := flag.String("controller-token", "", "Controller service token; defaults to MCP_GATEWAY_CONTROLLER_TOKEN")
	tlsCert := flag.String("tls-cert", "", "TLS certificate PEM file; defaults to MCP_GATEWAY_TLS_CERT")
	tlsKey := flag.String("tls-key", "", "TLS private key PEM file; defaults to MCP_GATEWAY_TLS_KEY")
	flag.Parse()

	config, err := loadGatewayConfig(func(name string) string { return os.Getenv(name) }, *listenAddress, *databasePath, *authToken, *controllerURL, *controllerToken, *tlsCert, *tlsKey)
	if err != nil {
		log.Fatal(err)
	}
	handler, closeStore, err := newProductionHandler(config)
	if err != nil {
		log.Fatal(err)
	}
	defer closeStore()

	server := newGatewayHTTPServer(config.ListenAddress, handler)
	if config.TLSCertFile != "" {
		server.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		log.Printf("MCP gateway TLS listening on %s", config.ListenAddress)
		if err := server.ListenAndServeTLS(config.TLSCertFile, config.TLSKeyFile); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
		return
	}
	log.Printf("MCP gateway listening on %s", config.ListenAddress)
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

func newGatewayHTTPServer(address string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              address,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      gatewayWriteTimeout,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
}

func loadGatewayConfig(getenv func(string) string, flagListen, flagDatabase, flagToken string, controllerFlags ...string) (gatewayConfig, error) {
	listenAddress := strings.TrimSpace(flagListen)
	if listenAddress == "" {
		listenAddress = strings.TrimSpace(getenv("MCP_GATEWAY_LISTEN"))
	}
	if listenAddress == "" {
		listenAddress = defaultListenAddress
	}
	if err := validatePrivateListenAddress(listenAddress); err != nil {
		return gatewayConfig{}, err
	}

	databasePath := strings.TrimSpace(flagDatabase)
	if databasePath == "" {
		databasePath = strings.TrimSpace(getenv("MCP_GATEWAY_DATABASE"))
	}
	authToken := strings.TrimSpace(flagToken)
	if authToken == "" {
		authToken = strings.TrimSpace(getenv("MCP_GATEWAY_TOKEN"))
	}
	if authToken == "" {
		return gatewayConfig{}, fmt.Errorf("MCP_GATEWAY_TOKEN is required")
	}
	var flagController, flagControllerToken string
	if len(controllerFlags) > 0 {
		flagController = controllerFlags[0]
	}
	if len(controllerFlags) > 1 {
		flagControllerToken = controllerFlags[1]
	}
	controllerURL := strings.TrimSpace(flagController)
	if controllerURL == "" {
		controllerURL = strings.TrimSpace(getenv("MCP_GATEWAY_CONTROLLER_URL"))
	}
	controllerToken := flagControllerToken
	if controllerToken == "" {
		controllerToken = getenv("MCP_GATEWAY_CONTROLLER_TOKEN")
	}
	principalsFile := strings.TrimSpace(getenv("MCP_GATEWAY_PRINCIPALS_FILE"))
	var flagTLSCert, flagTLSKey string
	if len(controllerFlags) > 2 {
		flagTLSCert = controllerFlags[2]
	}
	if len(controllerFlags) > 3 {
		flagTLSKey = controllerFlags[3]
	}
	tlsCert := strings.TrimSpace(flagTLSCert)
	if tlsCert == "" {
		tlsCert = strings.TrimSpace(getenv("MCP_GATEWAY_TLS_CERT"))
	}
	tlsKey := strings.TrimSpace(flagTLSKey)
	if tlsKey == "" {
		tlsKey = strings.TrimSpace(getenv("MCP_GATEWAY_TLS_KEY"))
	}
	if (tlsCert == "") != (tlsKey == "") {
		return gatewayConfig{}, fmt.Errorf("MCP_GATEWAY_TLS_CERT and MCP_GATEWAY_TLS_KEY must be set together")
	}
	return gatewayConfig{ListenAddress: listenAddress, DatabasePath: databasePath, AuthToken: authToken, ControllerURL: controllerURL, ControllerToken: controllerToken, PrincipalsFile: principalsFile, TLSCertFile: tlsCert, TLSKeyFile: tlsKey}, nil
}

func validatePrivateListenAddress(address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil || strings.TrimSpace(host) == "" {
		return fmt.Errorf("MCP gateway listen address must include a private host and port")
	}
	host = strings.Trim(host, "[]")
	if host == "*" {
		return fmt.Errorf("MCP gateway must not listen on all interfaces")
	}
	// Compare parsed addresses, not spellings: [::0], [0:0:0:0:0:0:0:0],
	// [::ffff:0.0.0.0] and a zoned [::%eth0] all bind every interface.
	if address, err := netip.ParseAddr(host); err == nil {
		if address.WithZone("").Unmap().IsUnspecified() {
			return fmt.Errorf("MCP gateway must not listen on all interfaces")
		}
		return nil
	}
	// A host that is not a canonical address but starts like a number (0,
	// 0x0, 00.0.0.0, 0.0) is a legacy numeric form the system resolver may
	// read as an address, including the wildcard. Refuse it as ambiguous.
	if host[0] >= '0' && host[0] <= '9' && strings.Trim(strings.ToLower(host), "0123456789abcdefx.") == "" {
		return fmt.Errorf("MCP gateway listen address must be a canonical address or a host name")
	}
	return nil
}

func newHandler(config gatewayConfig) (http.Handler, func(), error) {
	// The loader trims the token with strings.TrimSpace; trim here too so callers
	// that build a config by hand agree with it, and refuse a token that is empty.
	config.AuthToken = strings.TrimSpace(config.AuthToken)
	if config.AuthToken == "" {
		return nil, nil, fmt.Errorf("MCP_GATEWAY_TOKEN is required")
	}
	database, err := store.Open(config.DatabasePath)
	if err != nil {
		return nil, nil, fmt.Errorf("open controller store: %w", err)
	}
	server := mcp.NewServer(database)
	if config.ControllerURL != "" {
		client, err := mcp.NewControllerClient(config.ControllerURL, config.ControllerToken, database)
		if err != nil {
			_ = database.Close()
			return nil, nil, fmt.Errorf("configure Controller client: %w", err)
		}
		server = mcp.NewServerWithDispatcherAndMessageSender(database, client, client)
	}
	auth := bearerAuthenticator{token: config.AuthToken}
	if config.PrincipalsFile != "" {
		credentials, err := mcp.LoadPrincipalsFile(config.PrincipalsFile, config.AuthToken, server.ToolNames())
		if err != nil {
			_ = database.Close()
			return nil, nil, fmt.Errorf("load MCP_GATEWAY_PRINCIPALS_FILE: %w", err)
		}
		auth.principals = credentials
	}
	transport := mcp.NewTransport(server, auth)
	return transport, func() {
		if err := database.Close(); err != nil {
			log.Printf("close controller store: %v", err)
		}
	}, nil
}

// bearerAuthenticator maps a bearer token to a principal. The shared token is
// the default principal with every tool; each file principal is matched by the
// SHA-256 of its token.
type bearerAuthenticator struct {
	token      string
	principals []mcp.PrincipalCredential
	// compare defaults to subtle.ConstantTimeCompare; tests replace it to
	// prove every credential is compared on every request.
	compare func(a, b []byte) int
}

func (a bearerAuthenticator) Authenticate(request *http.Request) error {
	_, err := a.AuthenticatePrincipal(request)
	return err
}

// AuthenticatePrincipal compares the SHA-256 of the presented token against the
// default token's hash and every principal hash, always visiting all of them,
// so neither token length nor the matching position shows in the timing. Every
// failure returns the same ErrUnauthorized.
func (a bearerAuthenticator) AuthenticatePrincipal(request *http.Request) (*mcp.Principal, error) {
	value := request.Header.Get("Authorization")
	const prefix = "Bearer "
	if !strings.HasPrefix(value, prefix) {
		return nil, mcp.ErrUnauthorized
	}
	// strings.TrimSpace is the trimming the token loader applies, so both sides
	// agree on what the secret is. A credential that is empty after trimming
	// (including Unicode whitespace such as U+00A0, U+2003, U+3000) carries no
	// secret and is refused before any comparison, whatever the hashes are.
	presented := strings.TrimSpace(strings.TrimPrefix(value, prefix))
	if presented == "" {
		return nil, mcp.ErrUnauthorized
	}
	compare := a.compare
	if compare == nil {
		compare = subtle.ConstantTimeCompare
	}
	provided := sha256.Sum256([]byte(presented))
	defaultHash := sha256.Sum256([]byte(a.token))
	var matched *mcp.Principal
	if compare(provided[:], defaultHash[:]) == 1 {
		matched = mcp.DefaultPrincipal()
	}
	for index := range a.principals {
		if compare(provided[:], a.principals[index].TokenSHA256[:]) == 1 {
			matched = a.principals[index].Principal
		}
	}
	if matched == nil {
		return nil, mcp.ErrUnauthorized
	}
	return matched, nil
}
