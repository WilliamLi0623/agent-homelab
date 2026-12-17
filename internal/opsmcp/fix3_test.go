package opsmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestFix3KnownSecretAuditFields(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.Secrets = []string{"inert-card-secret"}
	var audit bytes.Buffer
	s := NewServer(newFakeProxmox(), newFakeSSH(), cfg, NewAuditLogger(&audit))
	_, _ = s.CallTool(context.Background(), "get_run", json.RawMessage(`{"run_id":"inert-card-secret"}`))
	if strings.Contains(audit.String(), "inert-card-secret") {
		t.Fatalf("audit leaked known secret: %s", audit.String())
	}
}
