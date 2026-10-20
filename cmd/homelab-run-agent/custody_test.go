package main

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/WilliamLi0623/codex-homelab/internal/resultcustody"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestW2CollectionRetainsLeaseAndBase(t *testing.T) {
	s, c := startFixture(t, "exit 0\n")
	if _, err := s.Start(c); err != nil {
		t.Fatal(err)
	}
	branchHarness(t, "git commit -q --allow-empty -m result")
	if err := s.Worker(c.RunID, c.Harness, c.Worktree); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.leasePath(c.Worktree)); err != nil {
		t.Error("finished without custody released lease", err)
	}
	out, err := s.Execute(Command{ProtocolVersion: 1, Action: "collect", RunID: c.RunID})
	if err != nil {
		t.Fatal(err)
	}
	var got collection
	if json.Unmarshal([]byte(out), &got) != nil {
		t.Fatal("invalid collect")
	}
	dest := t.TempDir()
	branchGit(t, dest, "init", "--bare", "--quiet")
	if err := fixtureGit("-C", dest, "bundle", "verify", filepath.Join(s.root, got.Bundle.Path)).Run(); err != nil {
		t.Error("bundle needs missing base", err)
	}
	if _, err := os.Stat(s.leasePath(c.Worktree)); err != nil {
		t.Error("collected without custody released lease", err)
	}
}

func TestW2BundleTransferSurvivesSourceLoss(t *testing.T) {
	s, c := startFixture(t, "exit 0\n")
	if _, err := s.Start(c); err != nil {
		t.Fatal(err)
	}
	branchHarness(t, "git commit -q --allow-empty -m result")
	if err := s.Worker(c.RunID, c.Harness, c.Worktree); err != nil {
		t.Fatal(err)
	}
	raw, err := s.Execute(Command{ProtocolVersion: 1, Action: "collect", RunID: c.RunID})
	if err != nil {
		t.Fatal(err)
	}
	var got collection
	if json.Unmarshal([]byte(raw), &got) != nil {
		t.Fatal("invalid collection")
	}
	r, err := s.read(c.RunID)
	if err != nil {
		t.Fatal(err)
	}
	receipt := bundleReceipt(r, got.Bundle)
	branchGit(t, c.Worktree, "commit", "--quiet", "--allow-empty", "-m", "later")
	raw2, err := s.Execute(Command{ProtocolVersion: 1, Action: "collect", RunID: c.RunID})
	if err != nil || raw2 != raw {
		t.Fatal("later branch changed frozen collection", err)
	}
	if err := os.RemoveAll(c.Worktree); err != nil {
		t.Fatal(err)
	}
	var data strings.Builder
	for offset := int64(0); offset < got.Bundle.Size; {
		size := int64(97)
		if size > got.Bundle.Size-offset {
			size = got.Bundle.Size - offset
		}
		cmd, err := ParseCommand(fmt.Sprintf("bundle --protocol-version 1 --run-id %s --offset %d --size %d --sha256 %s", c.RunID, offset, size, got.Bundle.SHA256))
		if err != nil {
			t.Fatal(err)
		}
		part, err := s.Execute(cmd)
		if err != nil || len(part) != int(size) {
			t.Fatal("bounded transfer failed", err)
		}
		data.WriteString(part)
		offset += size
	}
	fs, err := resultcustody.NewFilesystem(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := fs.Put(context.Background(), receipt, strings.NewReader(data.String())); err != nil {
		t.Fatal("independent import failed", err)
	}
	// Losing the entire native state is safe only after independent retention.
	if err := os.RemoveAll(s.root); err != nil {
		t.Fatal(err)
	}
	if got, err := fs.Read(context.Background(), receipt.Key); err != nil || got != receipt {
		t.Fatal("custody depended on worker", err)
	}
}
func TestW2BundleVerbBoundsAndTampering(t *testing.T) {
	s, c := startFixture(t, "exit 0\n")
	if _, err := s.Start(c); err != nil {
		t.Fatal(err)
	}
	branchHarness(t, "git status --porcelain")
	if err := s.Worker(c.RunID, c.Harness, c.Worktree); err != nil {
		t.Fatal(err)
	}
	raw, err := s.Execute(Command{ProtocolVersion: 1, Action: "collect", RunID: c.RunID})
	if err != nil {
		t.Fatal(err)
	}
	var got collection
	json.Unmarshal([]byte(raw), &got)
	for _, suffix := range []string{"--offset -1 --size 1", "--offset 01 --size 1", "--offset 0 --size 0", "--offset 0 --size 32769", "--size 1", "--offset 67108865 --size 1"} {
		if _, err := ParseCommand("bundle --protocol-version 1 --run-id " + c.RunID + " --sha256 " + got.Bundle.SHA256 + " " + suffix); err == nil {
			t.Fatal("invalid window accepted", suffix)
		}
	}
	if _, err := s.Execute(Command{ProtocolVersion: 1, Action: "bundle", RunID: c.RunID, Offset: 0, Size: 1, Digest: strings.Repeat("0", 64)}); err == nil {
		t.Fatal("foreign digest accepted")
	}
	if err := os.Truncate(filepath.Join(s.runDir(c.RunID), "result.bundle"), 4); err != nil {
		t.Fatal(err)
	}
	for _, verb := range []string{"collect", "bundle"} {
		if _, err := s.Execute(Command{ProtocolVersion: 1, Action: verb, RunID: c.RunID, Size: 1, Digest: got.Bundle.SHA256}); err == nil {
			t.Fatal("tampered artifact accepted", verb)
		}
	}
	if _, err := os.Stat(s.leasePath(c.Worktree)); err != nil {
		t.Fatal("tampered artifact released lease")
	}
}
