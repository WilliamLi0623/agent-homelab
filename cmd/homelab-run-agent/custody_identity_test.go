package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/resultcustody"
)

func TestW2NativeCustodyIdentityDomain(t *testing.T) {
	for _, tc := range []struct {
		name   string
		card   int
		run    int
		format string
	}{
		{"card64", 64, 3, "sha1"},
		{"card65", 65, 3, "sha1"},
		{"card96", 96, 3, "sha1"},
		{"run64", 2, 64, "sha1"},
		{"sha256", 2, 3, "sha256"},
		{"upper-bounds", 96, 64, "sha256"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, c := startFixture(t, "exit 0\n")
			if tc.format == "sha256" {
				c.Worktree = t.TempDir()
				s.roots = append(s.roots, c.Worktree)
				branchGit(t, c.Worktree, "init", "--quiet", "--template=", "--object-format=sha256", "-b", "run")
				for _, kv := range [][2]string{
					{"user.name", "Fixture"}, {"user.email", "fixture@example.invalid"},
					{"commit.gpgsign", "false"}, {"core.hooksPath", os.DevNull},
				} {
					branchGit(t, c.Worktree, "config", "--local", kv[0], kv[1])
				}
				if err := os.WriteFile(filepath.Join(c.Worktree, "fixture.txt"), []byte("synthetic base\n"), 0600); err != nil {
					t.Fatal(err)
				}
				branchGit(t, c.Worktree, "add", "fixture.txt")
				branchGit(t, c.Worktree, "commit", "--quiet", "-m", "base")
				c = boundCommand(t, c)
			}
			c.Request.CardID = strings.Repeat("c", tc.card)
			c.RunID = strings.Repeat("r", tc.run)
			c.Request.RunID = c.RunID
			if tc.name == "upper-bounds" {
				c.Request.Attempt = 2147483647
				s.workerID, c.Request.WorkerID = 3899, 3899
				// A 256-character branch suffix with filesystem-safe components.
				branchGit(t, c.Worktree, "branch", "-m", strings.Repeat("b", 128)+"/"+strings.Repeat("b", 127))
			}
			if err := c.Request.Validate(); err != nil {
				t.Fatal("W1 refused valid fixture", err)
			}
			if _, err := s.Start(c); err != nil {
				t.Fatal("start", err)
			}
			branchHarness(t, "git commit -q --allow-empty -m result")
			if err := s.Worker(c.RunID, c.Harness, c.Worktree); err != nil {
				t.Fatal("worker", err)
			}
			r, err := s.read(c.RunID)
			if err != nil || r.State != "finished" || r.ResultCommit == r.Base {
				t.Fatal("worker did not retain a new result", err)
			}
			collect := Command{ProtocolVersion: 1, Action: "collect", RunID: c.RunID}
			raw, err := s.Execute(collect)
			if err != nil {
				t.Fatal("collect", err)
			}
			var got collection
			if err := json.Unmarshal([]byte(raw), &got); err != nil {
				t.Fatal(err)
			}
			receipt, err := s.readBundle(r)
			if err != nil || receipt.CardID != c.Request.CardID || receipt.RunID != c.RunID ||
				receipt.Attempt != c.Request.Attempt || receipt.RequestHash != c.Request.Hash() ||
				receipt.Base != c.Request.Base || receipt.Result != r.ResultCommit {
				t.Fatal("export lost W1 identity", err)
			}
			repeated, err := s.Execute(collect)
			if err != nil || repeated != raw {
				t.Fatal("sealed export was not repeatable", err)
			}
			var data strings.Builder
			for offset := int64(0); offset < got.Bundle.Size; {
				size := min(int64(maxLine), got.Bundle.Size-offset)
				part, err := s.Execute(Command{ProtocolVersion: 1, Action: "bundle", RunID: c.RunID,
					Offset: offset, Size: int(size), Digest: got.Bundle.SHA256})
				if err != nil || len(part) != int(size) {
					t.Fatal("bundle transfer", err)
				}
				data.WriteString(part)
				offset += size
			}
			storage, err := resultcustody.NewFilesystem(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err := storage.Put(context.Background(), receipt, strings.NewReader(data.String())); err != nil {
				t.Fatal("independent storage", err)
			}
			if retained, err := storage.Read(context.Background(), receipt.Key); err != nil || retained != receipt {
				t.Fatal("custody readback lost identity", err)
			}
			if lease, err := os.ReadFile(s.leasePath(c.Worktree)); err != nil || string(lease) != c.RunID {
				t.Fatal("source-only collection released native lease", err)
			}
		})
	}
}

func TestW2NativeCustodyRefusesInvalidIdentity(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"card97", "run65", "attempt-zero", "attempt-overflow", "worker-low", "worker-high"} {
		t.Run(field, func(t *testing.T) {
			s, c := startFixture(t, "exit 0\n")
			switch field {
			case "card97":
				c.Request.CardID = strings.Repeat("c", 97)
			case "run65":
				c.RunID = strings.Repeat("r", 65)
				c.Request.RunID = c.RunID
			case "attempt-zero":
				c.Request.Attempt = 0
			case "attempt-overflow":
				c.Request.Attempt = 2147483648
			case "worker-low":
				s.workerID, c.Request.WorkerID = 2999, 2999
			case "worker-high":
				s.workerID, c.Request.WorkerID = 3900, 3900
			}
			if c.Request.Validate() == nil {
				t.Fatal("W1 accepted invalid fixture")
			}
			if _, err := s.Start(c); err == nil {
				t.Fatal("invalid identity started")
			}
			if _, err := os.Stat(s.recordPath(c.RunID)); !os.IsNotExist(err) {
				t.Fatal("invalid identity wrote intent", err)
			}
			if out, err := s.Execute(Command{ProtocolVersion: 1, Action: "collect", RunID: c.RunID}); err == nil || out != "" {
				t.Fatal("invalid identity collected")
			}
		})
	}
}
