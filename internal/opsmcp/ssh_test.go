package opsmcp

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestForcedSSHUsesPinnedP3RecordAndBoundedRead(t *testing.T) {
	cfg := testConfig(t)
	cfg.SSHHosts = []string{"pve-node"}
	cfg.VM101Host = "pve-node"
	cfg.SSHBinary = filepath.Join(t.TempDir(), "fake-ssh")
	req := StartRunRequest{Host: "pve-node", Harness: HarnessCodex, Repo: "/work/example", BaseRef: "main", ObjectiveFile: "objective.md", CardID: "c1", IdempotencyKey: "c1:start"}
	platform := map[string]any{"ID": runIdentity(req), "Worktree": req.Repo, "Harness": string(req.Harness), "State": "running"}
	write := func(v map[string]any) {
		t.Helper()
		b, _ := json.Marshal(v)
		script := "#!/bin/sh\nprintf '%s' " + remoteQuote(string(b)) + "\n"
		if err := os.WriteFile(cfg.SSHBinary, []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write(platform)
	s, err := NewSSHExecutor(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.StartRun(context.Background(), req); !errors.Is(err, ErrUnsupportedRunContract) {
		t.Fatal(err)
	}
	// Reading a previously pinned run remains supported; no new start is allowed.
	if err = s.pin(req); err != nil {
		t.Fatal(err)
	}
	first, err := s.GetRun(context.Background(), runIdentity(req))
	if err != nil || first.RunID != runIdentity(req) {
		t.Fatal(first, err)
	}
	restarted, _ := NewSSHExecutor(cfg)
	if _, err = restarted.FindRun(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if _, err = restarted.GetRun(context.Background(), first.RunID); err != nil {
		t.Fatal(err)
	}
	platform["ID"] = "wrong"
	write(platform)
	if _, err = s.GetRun(context.Background(), first.RunID); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal("foreign record accepted", err)
	}
	platform["ID"] = first.RunID
	platform["State"] = "finished"
	platform["exit_code"] = 0
	write(platform)
	if c, err := s.CollectRun(context.Background(), first.RunID, "c1:collect"); err != nil || c.Status != RunStatusDone {
		t.Fatal(c, err)
	}
	if err = os.WriteFile(cfg.SSHBinary, []byte("#!/bin/sh\nhead -c 70000 /dev/zero\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err = s.TailRun(context.Background(), first.RunID, 1000000); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal("unbounded reply accepted", err)
	}
	if strings.Contains(remoteQuote("a';touch x;#"), "'a';touch") {
		t.Fatal("unsafe remote quoting")
	}
}
