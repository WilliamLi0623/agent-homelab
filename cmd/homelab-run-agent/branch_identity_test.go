package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func branchGit(t *testing.T, work string, args ...string) string {
	t.Helper()
	out, err := fixtureGit(append([]string{"-C", work}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("fixture Git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

func branchHarness(t *testing.T, body string) {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	script := "#!/bin/sh\nset -eu\ngit() { " + shellQuote(realGit) + " \"$@\"; }\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func requireUncertainBranchResult(t *testing.T, s *Store, c Command, workerErr error) {
	t.Helper()
	if workerErr == nil {
		t.Error("worker accepted an unresolved or mismatched branch identity")
	}
	r, err := s.read(c.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if r.State != "outcome_uncertain" || r.ResultCommit != "" {
		t.Errorf("invalid result persisted: state=%s result=%s", r.State, r.ResultCommit)
	}
	lease, err := os.ReadFile(s.leasePath(c.Worktree))
	if err != nil || string(lease) != c.RunID {
		t.Error("uncertain completion lost its lease", err)
	}
	for _, verb := range []string{"status", "reconcile"} {
		out, err := s.Execute(Command{ProtocolVersion: 1, Action: verb, RunID: c.RunID})
		var status runStatus
		if err != nil || json.Unmarshal([]byte(out), &status) != nil || !status.OutcomeUncertain || status.ResultCommit != "" {
			t.Errorf("%s published an invalid result", verb)
		}
	}
	if out, err := s.Execute(Command{ProtocolVersion: 1, Action: "collect", RunID: c.RunID}); err == nil || out != "" {
		t.Error("uncertain completion published a collection")
	}
	if _, err := os.Stat(filepath.Join(s.runDir(c.RunID), "result.bundle")); !os.IsNotExist(err) {
		t.Error("uncertain completion created an artifact", err)
	}
	events, err := s.readEvents(c.RunID)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		if event.State == "finished" {
			t.Error("invalid completion published a finished event")
		}
	}
	c.RunID = "two"
	c.Request.RunID = c.RunID
	if _, err := s.Start(c); err == nil {
		t.Error("uncertain completion admitted another worktree writer")
	}
}

// Adapted from the supplied RV5 reviewer reproduction: the harness only checks
// out an existing descendant on another branch, without making any commit.
func TestRV5BranchChangedBeforeCompletion(t *testing.T) {
	s, c := startFixture(t, "exit 0\n")
	base := branchGit(t, c.Worktree, "rev-parse", "HEAD")
	branchGit(t, c.Worktree, "checkout", "-q", "-b", "foreign")
	branchGit(t, c.Worktree, "commit", "-q", "--allow-empty", "-m", "foreign result")
	foreign := branchGit(t, c.Worktree, "rev-parse", "HEAD")
	branchGit(t, c.Worktree, "checkout", "-q", "run")
	r, err := s.Start(c)
	if err != nil || r.Base != base {
		t.Fatal("recorded base mismatch", err)
	}
	branchHarness(t, "git checkout -q foreign")
	requireUncertainBranchResult(t, s, c, s.Worker(c.RunID, c.Harness, c.Worktree))
	if branchGit(t, c.Worktree, "rev-parse", "refs/heads/run") != base || branchGit(t, c.Worktree, "rev-parse", "HEAD") != foreign {
		t.Fatal("reproduction did not leave the run branch at base and HEAD at the foreign descendant")
	}
}

func TestBranchIdentityCompletion(t *testing.T) {
	for _, tc := range []struct {
		name    string
		prepare func(*testing.T, string) string
	}{
		{"detached-base", func(t *testing.T, work string) string { return "git checkout -q --detach HEAD" }},
		{"foreign-no-commit", func(t *testing.T, work string) string {
			branchGit(t, work, "branch", "foreign")
			return "git checkout -q foreign"
		}},
		{"foreign-new-commit", func(t *testing.T, work string) string {
			branchGit(t, work, "branch", "foreign")
			return "git checkout -q foreign\ngit commit -q --allow-empty -m 'foreign new result'"
		}},
		{"recorded-ref-rewound", func(t *testing.T, work string) string {
			parent := branchGit(t, work, "rev-parse", "HEAD")
			branchGit(t, work, "commit", "-q", "--allow-empty", "-m", "recorded base")
			return "git update-ref refs/heads/run " + parent
		}},
		{"recorded-ref-unrelated", func(t *testing.T, work string) string {
			branchGit(t, work, "checkout", "-q", "--orphan", "foreign")
			branchGit(t, work, "commit", "-q", "-m", "unrelated root")
			foreign := branchGit(t, work, "rev-parse", "HEAD")
			branchGit(t, work, "checkout", "-q", "run")
			return "git update-ref refs/heads/run " + foreign
		}},
		{"recorded-ref-deleted", func(t *testing.T, work string) string { return "git update-ref -d refs/heads/run" }},
		{"indirect-head", func(t *testing.T, work string) string {
			return "git symbolic-ref refs/heads/alias refs/heads/run\ngit symbolic-ref HEAD refs/heads/alias"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, c := startFixture(t, "exit 0\n")
			body := tc.prepare(t, c.Worktree)
			c = boundCommand(t, c)
			if _, err := s.Start(c); err != nil {
				t.Fatal(err)
			}
			branchHarness(t, body)
			requireUncertainBranchResult(t, s, c, s.Worker(c.RunID, c.Harness, c.Worktree))
		})
	}
}

func TestBranchIdentityNormalCompletionAndCollection(t *testing.T) {
	for _, body := range []string{"git commit -q --allow-empty -m 'own result'", "git status --porcelain"} {
		t.Run(body, func(t *testing.T) {
			s, c := startFixture(t, "exit 0\n")
			if _, err := s.Start(c); err != nil {
				t.Fatal(err)
			}
			branchHarness(t, body)
			if err := s.Worker(c.RunID, c.Harness, c.Worktree); err != nil {
				t.Fatal(err)
			}
			r, err := s.read(c.RunID)
			if err != nil || r.State != "finished" || r.ExitCode == nil || *r.ExitCode != 0 || !r.Quiescent {
				t.Fatal("normal run did not finish", err)
			}
			if r.ResultCommit != branchGit(t, c.Worktree, "rev-parse", r.Branch) {
				t.Fatal("result differs from recorded branch tip")
			}
			if _, err := os.Stat(s.leasePath(c.Worktree)); !os.IsNotExist(err) {
				t.Fatal("normal completion retained its lease", err)
			}
			for i := 0; i < 2; i++ {
				out, err := s.Execute(Command{ProtocolVersion: 1, Action: "collect", RunID: c.RunID})
				var payload collection
				if err != nil || json.Unmarshal([]byte(out), &payload) != nil || payload.Run.ResultCommit != r.ResultCommit {
					t.Fatal("normal result could not be collected", err)
				}
				heads := branchGit(t, c.Worktree, "bundle", "list-heads", filepath.Join(s.root, payload.Bundle.Path))
				if heads != r.ResultCommit+" "+r.Branch {
					t.Fatal("bundle identity differs from immutable result")
				}
			}
		})
	}
}

func TestBranchIdentityCollectionRechecksImmutableResult(t *testing.T) {
	for _, mutation := range []string{"detached", "foreign-same-tip", "foreign-descendant", "advanced", "rewound", "missing"} {
		t.Run(mutation, func(t *testing.T) {
			s, c := startFixture(t, "exit 0\n")
			if _, err := s.Start(c); err != nil {
				t.Fatal(err)
			}
			branchHarness(t, "git commit -q --allow-empty -m 'own result'")
			if err := s.Worker(c.RunID, c.Harness, c.Worktree); err != nil {
				t.Fatal(err)
			}
			r, err := s.read(c.RunID)
			if err != nil {
				t.Fatal(err)
			}
			switch mutation {
			case "detached":
				branchGit(t, c.Worktree, "checkout", "-q", "--detach", "HEAD")
			case "foreign-same-tip", "foreign-descendant":
				branchGit(t, c.Worktree, "checkout", "-q", "-b", "foreign")
				if mutation == "foreign-descendant" {
					branchGit(t, c.Worktree, "commit", "-q", "--allow-empty", "-m", "foreign result")
				}
			case "advanced":
				branchGit(t, c.Worktree, "commit", "-q", "--allow-empty", "-m", "later result")
			case "rewound":
				branchGit(t, c.Worktree, "update-ref", r.Branch, r.Base)
			case "missing":
				branchGit(t, c.Worktree, "update-ref", "-d", r.Branch)
			}
			before := branchGit(t, c.Worktree, "for-each-ref")
			for i := 0; i < 2; i++ {
				out, err := s.Execute(Command{ProtocolVersion: 1, Action: "collect", RunID: c.RunID})
				if err == nil || out != "" {
					t.Error("collection accepted changed branch/result identity")
				}
			}
			if _, err := os.Stat(filepath.Join(s.runDir(c.RunID), "result.bundle")); !os.IsNotExist(err) {
				t.Error("identity mismatch created a bundle", err)
			}
			if branchGit(t, c.Worktree, "for-each-ref") != before {
				t.Error("collection changed live refs")
			}
			after, err := s.read(c.RunID)
			if err != nil || after.ResultCommit != r.ResultCommit || after.Version != r.Version {
				t.Error("collection changed immutable result", err)
			}
		})
	}
}

func TestBranchIdentityCollectionRejectsUnrelatedRecordedBase(t *testing.T) {
	s, c := startFixture(t, "exit 0\n")
	branchGit(t, c.Worktree, "checkout", "-q", "--orphan", "unrelated")
	branchGit(t, c.Worktree, "commit", "-q", "-m", "unrelated base")
	unrelated := branchGit(t, c.Worktree, "rev-parse", "HEAD")
	branchGit(t, c.Worktree, "checkout", "-q", "run")
	r, err := s.Start(c)
	if err != nil {
		t.Fatal(err)
	}
	// Model an older finished record whose HEAD/branch/result agree but whose
	// ancestry was never checked at completion. Collection must check it anew.
	r.ResultCommit = r.Base
	r.Base = unrelated
	r.State = "finished"
	code := 0
	r.ExitCode = &code
	if err := s.write(r); err != nil {
		t.Fatal(err)
	}
	if out, err := s.Execute(Command{ProtocolVersion: 1, Action: "collect", RunID: c.RunID}); err == nil || out != "" {
		t.Fatal("collection accepted a result unrelated to the recorded base")
	}
}

func TestBranchIdentityCollectionDoesNotReuseStaleBundle(t *testing.T) {
	s, c := startFixture(t, "exit 0\n")
	if _, err := s.Start(c); err != nil {
		t.Fatal(err)
	}
	branchHarness(t, "git commit -q --allow-empty -m 'own result'")
	if err := s.Worker(c.RunID, c.Harness, c.Worktree); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Execute(Command{ProtocolVersion: 1, Action: "collect", RunID: c.RunID}); err != nil {
		t.Fatal(err)
	}
	branchGit(t, c.Worktree, "checkout", "-q", "--detach", "HEAD")
	if out, err := s.Execute(Command{ProtocolVersion: 1, Action: "collect", RunID: c.RunID}); err == nil || out != "" {
		t.Fatal("existing bundle bypassed branch verification")
	}
}
