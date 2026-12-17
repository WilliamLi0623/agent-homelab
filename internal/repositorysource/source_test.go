package repositorysource

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func gitFixture(t *testing.T, dir string, args ...string) string {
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

func setupSource(t *testing.T) (*Resolver, SourcePolicy, string, string) {
	t.Helper()
	root := t.TempDir()
	repo := filepath.Join(root, "repo.git")
	gitFixture(t, root, "init", "--bare", "--initial-branch=main", repo)
	tree := gitFixture(t, repo, "mktree")
	sha := gitFixture(t, repo, "commit-tree", tree, "-m", "synthetic fixture")
	gitFixture(t, repo, "update-ref", "refs/heads/main", sha)
	binary, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	policy := SourcePolicy{GitBinary: binary, ScratchRoot: privateScratchRoot(t), Repositories: map[string]Source{"example/repository": {Transport: "file", Location: repo, AllowFile: true}}}
	resolver, err := New(policy)
	if err != nil {
		t.Fatal(err)
	}
	return resolver, policy, repo, sha
}

func TestResolveCanonicalRefAndCommit(t *testing.T) {
	t.Parallel()
	resolver, _, _, sha := setupSource(t)
	for _, ref := range []string{"main", "refs/heads/main", "HEAD", sha} {
		t.Run(ref, func(t *testing.T) {
			pin, err := resolver.Resolve(context.Background(), "example/repository", ref)
			if err != nil {
				t.Fatal(err)
			}
			canonical := "refs/heads/main"
			if ref == sha {
				canonical = sha
			}
			if pin.Repository != "example/repository" || pin.RepositoryIdentity == "" || pin.CanonicalRef != canonical || pin.CommitSHA != sha || pin.ObjectFormat != "sha1" {
				t.Fatalf("pin=%+v", pin)
			}
		})
	}
}

func TestCheckoutUsesPinAfterBranchMoves(t *testing.T) {
	t.Parallel()
	resolver, _, repo, sha := setupSource(t)
	pin, err := resolver.Resolve(context.Background(), "example/repository", "main")
	if err != nil {
		t.Fatal(err)
	}
	tree := gitFixture(t, repo, "mktree")
	next := gitFixture(t, repo, "commit-tree", tree, "-p", sha, "-m", "moved branch")
	gitFixture(t, repo, "update-ref", "refs/heads/main", next)
	destination := filepath.Join(t.TempDir(), "checkout")
	if err := resolver.Checkout(context.Background(), pin, destination); err != nil {
		t.Fatal(err)
	}
	if got := gitFixture(t, destination, "rev-parse", "HEAD"); got != sha {
		t.Fatalf("HEAD=%s want pinned %s, moved %s", got, sha, next)
	}
}

func TestDenyUnlistedRepositoryAndUnsafeSourcePolicy(t *testing.T) {
	t.Parallel()
	resolver, policy, _, _ := setupSource(t)
	if _, err := resolver.Resolve(context.Background(), "not/allowed", "main"); err == nil {
		t.Fatal("unlisted repository accepted")
	}
	cases := []Source{
		{Transport: "file", Location: policy.Repositories["example/repository"].Location},
		{Transport: "ssh", Location: "git@example.invalid:repository"},
		{Transport: "ext", Location: "ext::command"},
		{Transport: "https", Location: "https://user:fixture@example.invalid/repository"},
		{Transport: "https", Location: "https://example.invalid/repository?token=fixture"},
		{Transport: "https", Location: "https://example.invalid/repository", Credentials: &CredentialAdapter{AskPassPath: policy.GitBinary, Env: map[string]string{"HOME": "/tmp"}}},
	}
	for i, source := range cases {
		candidate := policy
		candidate.Repositories = map[string]Source{"example/repository": source}
		if _, err := New(candidate); err == nil {
			t.Fatalf("unsafe source %d accepted", i)
		}
	}
	policy.GitBinary = "git"
	if _, err := New(policy); err == nil {
		t.Fatal("ambient Git executable accepted")
	}
}

func TestPinRejectsSourceDriftMissingObjectsAndNonCommits(t *testing.T) {
	t.Parallel()
	resolver, policy, repo, _ := setupSource(t)
	pin, err := resolver.Resolve(context.Background(), "example/repository", "main")
	if err != nil {
		t.Fatal(err)
	}
	changed := pin
	changed.RepositoryIdentity = "sha256:" + strings.Repeat("0", 64)
	if err := resolver.Checkout(context.Background(), changed, filepath.Join(t.TempDir(), "drift")); err == nil {
		t.Fatal("changed source identity accepted")
	}
	missing := pin
	missing.CommitSHA = strings.Repeat("1", 40)
	destination := filepath.Join(t.TempDir(), "missing")
	if err := resolver.Checkout(context.Background(), missing, destination); err == nil {
		t.Fatal("unavailable pin accepted")
	}
	if _, err := os.Lstat(destination); !os.IsNotExist(err) {
		t.Fatal("missing pin published a workspace")
	}
	tree := gitFixture(t, repo, "mktree")
	if _, err := resolver.Resolve(context.Background(), "example/repository", tree); err == nil {
		t.Fatal("tree object accepted as commit")
	}
	// Mutating the caller's map cannot modify an already-constructed allowlist.
	policy.Repositories["example/repository"] = Source{Transport: "https", Location: "https://example.invalid/other"}
	if got, err := resolver.Resolve(context.Background(), "example/repository", "main"); err != nil || got != pin {
		t.Fatalf("policy was not copied: %v", err)
	}
}

func TestResolveRejectsUnsafeRefsAndIgnoresAmbientGitConfiguration(t *testing.T) {
	resolver, _, _, sha := setupSource(t)
	for _, ref := range []string{"", "--upload-pack=evil", "refs/remotes/origin/main", "main~1", "main^{commit}", "../main", "main:other", "refs/heads/a.lock", "refs/heads//main"} {
		if _, err := resolver.Resolve(context.Background(), "example/repository", ref); err == nil {
			t.Fatalf("unsafe ref %q accepted", ref)
		}
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_DIR", "/nonexistent-synthetic-git-dir")
	t.Setenv("GIT_WORK_TREE", "/nonexistent-synthetic-work-tree")
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "protocol.file.allow")
	t.Setenv("GIT_CONFIG_VALUE_0", "never")
	t.Setenv("GIT_EXEC_PATH", "/nonexistent-synthetic-exec-path")
	pin, err := resolver.Resolve(context.Background(), "example/repository", "main")
	if err != nil || pin.CommitSHA != sha {
		t.Fatalf("ambient configuration affected resolution: %v", err)
	}
}

func TestCheckoutRejectsExistingAndSymlinkPaths(t *testing.T) {
	t.Parallel()
	resolver, _, _, _ := setupSource(t)
	pin, err := resolver.Resolve(context.Background(), "example/repository", "main")
	if err != nil {
		t.Fatal(err)
	}
	existing := t.TempDir()
	if err := resolver.Checkout(context.Background(), pin, existing); err == nil {
		t.Fatal("existing directory accepted")
	}
	root := t.TempDir()
	link := filepath.Join(root, "linked")
	if err := os.Symlink(existing, link); err != nil {
		t.Fatal(err)
	}
	if err := resolver.Checkout(context.Background(), pin, filepath.Join(link, "workspace")); err == nil {
		t.Fatal("symlink parent accepted")
	}
}

func TestSHA256Repository(t *testing.T) {
	t.Parallel()
	_, policy, _, _ := setupSource(t)
	root := t.TempDir()
	repo := filepath.Join(root, "sha256.git")
	gitFixture(t, root, "init", "--bare", "--object-format=sha256", "--initial-branch=main", repo)
	tree := gitFixture(t, repo, "mktree")
	sha := gitFixture(t, repo, "commit-tree", tree, "-m", "SHA256 fixture")
	gitFixture(t, repo, "update-ref", "refs/heads/main", sha)
	policy.Repositories = map[string]Source{"example/repository": {Transport: "file", Location: repo, AllowFile: true}}
	resolver, err := New(policy)
	if err != nil {
		t.Fatal(err)
	}
	pin, err := resolver.Resolve(context.Background(), "example/repository", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if pin.ObjectFormat != "sha256" || pin.CommitSHA != sha {
		t.Fatalf("pin=%+v", pin)
	}
	dest := filepath.Join(t.TempDir(), "sha256")
	if err := resolver.Checkout(context.Background(), pin, dest); err != nil {
		t.Fatal(err)
	}
	if got := gitFixture(t, dest, "rev-parse", "HEAD"); got != sha {
		t.Fatal("SHA256 checkout changed pin")
	}
}

func TestUnavailableApprovedCommitFailsClosedAfterRefMoves(t *testing.T) {
	t.Parallel()
	resolver, _, repo, sha := setupSource(t)
	pin, err := resolver.Resolve(context.Background(), "example/repository", "main")
	if err != nil {
		t.Fatal(err)
	}
	tree := gitFixture(t, repo, "mktree")
	next := gitFixture(t, repo, "commit-tree", tree, "-m", "unrelated replacement tip")
	gitFixture(t, repo, "update-ref", "refs/heads/main", next)
	// Remove only this synthetic loose object, simulating a server that no longer
	// retains the old commit. The new branch must never substitute for that pin.
	if err := os.Remove(filepath.Join(repo, "objects", sha[:2], sha[2:])); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "unavailable")
	if err := resolver.Checkout(context.Background(), pin, destination); err == nil {
		t.Fatal("unavailable approved commit was replaced")
	}
	if _, err := os.Lstat(destination); !os.IsNotExist(err) {
		t.Fatal("failed commit retrieval published a checkout")
	}
}

func privateScratchRoot(t *testing.T) string {
	t.Helper()
	path := t.TempDir()
	if err := os.Chmod(path, 0700); err != nil {
		t.Fatal(err)
	}
	return path
}
