//go:build linux

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/WilliamLi0623/codex-homelab/internal/opsmcp"
)

func TestX9MissingPins(t *testing.T) {
	runner := w9Build(t, t.TempDir(), "homelab-run-agent")
	ops := w9Build(t, t.TempDir(), "homelab-ops-mcp")
	for _, pin := range []string{"WORKER_HOSTS_FILE", "SSH_KNOWN_HOSTS_FILE", "SSH_IDENTITY_FILE", "SSH_LOGIN_FILE", "PVE_CA_FILE", "CUSTODY_ROOT"} {
		t.Run(pin, func(t *testing.T) {
			f := newX9Fixture(t, runner, ops, filepath.Join(t.TempDir(), "case"))
			f.prepare(f.create(1), 1)
			missing := map[string]string{}
			for k, v := range f.env {
				missing[k] = v
			}
			delete(missing, "HOMELAB_OPS_MCP_"+pin)
			if _, err := opsmcp.LoadConfig(missing); err == nil {
				t.Fatal("missing deployment pin accepted")
			}
			// A loaded pin disappearing must also close the fence, despite the SSH
			// constructor retaining its immutable copies of key and known-host bytes.
			path := f.env["HOMELAB_OPS_MCP_"+pin]
			if err := os.Rename(path, path+".unavailable"); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := os.Rename(path+".unavailable", path); err != nil {
					t.Error(err)
				}
			}()
			before := w9Read(t, f.cfg.StatePath)
			result, err := w9Call(t, f.server, "start_run", w9StartArgs(f.req))
			if err != nil || !result.IsError || result.Content[0].Text != opsmcp.ErrUnsupportedRunContract.Error() {
				t.Fatalf("missing pin opened start: %v / %v", result, err)
			}
			if !bytes.Equal(before, w9Read(t, f.cfg.StatePath)) {
				t.Fatal("missing pin wrote run intent")
			}
			f.effects(x9Created, 0, 0, 0, 0, 0)
		})
	}
}
