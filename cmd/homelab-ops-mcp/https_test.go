package main

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/WilliamLi0623/codex-homelab/internal/opsmcp"
)

func TestN01RunRejectsPlaintextBeforeOpeningAudit(t *testing.T) {
	for _, base := range []string{"http://pve-node.example.invalid:8006", "http://localhost:8006", "http://[::1]:8006"} {
		t.Run(base, func(t *testing.T) {
			configureEnv(t, base)
			var output bytes.Buffer
			err := run(strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n"), &output)
			if !errors.Is(err, opsmcp.ErrInvalidArguments) || output.Len() != 0 {
				t.Fatalf("plaintext configuration admitted: error=%v output bytes=%d", err, output.Len())
			}
			if _, err := os.Stat(os.Getenv("HOMELAB_OPS_MCP_AUDIT_PATH")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("audit sink opened before config refusal: %v", err)
			}
		})
	}
}
