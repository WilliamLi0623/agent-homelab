package workspace

import (
	"context"
	"github.com/WilliamLi0623/agent-homelab/internal/repositorysource"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func syntheticRepository(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	repo := filepath.Join(root, "repo.git")
	fixtureGit(t, root, "init", "--bare", "--initial-branch=main", repo)
	tree := fixtureGit(t, repo, "mktree")
	sha := fixtureGit(t, repo, "commit-tree", tree, "-m", "synthetic fixture")
	fixtureGit(t, repo, "update-ref", "refs/heads/main", sha)
	return repo, sha
}

func fixtureGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	binary, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(binary, args...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("fixture git %v failed: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestPrepareRealGitFullBranchRef(t *testing.T) {
	repo, sha := syntheticRepository(t)
	dir := filepath.Join(t.TempDir(), "attempt-full-ref")
	// Prevent the legacy Git invocation from consulting user configuration.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	if err := Prepare(context.Background(), repo, "refs/heads/main", dir, "attempt-full-ref", nil); err != nil {
		t.Fatal(err)
	}
	if got := fixtureGit(t, dir, "rev-parse", "HEAD"); got != sha {
		t.Fatalf("HEAD=%s want %s", got, sha)
	}
}

func TestPreparePinnedUsesApprovedSHAAndRejectsReuse(t *testing.T) {
	repo, sha := syntheticRepository(t)
	binary, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	scratch := t.TempDir()
	if err := os.Chmod(scratch, 0700); err != nil {
		t.Fatal(err)
	}
	resolver, err := repositorysource.New(repositorysource.SourcePolicy{GitBinary: binary, ScratchRoot: scratch, Repositories: map[string]repositorysource.Source{"example/repository": {Transport: "file", Location: repo, AllowFile: true}}})
	if err != nil {
		t.Fatal(err)
	}
	pin, err := resolver.Resolve(context.Background(), "example/repository", "main")
	if err != nil {
		t.Fatal(err)
	}
	tree := fixtureGit(t, repo, "mktree")
	next := fixtureGit(t, repo, "commit-tree", tree, "-p", sha, "-m", "later source tip")
	fixtureGit(t, repo, "update-ref", "refs/heads/main", next)
	dir := filepath.Join(t.TempDir(), "attempt-pinned")
	if err := PreparePinned(context.Background(), pin, dir, "attempt-pinned", resolver); err != nil {
		t.Fatal(err)
	}
	if got := fixtureGit(t, dir, "rev-parse", "HEAD"); got != sha {
		t.Fatal("workspace did not preserve approved pin")
	}
	if err := PreparePinned(context.Background(), pin, dir, "attempt-pinned", resolver); err == nil {
		t.Fatal("workspace reuse accepted")
	}
	if err := PreparePinned(context.Background(), pin, filepath.Join(t.TempDir(), "other"), "attempt-pinned", resolver); err == nil {
		t.Fatal("wrong attempt basename accepted")
	}
}

func TestPrepareRealGitHEADAndExactSHA(t *testing.T) {
	repo, sha := syntheticRepository(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	for _, ref := range []string{"HEAD", sha, "main"} {
		dir := filepath.Join(t.TempDir(), "attempt-compatible")
		if err := Prepare(context.Background(), repo, ref, dir, "attempt-compatible", nil); err != nil {
			t.Fatalf("%s: %v", ref, err)
		}
		if got := fixtureGit(t, dir, "rev-parse", "HEAD"); got != sha {
			t.Fatal("legacy ref resolved to wrong commit")
		}
	}
}
