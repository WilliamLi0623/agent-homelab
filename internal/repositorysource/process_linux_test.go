//go:build linux

package repositorysource

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func fakeBinary(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "synthetic-git")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCommandEnvironmentIsExplicitAndDiagnosticsAreRedacted(t *testing.T) {
	_, policy, _, _ := setupSource(t)
	policy.GitBinary = fakeBinary(t, `[ -z "${GIT_SSH_COMMAND+x}" ] || exit 80
[ -z "${SSH_AUTH_SOCK+x}" ] || exit 81
[ -z "${OPENAI_API_KEY+x}" ] || exit 82
[ -z "${PVE_TOKEN+x}" ] || exit 83
[ -z "${GIT_CONFIG_COUNT+x}" ] || exit 84
[ "$REPOSITORY_FIXTURE_TOKEN" = "synthetic-helper-value" ] || exit 85
[ -n "$GIT_ASKPASS" ] || exit 86
printf 'isolated'`)
	resolver, err := New(policy)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"GIT_SSH_COMMAND", "SSH_AUTH_SOCK", "OPENAI_API_KEY", "PVE_TOKEN", "GIT_CONFIG_COUNT"} {
		t.Setenv(key, "synthetic-ambient-value")
	}
	scratch, err := resolver.scratch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer resolver.releaseScratch(scratch)
	source := Source{Transport: "https", Location: "https://example.invalid/repository", Credentials: &CredentialAdapter{AskPassPath: "/bin/false", Env: map[string]string{"REPOSITORY_FIXTURE_TOKEN": "synthetic-helper-value"}}}
	out, err := resolver.run(context.Background(), scratch, source, scratch, "--version")
	if err != nil || out != "isolated" {
		t.Fatalf("isolated command environment failed: %v", err)
	}
	policy.GitBinary = fakeBinary(t, `printf 'https://user:synthetic-credential@example.invalid/private\n' >&2
exit 1`)
	resolver, err = New(policy)
	if err != nil {
		t.Fatal(err)
	}
	_, err = resolver.run(context.Background(), scratch, source, scratch, "--version")
	if err == nil || strings.Contains(err.Error(), "synthetic-credential") || strings.Contains(err.Error(), "example.invalid") {
		t.Fatal("source diagnostics were exposed")
	}
}

func TestCommandOutputIsBounded(t *testing.T) {
	_, policy, _, _ := setupSource(t)
	policy.GitBinary = fakeBinary(t, `/usr/bin/head -c 131072 /dev/zero`)
	resolver, err := New(policy)
	if err != nil {
		t.Fatal(err)
	}
	scratch, err := resolver.scratch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer resolver.releaseScratch(scratch)
	_, err = resolver.run(context.Background(), scratch, Source{Transport: "file"}, scratch, "--version")
	if err == nil || !strings.Contains(err.Error(), "output exceeded limit") {
		t.Fatalf("unbounded output accepted: %v", err)
	}
}

func TestTimeoutKillsDescendantProcessGroupAndRemovesScratch(t *testing.T) {
	_, policy, _, _ := setupSource(t)
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	// Fixture paths are quoted; no repository or task text is executed as a shell command.
	quoted := "'" + strings.ReplaceAll(pidFile, "'", "'\\''") + "'"
	policy.GitBinary = fakeBinary(t, "/bin/sleep 30 &\nchild=$!\nprintf '%s' \"$child\" > "+quoted+"\nwait \"$child\"")
	policy.Timeout = 150 * time.Millisecond
	resolver, err := New(policy)
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	_, err = resolver.Resolve(context.Background(), "example/repository", "main")
	if err == nil || time.Since(started) > 3*time.Second {
		t.Fatalf("command did not terminate within bound: %v", err)
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for {
		status, readErr := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "status"))
		if os.IsNotExist(readErr) || strings.Contains(string(status), "State:\tZ") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("descendant survived cancelled source command")
		}
		time.Sleep(10 * time.Millisecond)
	}
	entries, err := os.ReadDir(policy.ScratchRoot)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "repository-source-") {
			t.Fatal("cancelled resolution retained scratch")
		}
	}
}

func TestRefMovementBetweenAdvertisementAndFetchKeepsAdvertisedPin(t *testing.T) {
	_, policy, repo, sha := setupSource(t)
	tree := gitFixture(t, repo, "mktree")
	next := gitFixture(t, repo, "commit-tree", tree, "-p", sha, "-m", "move during resolution")
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }
	realGit := policy.GitBinary
	policy.GitBinary = fakeBinary(t, "advertisement=0\nfor argument in \"$@\"; do\n  [ \"$argument\" != ls-remote ] || advertisement=1\ndone\n"+quote(realGit)+" \"$@\" || exit $?\nif [ \"$advertisement\" = 1 ]; then\n  "+quote(realGit)+" --git-dir="+quote(repo)+" update-ref refs/heads/main "+quote(next)+"\nfi")
	resolver, err := New(policy)
	if err != nil {
		t.Fatal(err)
	}
	pin, err := resolver.Resolve(context.Background(), "example/repository", "main")
	if err != nil {
		t.Fatal(err)
	}
	if pin.CommitSHA != sha {
		t.Fatalf("resolved moved tip %s instead of advertised commit %s", pin.CommitSHA, sha)
	}
	if actual := gitFixture(t, repo, "rev-parse", "refs/heads/main"); actual != next {
		t.Fatal("fixture did not move the remote ref")
	}
}
