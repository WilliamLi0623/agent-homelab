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
	t.Parallel()
	cfg := testConfig(t)
	cfg.SSHHosts = []string{"pve-node"}
	cfg.VM101Host = "pve-node"
	cfg.SSHBinary = filepath.Join(t.TempDir(), "fake-ssh")
	req := StartRunRequest{Budget: testBudget(), WorkerID: 3000, ObjectiveSHA256: strings.Repeat("a", 64), Host: "pve-node", Harness: HarnessCodex, Repo: "/work/example", BaseRef: strings.Repeat("a", 40), ObjectiveFile: "objective.md", CardID: "c1", IdempotencyKey: "c1:attempt:1:start"}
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
	s, err := newFixtureSSHExecutor(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.StartRun(context.Background(), req); !errors.Is(err, ErrUnsupportedRunContract) {
		t.Fatal(err)
	}
	// The old private-record fixture is not the public P3 contract. It must
	// neither settle an operation nor authorize collection after restart.
	if err = s.pin(req); err != nil {
		t.Fatal(err)
	}
	id := runIdentity(req)
	if _, err := s.GetRun(context.Background(), id); !errors.Is(err, ErrUnsupportedRunContract) {
		t.Fatal(err)
	}
	restarted, _ := newFixtureSSHExecutor(t, cfg)
	if _, err = restarted.FindRun(context.Background(), req); !errors.Is(err, ErrUnsupportedRunContract) {
		t.Fatal(err)
	}
	if _, err = restarted.GetRun(context.Background(), id); !errors.Is(err, ErrUnsupportedRunContract) {
		t.Fatal(err)
	}
	platform["ID"] = "wrong"
	write(platform)
	if _, err = s.GetRun(context.Background(), id); !errors.Is(err, ErrUnsupportedRunContract) {
		t.Fatal("foreign record accepted", err)
	}
	platform["ID"] = id
	platform["State"] = "finished"
	platform["exit_code"] = 0
	write(platform)
	if c, err := s.CollectRun(context.Background(), id, "c1:attempt:1:collect"); !errors.Is(err, ErrUnsupportedRunContract) {
		t.Fatal(c, err)
	}
	if err = os.WriteFile(cfg.SSHBinary, []byte("#!/bin/sh\nhead -c 600000 /dev/zero\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err = s.tailRun(context.Background(), id, 1000000); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal("unbounded reply accepted", err)
	}
	if strings.Contains(remoteQuote("a';touch x;#"), "'a';touch") {
		t.Fatal("unsafe remote quoting")
	}
}
