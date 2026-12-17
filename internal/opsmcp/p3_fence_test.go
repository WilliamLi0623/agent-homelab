package opsmcp

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func p3Client(t *testing.T, body string) (*ForcedSSH, StartRunRequest) {
	t.Helper()
	cfg := testConfig(t)
	cfg.SSHHosts = []string{"pve-node"}
	cfg.SSHBinary = filepath.Join(t.TempDir(), "fake-ssh")
	if err := os.WriteFile(cfg.SSHBinary, []byte("#!/bin/sh\n"+body), 0700); err != nil {
		t.Fatal(err)
	}
	s, err := newFixtureSSHExecutor(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	r := StartRunRequest{Budget: testBudget(), WorkerID: 3000, ObjectiveSHA256: strings.Repeat("a", 64), Host: "pve-node", Harness: HarnessCodex, Repo: "/work/example", BaseRef: strings.Repeat("a", 40), ObjectiveFile: "objective.md", CardID: "c1", IdempotencyKey: "c1:attempt:1:start"}
	if err := s.pin(r); err != nil {
		t.Fatal(err)
	}
	return s, r
}

func TestP3PrivateRecordCannotSettle(t *testing.T) {
	t.Parallel()
	s, r := p3Client(t, "exit 0\n")
	b, _ := json.Marshal(map[string]any{"ID": runIdentity(r), "Worktree": r.Repo, "Harness": r.Harness, "State": "finished", "exit_code": 0})
	if _, err := decodePlatformRun(b, r); err == nil {
		t.Fatal("private-shaped record settled without public contract or artifact custody")
	}
	if err := os.WriteFile(s.config.SSHBinary, []byte("#!/bin/sh\nprintf '%s' "+remoteQuote(string(b))), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CollectRun(context.Background(), runIdentity(r), "c1:attempt:1:collect"); err == nil {
		t.Fatal("collection accepted a terminal status without retained objects")
	}
}

func TestP3NativeTailCannotInventAttempt(t *testing.T) {
	t.Parallel()
	s, r := p3Client(t, "exit 0\n")
	b := `{"sequence":1,"time":"2026-10-15T00:00:00Z","kind":"started","run_id":"` + runIdentity(r) + `","state":"starting","bytes":0,"lines":0,"truncated":false,"outcome_uncertain":false}` + "\n"
	if err := os.WriteFile(s.config.SSHBinary, []byte("#!/bin/sh\nprintf '%s' "+remoteQuote(b)), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.tailRun(context.Background(), runIdentity(r), 50); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal("native telemetry silently lost or fabricated an attempt", err)
	}
}

func TestP3CommandFenceAndSSHPolicy(t *testing.T) {
	s, r := p3Client(t, "printf contacted\n")
	for _, action := range []string{"start", "cancel", "collect", "destroy", "__worker", "status;exit"} {
		if b, err := s.command(context.Background(), r, action); err == nil || len(b) != 0 {
			t.Errorf("action %q crossed read-only fence", action)
		}
	}
	body := `test "$PATH" = /usr/bin:/bin || exit 1
test "$LANG" = C || exit 1
test -z "$WP6_SYNTHETIC_SECRET$SSH_AUTH_SOCK$OPENAI_API_KEY" || exit 1
printf '%s\n' "$@"
`
	t.Setenv("WP6_SYNTHETIC_SECRET", "synthetic-private-value")
	t.Setenv("OPENAI_API_KEY", "synthetic-provider-value")
	t.Setenv("SSH_AUTH_SOCK", "/synthetic/socket")
	if err := os.WriteFile(s.config.SSHBinary, []byte("#!/bin/sh\n"+body), 0700); err != nil {
		t.Fatal(err)
	}
	b, err := s.command(context.Background(), r, "status")
	if err != nil {
		t.Fatal(err)
	}
	for _, option := range []string{"-F\n" + os.DevNull, "BatchMode=yes", "StrictHostKeyChecking=yes", "ClearAllForwardings=yes", "ForwardAgent=no", "ForwardX11=no", "PermitLocalCommand=no", "ProxyCommand=none", "ProxyJump=none", "ControlPath=none"} {
		if !strings.Contains(string(b), option+"\n") {
			t.Errorf("missing SSH policy option %s", option)
		}
	}
}

func TestP3TransportBoundsInheritedPipe(t *testing.T) {
	t.Parallel()
	s, r := p3Client(t, "sleep 3 &\nexit 0\n")
	start := time.Now()
	_, err := s.command(context.Background(), r, "status")
	if !errors.Is(err, ErrOutcomeUncertain) || time.Since(start) > 2*time.Second {
		t.Fatal("descendant-held transport pipe was not bounded", err)
	}
}

func TestP3PinCorruptionDoesNotContactPeer(t *testing.T) {
	t.Parallel()
	s, r := p3Client(t, "exit 0\n")
	marker := filepath.Join(t.TempDir(), "contacted")
	if err := os.WriteFile(s.config.SSHBinary, []byte("#!/bin/sh\ntouch "+remoteQuote(marker)+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	canonical, _ := json.Marshal(r)
	for name, data := range map[string][]byte{
		"corrupt":           []byte("{"),
		"duplicate":         []byte(strings.Replace(string(canonical), `"CardID":"c1"`, `"CardID":"c2","CardID":"c1"`, 1)),
		"unknown":           []byte(strings.Replace(string(canonical), `"CardID":"c1"`, `"CardID":"c1","ContractVersion":2`, 1)),
		"changed-objective": []byte(strings.Replace(string(canonical), "objective.md", "other.md", 1)),
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(s.recordPath(runIdentity(r)), data, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := s.observeRun(context.Background(), runIdentity(r)); !errors.Is(err, ErrOutcomeUncertain) {
				t.Fatal(err)
			}
		})
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("corrupt pin contacted peer")
	}
}
