package main

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/opsmcp"
)

type startupInput struct{ reads int }

func (r *startupInput) Read([]byte) (int, error) {
	r.reads++
	return 0, errors.New("unexpected protocol read")
}

func TestX1InvalidTrustRefusesBeforeStdioAndAudit(t *testing.T) {
	for _, name := range []string{"WORKER_HOSTS_FILE", "SSH_KNOWN_HOSTS_FILE", "SSH_IDENTITY_FILE", "SSH_LOGIN_FILE", "PVE_CA_FILE", "CUSTODY_ROOT"} {
		for _, bad := range []string{"", "synthetic-sensitive-relative-path"} {
			t.Run(name+"/"+bad, func(t *testing.T) {
				configureEnv(t, "https://example.invalid")
				t.Setenv("HOMELAB_OPS_MCP_"+name, bad)
				stdin := &startupInput{}
				var stdout bytes.Buffer
				err := run(stdin, &stdout)
				var typed *opsmcp.ConfigError
				if !errors.As(err, &typed) || stdin.reads != 0 || stdout.Len() != 0 {
					t.Fatalf("startup accepted invalid trust: %v", err)
				}
				if strings.Contains(err.Error(), "synthetic-sensitive") {
					t.Fatal("input leaked")
				}
				if _, err := os.Stat(os.Getenv("HOMELAB_OPS_MCP_AUDIT_PATH")); !os.IsNotExist(err) {
					t.Fatal("invalid config created audit sink")
				}
			})
		}
	}
}
