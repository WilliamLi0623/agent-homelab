//go:build linux

package opsmcp

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestX5EveryPinRequired(t *testing.T) {
	t.Parallel()
	env := trustEnv(t)
	marker := filepath.Join(t.TempDir(), "launched")
	env["HOMELAB_OPS_MCP_SSH_BINARY"] = filepath.Join(t.TempDir(), "ssh")
	if err := os.WriteFile(env["HOMELAB_OPS_MCP_SSH_BINARY"], []byte("#!/bin/sh\ntouch "+remoteQuote(marker)+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, pin := range []string{"WORKER_HOSTS_FILE", "SSH_KNOWN_HOSTS_FILE", "SSH_IDENTITY_FILE", "SSH_LOGIN_FILE", "PVE_CA_FILE", "CUSTODY_ROOT"} {
		t.Run(pin, func(t *testing.T) {
			missing := map[string]string{}
			for k, v := range env {
				missing[k] = v
			}
			delete(missing, "HOMELAB_OPS_MCP_"+pin)
			if _, err := LoadConfig(missing); err == nil {
				t.Fatal("missing pin accepted")
			}
		})
	}
	c, err := LoadConfig(env)
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewSSHExecutor(c)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	r := StartRunRequest{Budget: c.RunBudget, WorkerID: 3000, Host: "worker.example.invalid", Harness: HarnessCodex, Repo: "/work/example", BaseRef: strings.Repeat("a", 40), ObjectiveFile: "objective.md", ObjectiveSHA256: strings.Repeat("b", 64), CardID: "c1", IdempotencyKey: "c1:attempt:1:start"}
	for _, change := range []func(*Config){func(c *Config) { c.WorkerHosts = nil }, func(c *Config) { c.sshTrust.knownHosts = "" }, func(c *Config) { c.sshTrust.identity = "" }, func(c *Config) { c.sshTrust.login = "" }, func(c *Config) { c.PVERootCAs = nil }, func(c *Config) { c.CustodyRoot = "" }} {
		s.config = c
		change(&s.config)
		if err := s.validateStart(r); !errors.Is(err, ErrUnsupportedRunContract) {
			t.Fatal("incomplete private production validation", err)
		}
		if _, err := s.StartRun(context.Background(), r); !errors.Is(err, ErrUnsupportedRunContract) {
			t.Fatal("incomplete exported start", err)
		}
	}
	s.config = c
	if _, err := s.StartRun(context.Background(), r); !errors.Is(err, ErrUnsupportedRunContract) {
		t.Fatal("direct start without creation proof", err)
	}
	r.Host = "unbound.example.invalid"
	if s.validateStart(r) == nil {
		t.Fatal("wrong worker host accepted")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("refused pin launched SSH")
	}
}
