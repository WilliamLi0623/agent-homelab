package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"net/http"
	"strings"

	"github.com/WilliamLi0623/agent-homelab/internal/mcp"
)

// newProductionHandler has no local store: Controller owns all task writes,
// cancellation, continuation identity and lifecycle decisions.
func newProductionHandler(config gatewayConfig) (http.Handler, func(), error) {
	config.AuthToken = strings.TrimSpace(config.AuthToken)
	if config.AuthToken == "" {
		return nil, nil, errors.New("MCP_GATEWAY_TOKEN is required")
	}
	if config.AuthToken == config.ControllerToken {
		return nil, nil, errors.New("gateway and Controller credentials must differ")
	}
	client, err := mcp.NewRemoteController(config.ControllerURL, config.ControllerToken)
	if err != nil {
		return nil, nil, err
	}
	server, err := mcp.NewRemoteServer(client)
	if err != nil {
		return nil, nil, err
	}
	auth := bearerAuthenticator{token: config.AuthToken}
	if config.PrincipalsFile != "" {
		credentials, err := mcp.LoadPrincipalsFile(config.PrincipalsFile, config.AuthToken, server.ToolNames())
		if err != nil {
			return nil, nil, err
		}
		upstream := sha256.Sum256([]byte(config.ControllerToken))
		for _, credential := range credentials {
			if subtle.ConstantTimeCompare(upstream[:], credential.TokenSHA256[:]) == 1 {
				return nil, nil, errors.New("gateway principal must not reuse the Controller credential")
			}
			if credential.ControllerToken != "" {
				credSum := sha256.Sum256([]byte(credential.ControllerToken))
				for _, peer := range credentials {
					if subtle.ConstantTimeCompare(credSum[:], peer.TokenSHA256[:]) == 1 {
						return nil, nil, errors.New("gateway principal must not reuse a Controller principal credential")
					}
				}
			}
		}
		auth.principals = credentials
	}
	transport := mcp.NewTransport(server, productionAuthenticator{auth})
	transport.EnableRateLimits(mcp.DefaultGatewayRateLimitConfig())
	return transport, func() {}, nil
}

type productionAuthenticator struct{ bearerAuthenticator }

func (a productionAuthenticator) AuthenticatePrincipal(r *http.Request) (*mcp.Principal, error) {
	var values []string
	for name, v := range r.Header {
		if strings.EqualFold(name, "Authorization") {
			values = append(values, v...)
		}
	}
	if len(values) != 1 {
		return nil, mcp.ErrUnauthorized
	}
	return a.bearerAuthenticator.AuthenticatePrincipal(r)
}

func (a productionAuthenticator) Authenticate(r *http.Request) error {
	_, err := a.AuthenticatePrincipal(r)
	return err
}
